package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"hackme/internal/fuzzescrow"
	"hackme/internal/poolfuzz"
	"hackme/internal/poolsync"
)

// Orders publish token: campaign register + settle-pull + Hunt harness upload (with caps).
// Never elevates to cleanup/replay/cancel/admin. Env:
//
//	HACKME_COORDINATOR_ORDERS_PUBLISH_TOKEN
//
// Caps (publish path only; full admin bypasses):
//
//	HACKME_ORDERS_PUBLISH_MAX_BUDGET_RUNS     default 16384 (covers hunt_heavy 12000)
//	HACKME_ORDERS_PUBLISH_MAX_BUDGET_SECONDS  default 86400
//	HACKME_ORDERS_PUBLISH_MAX_PER_HOUR        default 600 (catalog Dig/Hunt + harness; per client IP)
//	HACKME_ORDERS_PUBLISH_MAX_PER_DAY         default 3000
//	HACKME_ORDERS_PUBLISH_MAX_BUDGET_HMC      default 500
//
// Harness upload (POST /api/fuzz/pool/hunt/harness) and Dig/Hunt campaign register
// share the publish hourly/daily limiter. Settle-outbox ACK uses a separate bucket
// so publish/harness traffic cannot starve escrow finalize/refund (and vice versa):
//
//	HACKME_ORDERS_SETTLE_MAX_PER_HOUR         default 1200 (escrow finalize/refund drain)
//	HACKME_ORDERS_SETTLE_MAX_PER_DAY          default 20000

type publishCampaignReq struct {
	ID            string
	Status        string
	Title         string
	Description   string
	OwnerRef      string
	BudgetRuns    int
	BudgetSeconds int
	Config        map[string]any
}

type publishRateLimiter struct {
	mu   sync.Mutex
	hour map[string][]time.Time
	day  map[string][]time.Time
}

var globalPublishRate = &publishRateLimiter{
	hour: make(map[string][]time.Time),
	day:  make(map[string][]time.Time),
}

// globalSettleRate is independent of publish/harness so settle ACK drain cannot
// be starved by the low publish hourly cap (default 10/h).
var globalSettleRate = &publishRateLimiter{
	hour: make(map[string][]time.Time),
	day:  make(map[string][]time.Time),
}

func ordersPublishTokenFromEnv() string {
	return strings.TrimSpace(os.Getenv("HACKME_COORDINATOR_ORDERS_PUBLISH_TOKEN"))
}

func envIntDefault(key string, def int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return def
	}
	return n
}

// envIntDefaultPositive treats 0 / negative / garbage as def (rate limits must not disable via 0).
func envIntDefaultPositive(key string, def int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return def
	}
	return n
}

func publishMaxBudgetRuns() int {
	// Keep default aligned with poolsync.DefaultOrdersPublishMaxBudgetRuns (hunt_heavy=12000).
	return envIntDefault("HACKME_ORDERS_PUBLISH_MAX_BUDGET_RUNS", 16384)
}

func publishMaxBudgetSeconds() int {
	return envIntDefault("HACKME_ORDERS_PUBLISH_MAX_BUDGET_SECONDS", 86400)
}

func publishMaxPerHour() int {
	return envIntDefaultPositive("HACKME_ORDERS_PUBLISH_MAX_PER_HOUR", 600)
}

func publishMaxPerDay() int {
	return envIntDefaultPositive("HACKME_ORDERS_PUBLISH_MAX_PER_DAY", 3000)
}

func publishMaxBudgetHMC() float64 {
	v := strings.TrimSpace(os.Getenv("HACKME_ORDERS_PUBLISH_MAX_BUDGET_HMC"))
	if v == "" {
		return 500
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f <= 0 {
		return 500
	}
	return f
}

func publishMinBudgetHMC(cfg map[string]any) float64 {
	if cfg == nil {
		return fuzzescrow.MinCampaignBudgetHMC
	}
	if hunt := strings.ToLower(strings.TrimSpace(configString(cfg, "hunt_package"))); hunt != "" {
		return fuzzescrow.MinBudgetHMCForHuntPackage(hunt)
	}
	dig := strings.ToLower(strings.TrimSpace(configString(cfg, "dig_package")))
	return fuzzescrow.MinBudgetHMCForDigPackage(dig)
}

func publishBudgetHMCFromReq(budgetHMC float64, cfg map[string]any) float64 {
	if budgetHMC > 0 {
		return budgetHMC
	}
	if cfg == nil {
		return 0
	}
	switch v := cfg["budget_hmc"].(type) {
	case float64:
		return v
	case float32:
		return float64(v)
	case int:
		return float64(v)
	case int64:
		return float64(v)
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(v), 64)
		return f
	default:
		return 0
	}
}

// publishSKUPriceHMC returns config.budget_hmc_price (customer SKU) when present.
// stripPublishEscalationConfig keeps this key so floors can use price under Economics v2.
func publishSKUPriceHMC(cfg map[string]any) float64 {
	if cfg == nil {
		return 0
	}
	switch v := cfg["budget_hmc_price"].(type) {
	case float64:
		return v
	case float32:
		return float64(v)
	case int:
		return float64(v)
	case int64:
		return float64(v)
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(v), 64)
		return f
	default:
		return 0
	}
}

// publishFloorBudgetHMC is the amount compared to package mins (hunt_lite ≥15, etc.).
// verifiedClaim may be the post-fee escrow row (~90% of price under Economics v2);
// when budget_hmc_price is present and the claim covers that price after fees, use price.
func publishFloorBudgetHMC(verifiedClaim float64, cfg map[string]any, tipHeight uint64) float64 {
	price := publishSKUPriceHMC(cfg)
	if price <= 0 {
		return verifiedClaim
	}
	need := poolsync.EscrowBudgetCoveringClaim(price, tipHeight)
	if verifiedClaim+1e-9 >= need {
		return price
	}
	return verifiedClaim
}

func newOrdersOwnerSecret() (secret, hash string, err error) {
	var b [32]byte
	if _, err = rand.Read(b[:]); err != nil {
		return "", "", err
	}
	secret = hex.EncodeToString(b[:])
	hash = poolsync.OwnerSecretHash(secret)
	return secret, hash, nil
}

// extractCoordPublishRouteSecret reads publish/admin credentials for Orders publish
// surfaces. AUTH-01: do not accept X-Hackme-Worker-Token here — that header is
// worker-only; clients must use X-Hackme-Admin-Token or Authorization Bearer.
func extractCoordPublishRouteSecret(r *http.Request) string {
	if r == nil {
		return ""
	}
	if s := strings.TrimSpace(r.Header.Get("X-Hackme-Admin-Token")); s != "" {
		return s
	}
	const p = "Bearer "
	a := r.Header.Get("Authorization")
	if len(a) > len(p) && strings.EqualFold(a[:len(p)], p) {
		return strings.TrimSpace(a[len(p):])
	}
	return ""
}

func coordPublishRouteOK(r *http.Request, expected string) bool {
	if expected == "" {
		return false
	}
	got := extractCoordPublishRouteSecret(r)
	if len(got) != len(expected) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
}

func settleMaxPerHour() int {
	// Default covers ~15s settle-pull ACKs with headroom for multi-campaign drain.
	return envIntDefaultPositive("HACKME_ORDERS_SETTLE_MAX_PER_HOUR", 1200)
}

func settleMaxPerDay() int {
	return envIntDefaultPositive("HACKME_ORDERS_SETTLE_MAX_PER_DAY", 20000)
}

func coordPublishOK(r *http.Request, publishToken string) bool {
	return publishToken != "" && coordPublishRouteOK(r, publishToken)
}

func campaignRegisterAuthed(r *http.Request, adminToken, publishToken string, allowInsecure bool) (isAdmin, isPublish bool, ok bool) {
	if adminToken != "" && coordPublishRouteOK(r, adminToken) {
		return true, false, true
	}
	if publishToken != "" && coordPublishRouteOK(r, publishToken) {
		return false, true, true
	}
	if adminToken == "" && publishToken == "" && allowInsecure {
		return true, false, true // loopback insecure = admin powers
	}
	return false, false, false
}

func publishPackageAllowed(cfg map[string]any) (pkg string, ok bool) {
	dig := strings.ToLower(strings.TrimSpace(configString(cfg, "dig_package")))
	hunt := strings.ToLower(strings.TrimSpace(configString(cfg, "hunt_package")))
	switch dig {
	case "scan", "starter", "audit", "pro", "deep", "enterprise":
		return dig, true
	}
	switch hunt {
	case "hunt_lite", "lite", "hunt_standard", "standard", "hunt_heavy", "heavy":
		return hunt, true
	}
	// Allow pack-only Dig campaigns that FinalizeDig will classify.
	if pack := strings.TrimSpace(configString(cfg, "guard_pack", "guard_name")); pack != "" && hunt == "" {
		return "pack:" + pack, true
	}
	return "", false
}

func validatePublishCampaignID(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("id required")
	}
	if len(id) > 128 {
		return fmt.Errorf("id too long (max 128)")
	}
	// ASCII-only: block unicode lookalikes / path smuggling via letters outside [A-Za-z0-9._-].
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '-' || r == '_' || r == '.' {
			continue
		}
		return fmt.Errorf("id has invalid characters")
	}
	if strings.Contains(id, "..") {
		return fmt.Errorf("id has invalid characters")
	}
	return nil
}

// publishStatusAllowed restricts lifecycle via register upsert (cannot cancel/complete via publish).
func publishStatusAllowed(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "", "running", "planned":
		return true
	default:
		return false
	}
}

// stripPublishEscalationConfig removes flags that would elevate beyond register+settle-pull.
// Also strips client-supplied budget_hmc / prepaid markers — handler re-stamps verified values.
func stripPublishEscalationConfig(cfg map[string]any) {
	if cfg == nil {
		return
	}
	for _, k := range []string{
		"attach_poh_order", "create_poh_order",
		"admin", "admin_token", "coordinator_admin",
		"settle_replay", "force_settle", "bypass_budget",
		"budget_hmc", "prepaid_attested", "prepaid_attestation",
		"escrow_fingerprint",
		"orders_owner_secret", "orders_owner_secret_hash",
		// Cross-tenant corpus: customer must not pick a global persist key;
		// namespace is derived server-side from verified owner_ref + pack.
		"corpus_persist_key",
		// Advertised shard price and per-unit exec must come from the paid budget
		// and the depth tier, not from a customer-planted config field.
		"exec_per_unit",
		// Customer queue_depth used to front-load the whole run budget as rows.
		"queue_depth",
	} {
		delete(cfg, k)
	}
	for _, k := range []string{"attach_poh_order", "create_poh_order"} {
		if v, ok := cfg[k]; ok {
			_ = v
			delete(cfg, k)
		}
	}
}

// clampPublishBudgetShards stops a planted shard count from raising the
// advertised per-shard price above what budget_runs can pay. Hunt pay still
// reads budget_shards, so the value is clamped to the paid run budget rather
// than dropped.
func clampPublishBudgetShards(cfg map[string]any, budgetRuns int) {
	if cfg == nil || budgetRuns <= 0 {
		return
	}
	shards := 0
	switch v := cfg["budget_shards"].(type) {
	case float64:
		shards = int(v)
	case int:
		shards = v
	case int64:
		shards = int(v)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(v))
		shards = n
	}
	if shards > budgetRuns {
		cfg["budget_shards"] = budgetRuns
	}
}

func validatePublishCampaignCaps(req publishCampaignReq) error {
	if err := validatePublishCampaignID(req.ID); err != nil {
		return err
	}
	if !publishStatusAllowed(req.Status) {
		return fmt.Errorf("publish token may only set status running|planned")
	}
	maxRuns := publishMaxBudgetRuns()
	maxSec := publishMaxBudgetSeconds()
	if req.BudgetRuns < 0 || req.BudgetRuns > maxRuns {
		return fmt.Errorf("budget_runs out of range for publish token (0..%d)", maxRuns)
	}
	if req.BudgetSeconds < 0 || req.BudgetSeconds > maxSec {
		return fmt.Errorf("budget_seconds out of range for publish token (0..%d)", maxSec)
	}
	owner := strings.TrimSpace(req.OwnerRef)
	if owner == "" {
		return fmt.Errorf("owner_ref required for publish token")
	}
	if len(owner) > 256 {
		return fmt.Errorf("owner_ref too long for publish token")
	}
	if len(req.Title) > 512 || len(req.Description) > 4096 {
		return fmt.Errorf("title/description too long for publish token")
	}
	if req.Config == nil {
		return fmt.Errorf("config required for publish token")
	}
	if _, ok := publishPackageAllowed(req.Config); !ok {
		return fmt.Errorf("publish token requires dig_package (scan|audit|deep) or hunt_package (hunt_lite|hunt_standard|hunt_heavy) or guard_pack")
	}
	return nil
}

func (p *publishRateLimiter) allow(key string, now time.Time, maxH, maxD int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if key == "" {
		key = "unknown"
	}
	hourCut := now.Add(-time.Hour)
	dayCut := now.Add(-24 * time.Hour)
	p.hour[key] = filterTimes(p.hour[key], hourCut)
	p.day[key] = filterTimes(p.day[key], dayCut)
	if maxH > 0 && len(p.hour[key]) >= maxH {
		return false
	}
	if maxD > 0 && len(p.day[key]) >= maxD {
		return false
	}
	p.hour[key] = append(p.hour[key], now)
	p.day[key] = append(p.day[key], now)
	return true
}

func filterTimes(in []time.Time, after time.Time) []time.Time {
	out := in[:0]
	for _, t := range in {
		if t.After(after) {
			out = append(out, t)
		}
	}
	return out
}

func publishRateAllow(r *http.Request) bool {
	return globalPublishRate.allow(clientIPKey(r), time.Now(), publishMaxPerHour(), publishMaxPerDay())
}

// publishRateConsumed reports whether this publish spends a new-order slot.
// Republishing a campaign that is already planned or running is a retry of a
// live order and must not burn the budget the catalog and customers share.
// A missing row, or a paused, cancelled, or completed row, still spends a slot:
// creating or reviving work is a new publish.
func publishRateConsumed(exists bool, status string) bool {
	if !exists {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "planned", "running":
		return false
	default:
		return true
	}
}

func settleRateAllow(r *http.Request) bool {
	return globalSettleRate.allow(clientIPKey(r), time.Now(), settleMaxPerHour(), settleMaxPerDay())
}

func writePublishAuthError(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="hackme-coordinator"`)
	http.Error(w, "orders publish or admin authentication required", http.StatusUnauthorized)
}

// publishOwnerRefFromRequest reads the Orders owner claim from headers only.
// Query owner_ref is rejected (access-log / Referer / CDN leak — PUB-10b).
func publishOwnerRefFromRequest(r *http.Request) string {
	if r == nil {
		return ""
	}
	return strings.TrimSpace(r.Header.Get("X-Hackme-Orders-Owner-Ref"))
}

// publishOwnerSecretFromRequest reads the per-publish tenant secret from headers only
// (query owner_secret rejected — proxy/access-log leak class PUB-10).
func publishOwnerSecretFromRequest(r *http.Request) string {
	if r == nil {
		return ""
	}
	return strings.TrimSpace(r.Header.Get("X-Hackme-Orders-Owner-Secret"))
}

// publishOwnerAccessOK gates shared publish-token reads/ACKs to the campaign's owner_ref
// and per-publish owner secret. Rows with empty owner_ref and no secret hash are denied
// (no flag-only grandfather — PUB-05). Legacy owner_ref-only rows (empty secret hash)
// are also denied (PUB-05b): shared fleet publish token + guessed owner_ref is not enough.
func publishOwnerAccessOK(r *http.Request, storedOwner, storedSecretHash string) bool {
	storedOwner = strings.TrimSpace(storedOwner)
	storedSecretHash = strings.TrimSpace(storedSecretHash)
	if storedOwner == "" || storedSecretHash == "" {
		return false
	}
	if publishOwnerRefFromRequest(r) != storedOwner {
		return false
	}
	return poolsync.OwnerSecretHashEqual(publishOwnerSecretFromRequest(r), storedSecretHash)
}

// loadPublishOwnerGate reads owner_ref + secret hash for publish-token tenant checks.
func loadPublishOwnerGate(r *http.Request, pf *poolfuzz.Service, campaignID string) (ok bool, err error) {
	if pf == nil {
		return false, fmt.Errorf("no pool service")
	}
	storedOwner, err := pf.CampaignOwnerRef(r.Context(), campaignID)
	if err != nil {
		return false, err
	}
	secretHash, err := pf.CampaignOwnerSecretHash(r.Context(), campaignID)
	if err != nil {
		return false, err
	}
	return publishOwnerAccessOK(r, storedOwner, secretHash), nil
}
