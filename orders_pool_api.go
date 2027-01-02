package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"hackme/internal/chain"
	"hackme/internal/fuzzingcli"
	"hackme/internal/hunt"
	"hackme/internal/logsafe"
	"hackme/internal/netutil"
	"hackme/internal/poolfuzz"
	"hackme/internal/poolsync"
)

// Hub pool Orders API (rc20): customer Fund confirm + Dig/Hunt start against tenant prepaid.
// Auth: fleet publish token + X-Hackme-Orders-Owner-Ref (= customer wallet). Escrow and
// hubv1 mint live only on this node — customer Orders never opens local escrow for the pool path.

func (a *app) handleOrdersPoolAPI(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/orders/pool")
	path = strings.Trim(path, "/")
	switch {
	case path == "dig" && r.Method == http.MethodPost:
		a.handleOrdersPoolDig(w, r)
	case path == "hunt" && r.Method == http.MethodPost:
		a.handleOrdersPoolHunt(w, r)
	case path == "hunt/harness" && r.Method == http.MethodPost:
		a.handleOrdersPoolHuntHarness(w, r)
	case path == "fund/confirm" && r.Method == http.MethodPost:
		a.handleOrdersPoolFundConfirm(w, r)
	case path == "cancel" && r.Method == http.MethodPost:
		a.handleOrdersPoolCancel(w, r)
	case path == "finalize" && r.Method == http.MethodPost:
		a.handleOrdersPoolFinalize(w, r)
	case path == "prepaid" && r.Method == http.MethodGet:
		a.handleOrdersPoolPrepaidStatus(w, r)
	case path == "delegate" && r.Method == http.MethodPost:
		a.handleOrdersPoolDelegate(w, r)
	default:
		writeAPIError(w, http.StatusNotFound, "not_found", "unknown orders pool route", nil)
	}
}

func ordersPoolPublishTokenOK(got string) bool {
	want := poolsync.OrdersPublishToken()
	if want == "" || got == "" {
		return false
	}
	if len(want) != len(got) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(want), []byte(got)) == 1
}

func extractOrdersPoolSecret(r *http.Request) string {
	if s := strings.TrimSpace(r.Header.Get("X-Hackme-Admin-Token")); s != "" {
		return s
	}
	const prefix = "Bearer "
	auth := r.Header.Get("Authorization")
	if len(auth) > len(prefix) && strings.EqualFold(auth[:len(prefix)], prefix) {
		return strings.TrimSpace(auth[len(prefix):])
	}
	return ""
}

func ordersPoolOwnerRef(r *http.Request) string {
	return chain.OrdersPrepaidNormalizeAddr(strings.TrimSpace(r.Header.Get("X-Hackme-Orders-Owner-Ref")))
}

// requireOrdersPoolPublishAuth gates hub pool routes: publish token + Owner-Ref wallet.
func (a *app) requireOrdersPoolPublishAuth(w http.ResponseWriter, r *http.Request) (owner string, ok bool) {
	if !ordersPoolPublishTokenOK(extractOrdersPoolSecret(r)) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="hackme-orders-pool"`)
		writeAPIError(w, http.StatusUnauthorized, "auth_required", "orders publish token required", nil)
		return "", false
	}
	owner = ordersPoolOwnerRef(r)
	if owner == "" || !chain.IsValidAddress(owner) {
		writeAPIError(w, http.StatusBadRequest, "owner_ref_required",
			"X-Hackme-Orders-Owner-Ref must be the customer HMC wallet", nil)
		return "", false
	}
	return owner, true
}

func (a *app) handleOrdersPoolPrepaidStatus(w http.ResponseWriter, r *http.Request) {
	if !a.allowRate("orders_pool_prepaid:"+clientIP(r), 30) {
		writeAPIError(w, http.StatusTooManyRequests, "rate_limited", "rate limited", nil)
		return
	}
	owner, ok := a.requireOrdersPoolPublishAuth(w, r)
	if !ok {
		return
	}
	// A publish delegate may read the balance of the owner it is registered to. It is a
	// read of that owner's own figure, it moves nothing, and a delegate that could not
	// see it would have to send the order to find out whether it was affordable — which
	// is the opposite of what the preflight is for. Budget 0, so a read never consumes
	// any of the delegate's daily cap.
	if _, ok := a.verifyOrdersPoolDigProof(w, r, owner, 0); !ok {
		return
	}
	hmc, err := a.chain.GetOrdersPrepaidHMC(r.Context(), owner)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "prepaid_status_failed", err.Error(), nil)
		return
	}
	lockedHMC, lockedUnits, lockErr := a.chain.OrdersEscrowLockedHMCForPayer(r.Context(), owner)
	if lockErr != nil {
		writeAPIError(w, http.StatusInternalServerError, "escrow_locked_failed", lockErr.Error(), nil)
		return
	}
	writeJSON(w, map[string]any{
		"ok": true, "owner_ref": owner, "spendable_hmc": hmc,
		"escrow_locked_hmc": lockedHMC, "escrow_locked_units": lockedUnits,
	})
}

func (a *app) handleOrdersPoolFundConfirm(w http.ResponseWriter, r *http.Request) {
	if !a.allowRate("orders_pool_fund_confirm:"+clientIP(r), 20) {
		writeAPIError(w, http.StatusTooManyRequests, "rate_limited", "rate limited", nil)
		return
	}
	owner, ok := a.requireOrdersPoolPublishAuth(w, r)
	if !ok {
		return
	}
	if !a.requireOrdersPoolOwnerProof(w, r, owner) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	defer r.Body.Close()
	var req ordersFundConfirmRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_json", "invalid json", nil)
		return
	}
	txHash := strings.TrimSpace(strings.ToLower(req.TxHash))
	if txHash == "" {
		writeAPIError(w, http.StatusBadRequest, "tx_hash_required", "tx_hash required", nil)
		return
	}
	amountUnits := req.AmountUnits
	if amountUnits == 0 && req.AmountHMC > 0 {
		amountUnits = chain.HMCToUnits(req.AmountHMC)
	}
	row, found, err := a.chain.TransferTxByHash(r.Context(), txHash)
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, "fund_verify_failed", err.Error(), nil)
		return
	}
	if !found {
		writeAPIError(w, http.StatusNotFound, "fund_tx_not_found", "transfer not found on hub chain", map[string]any{"tx_hash": txHash})
		return
	}
	if amountUnits == 0 {
		amountUnits = row.AmountUnits
	}
	if err := a.verifyHubOrdersFundTransfer(row, owner, amountUnits); err != nil {
		writeAPIError(w, http.StatusBadRequest, "fund_tx_mismatch", err.Error(), map[string]any{"tx_hash": txHash})
		return
	}
	// Prepaid keys collapse long to short. The debit itself must still be the
	// proven key's exact legacy or long address, not a prefix-sharing long form.
	pub, _, _ := ordersPoolOwnerProofFromRequest(r)
	if !chain.PubKeyOwnsAddress(pub, strings.TrimSpace(row.From)) {
		writeAPIError(w, http.StatusBadRequest, "fund_tx_mismatch", "from is not the proven owner key's legacy or long address", map[string]any{"tx_hash": txHash})
		return
	}
	status := strings.ToLower(strings.TrimSpace(row.Status))
	if status != "included" && status != "applied" && status != "confirmed" {
		writeAPIError(w, http.StatusConflict, "fund_not_included", "transfer not yet included", map[string]any{
			"tx_hash": txHash,
			"status":  status,
		})
		return
	}
	res, err := a.chain.CreditOrdersFundForOwner(r.Context(), owner, txHash, amountUnits)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "fund_credit_failed", err.Error(), map[string]any{"tx_hash": txHash})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "funded": res, "tx_hash": txHash, "hub_prepaid": true})
}

func (a *app) verifyHubOrdersFundTransfer(row chain.TransferStatusRow, owner string, amountUnits uint64) error {
	owner = chain.OrdersPrepaidNormalizeAddr(owner)
	gotFrom := chain.OrdersPrepaidNormalizeAddr(row.From)
	if !strings.EqualFold(gotFrom, owner) {
		return fmt.Errorf("from mismatch: %s want %s", row.From, owner)
	}
	if !strings.EqualFold(strings.TrimSpace(row.To), chain.DevFeeAddress) {
		return fmt.Errorf("to must be platform treasury %s", chain.DevFeeAddress)
	}
	if amountUnits > 0 && row.AmountUnits != amountUnits {
		return fmt.Errorf("amount_units mismatch: %d want %d", row.AmountUnits, amountUnits)
	}
	if !chain.MemoIsOrdersFund(row.Memo) {
		return fmt.Errorf("memo must start with %s (got %q)", chain.OrdersFundMemoPrefix, row.Memo)
	}
	if memoOwner := chain.OrdersFundOwnerFromMemo(row.Memo); memoOwner != "" && memoOwner != owner {
		return fmt.Errorf("memo owner mismatch: %s want %s", memoOwner, owner)
	}
	return nil
}

func (a *app) handleOrdersPoolDig(w http.ResponseWriter, r *http.Request) {
	if !a.allowRate("orders_pool_dig:"+clientIP(r), 20) {
		writeAPIError(w, http.StatusTooManyRequests, "rate_limited", "rate limited", nil)
		return
	}
	owner, ok := a.requireOrdersPoolPublishAuth(w, r)
	if !ok {
		return
	}
	if !a.ordersPoolHubCapable() {
		writeAPIError(w, http.StatusServiceUnavailable, "pool_unavailable",
			"hub pool Dig requires minting hub + prepaid secret", nil)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	defer r.Body.Close()
	var req securityAuditRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_json", "invalid json", nil)
		return
	}

	// Serialise this signer's concurrent creates for the whole check→create→record
	// window. The delegate daily cap is read inside the proof check and written only
	// after the order exists; without this, parallel requests all read the same spend
	// and overspend the cap. Keyed by the presented proof key, so only the same signer
	// contends. Taken before the proof check and held by defer through recordDelegateUse.
	presentedPub, _, _ := ordersPoolOwnerProofFromRequest(r)
	unlockSigner := a.lockOrdersPoolDig(owner, presentedPub)
	defer unlockSigner()

	// The owner proof is checked after the body is read, not before, because a delegate
	// key is capped in HMC per day and the cap cannot be applied until the order's budget
	// is known. The publish token was already required above, so an unauthenticated
	// caller never reaches the decoder.
	// Package defaults land later in serveSecurityAudit. Apply the PoH flag
	// here so a scan package is not charged a delegate cap for an order it will not open.
	if req.CreatePoHOrder == nil && strings.TrimSpace(req.DepthTier) == "" && strings.TrimSpace(req.DigPackage) != "" {
		if pkg, perr := fuzzingcli.B2BPackageFor(req.DigPackage); perr == nil {
			v := pkg.CreatePoHOrder
			req.CreatePoHOrder = &v
		}
	}
	delegateSpend := req.BudgetHMC + securityAuditPoHCostHMC(req)
	delegateKey, ok := a.verifyOrdersPoolDigProof(w, r, owner, delegateSpend)
	if !ok {
		return
	}
	if delegateKey != "" && !(req.BudgetHMC > 0) {
		writeAPIError(w, http.StatusBadRequest, "budget_required_for_delegate",
			"a publish delegate must state budget_hmc so its daily cap can be applied", nil)
		return
	}

	// Hub Dig requires a stable Idempotency-Key (or a client-stable campaign_id).
	// A retry without either used to open a second paid campaign. Checked after
	// the proof so an unauthenticated caller cannot probe whether a key exists.
	idemKey, idemErr := poolCreateIdempotencyFromRequest(r, owner, req.CampaignID)
	if idemErr != nil {
		writePoolCreateIdempotencyRequired(w, idemErr)
		return
	}
	now := time.Now()
	purgeExpiredIdempotency(r.Context(), a.db, now)
	existing, found, err := lookupIdempotentOrder(r.Context(), a.db, idemKey, owner, now)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "idempotency_lookup_failed",
			"idempotency lookup failed", nil)
		return
	}
	if found {
		a.writePoolCreateIdempotencyReplay(w, r, owner, existing)
		return
	}

	trueVal := true
	req.PoolDistributed = &trueVal
	req.PayerRef = owner
	req.PayerWallet = owner

	// A delegate's spend and an idempotency key are both recorded only for an order the
	// server actually accepted, so a rejected or failed request neither eats the cap nor
	// pins a key to a campaign that does not exist.
	rec := &statusCapturingWriter{ResponseWriter: w}
	a.serveSecurityAuditPoolHub(rec, r, req, owner)
	if rec.status < 200 || rec.status >= 300 {
		return
	}
	now = time.Now()
	created := rec.campaignID()
	if delegateKey != "" {
		if err := recordDelegateUse(r.Context(), a.db, delegateKey, owner, created, delegateSpend, now); err != nil {
			// The order exists; failing to log it would let the cap be exceeded, so say so
			// loudly rather than silently. There is no response left to change.
			log.Printf("orders pool dig: delegate use not recorded for %s: %v",
				logsafe.ID(delegateKey), err)
		}
	}
	if created != "" {
		if err := rememberIdempotentOrder(r.Context(), a.db, idemKey, owner, created, now); err != nil {
			// Worth shouting about: the next Re-run would create a second paid order.
			log.Printf("orders pool dig: idempotency key not recorded for %s -> %s: %v",
				logsafe.ID(owner), logsafe.ID(created), err)
		}
	}
}

func (a *app) writePoolCreateIdempotencyReplay(w http.ResponseWriter, r *http.Request, owner, existing string) {
	// Re-issue rather than store a token: nothing secret is kept at rest, and
	// the caller that lost the first response still gets a usable one.
	token, err := a.reissueCampaignReportToken(r.Context(), existing, owner)
	if err != nil {
		writeAPIError(w, http.StatusConflict, "idempotency_campaign_unavailable", err.Error(), nil)
		return
	}
	log.Printf("orders pool create: idempotency replay for %s -> %s",
		logsafe.ID(owner), logsafe.ID(existing))
	resp := map[string]any{
		"ok": true, "campaign_id": existing, "customer_report_token": token,
		"replayed": true,
	}
	if c, cerr := a.getFuzzCampaign(r.Context(), existing); cerr == nil {
		resp["campaign"] = scrubHuntResponseCampaign(c)
		st := strings.ToLower(strings.TrimSpace(c.Status))
		if st == escrowV2CampaignPending || st == "awaiting_launch" || a.escrowV2LaunchIncomplete(r.Context(), existing) {
			resp["pending"] = true
			resp["spendable"] = false
			resp["escrow"] = nil
		}
	}
	writeJSON(w, resp)
}

// statusCapturingWriter remembers the status code and enough of the body to find the
// campaign id, so a handler that writes its own response can still be audited.
type statusCapturingWriter struct {
	http.ResponseWriter
	status int
	body   []byte
}

func (w *statusCapturingWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusCapturingWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	// Hunt create responses include seed_byte_corpus and routinely exceed 8 KiB.
	// Truncating made json.Unmarshal fail, so the campaign id was never recorded
	// and a later retry opened a second paid campaign.
	if room := maxJSONBodyBytes; len(w.body) < room {
		take := room - len(w.body)
		if take > len(b) {
			take = len(b)
		}
		w.body = append(w.body, b[:take]...)
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusCapturingWriter) campaignID() string {
	var out struct {
		CampaignID string `json:"campaign_id"`
	}
	if err := json.Unmarshal(w.body, &out); err != nil {
		var hunt struct {
			Campaign struct {
				ID string `json:"id"`
			} `json:"campaign"`
		}
		if err2 := json.Unmarshal(w.body, &hunt); err2 != nil {
			return ""
		}
		return strings.TrimSpace(hunt.Campaign.ID)
	}
	if id := strings.TrimSpace(out.CampaignID); id != "" {
		return id
	}
	var hunt struct {
		Campaign struct {
			ID string `json:"id"`
		} `json:"campaign"`
	}
	if err := json.Unmarshal(w.body, &hunt); err != nil {
		return ""
	}
	return strings.TrimSpace(hunt.Campaign.ID)
}

func (a *app) handleOrdersPoolHunt(w http.ResponseWriter, r *http.Request) {
	if !a.allowRate("orders_pool_hunt:"+clientIP(r), 20) {
		writeAPIError(w, http.StatusTooManyRequests, "rate_limited", "rate limited", nil)
		return
	}
	owner, ok := a.requireOrdersPoolPublishAuth(w, r)
	if !ok {
		return
	}
	if !a.requireOrdersPoolOwnerProof(w, r, owner) {
		return
	}
	if !a.ordersPoolHubCapable() {
		writeAPIError(w, http.StatusServiceUnavailable, "pool_unavailable",
			"hub pool Hunt requires minting hub + prepaid secret", nil)
		return
	}

	presentedPub, _, _ := ordersPoolOwnerProofFromRequest(r)
	unlock := a.lockOrdersPoolDig(owner, presentedPub)
	defer unlock()

	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes))
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_json", "invalid json", nil)
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_json", "invalid json", nil)
		return
	}
	idemKey, idemErr := poolCreateIdempotencyFromRequest(r, owner, req.ID)
	if idemErr != nil {
		writePoolCreateIdempotencyRequired(w, idemErr)
		return
	}
	now := time.Now()
	purgeExpiredIdempotency(r.Context(), a.db, now)
	existing, found, err := lookupIdempotentOrder(r.Context(), a.db, idemKey, owner, now)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "idempotency_lookup_failed",
			"idempotency lookup failed", nil)
		return
	}
	if found {
		a.writePoolCreateIdempotencyReplay(w, r, owner, existing)
		return
	}

	r.Body = io.NopCloser(bytes.NewReader(raw))
	rec := &statusCapturingWriter{ResponseWriter: w}
	a.serveHuntCampaignCreatePoolHub(rec, r, owner)
	if rec.status < 200 || rec.status >= 300 {
		return
	}
	created := rec.campaignID()
	if created != "" {
		if err := rememberIdempotentOrder(r.Context(), a.db, idemKey, owner, created, time.Now()); err != nil {
			log.Printf("orders pool hunt: idempotency key not recorded for %s -> %s: %v",
				logsafe.ID(owner), logsafe.ID(created), err)
		}
	}
}

func (a *app) ordersPoolHubCapable() bool {
	if a == nil || a.chain == nil {
		return false
	}
	// Explicit minting-hub role only — a leaked prepaid secret on a customer node
	// must not enable hub Dig/Hunt handlers.
	if !envBool("HACKME_CHAIN_MINTING_HUB", false) {
		return false
	}
	return poolsync.OrdersPrepaidHubSecret() != ""
}

// registerPoolCampaignOnCoordinator mints hubv1 for a live hub escrow and registers once.
func (a *app) registerPoolCampaignOnCoordinator(ctx context.Context, campaignID, ownerRef, ctype string, budgetRuns, budgetSeconds int, budgetHMC float64, cfg map[string]any) (poolsync.RegisterResult, error) {
	return a.registerPoolCampaignOnCoordinatorStatus(ctx, campaignID, ownerRef, ctype, "running", budgetRuns, budgetSeconds, budgetHMC, cfg)
}

func (a *app) registerPoolCampaignOnCoordinatorStatus(ctx context.Context, campaignID, ownerRef, ctype, status string, budgetRuns, budgetSeconds int, budgetHMC float64, cfg map[string]any) (poolsync.RegisterResult, error) {
	hubSec := poolsync.OrdersPrepaidHubSecret()
	if hubSec == "" {
		return poolsync.RegisterResult{}, errors.New("hub prepaid secret not configured")
	}
	escrowFP := poolsync.EscrowPrepaidFingerprintParts(campaignID, budgetHMC, budgetRuns, "open")
	exp := time.Now().Unix() + poolsync.DefaultHubPrepaidTicketTTL
	ticket := poolsync.SignHubPrepaidTicket(hubSec, ownerRef, campaignID, budgetHMC, budgetRuns, escrowFP, exp)
	if ticket == "" {
		return poolsync.RegisterResult{}, errors.New("hub prepaid ticket sign failed")
	}
	if cfg == nil {
		cfg = map[string]any{}
	}
	cfg["pool_distributed"] = true
	cfg["hub_pool"] = true
	cfg["escrow_fingerprint"] = escrowFP
	// Settlements apply on this hub node (coordinator ORDERS_URL → loopback :18080).
	if base, pull := poolsync.ResolveOrdersSettleBase(); base != "" {
		cfg["orders_settle_base"] = base
		if pull {
			cfg["orders_settle_pull"] = true
		}
	}
	status = strings.TrimSpace(strings.ToLower(status))
	if status == "" {
		status = "running"
	}
	regCfg := cfg
	if poolfuzz.IsHuntCampaign(cfg) || strings.EqualFold(strings.TrimSpace(ctype), "hunt") {
		regCfg = hunt.CloneConfigMap(cfg)
		hunt.StampPrivateRepoBoundary(regCfg)
		hunt.StripCoordinatorRepoPaths(regCfg)
	}
	req := poolsync.RegisterRequest{
		ID:                 campaignID,
		CampaignType:       ctype,
		Title:              toString(cfg["title"]),
		OwnerRef:           ownerRef,
		Status:             status,
		BudgetRuns:         budgetRuns,
		BudgetSeconds:      budgetSeconds,
		BudgetHMC:          budgetHMC,
		PrepaidAttestation: ticket,
		EscrowFingerprint:  escrowFP,
		Config:             regCfg,
	}
	if req.Title == "" {
		req.Title = campaignID
	}
	coordURL := poolsync.ResolveCoordinatorURL()
	token := poolsync.OrdersCustomerToken()
	if token == "" {
		token = poolsync.CoordinatorAdminToken()
	}
	_, res, err := poolsync.RegisterOnce(ctx, coordURL, token, req)
	return res, err
}

// ensureOrdersPrepaidForBudget checks hub tenant prepaid covers needHMC (no local wallet debit).
func (a *app) ensureOrdersPrepaidForBudget(ctx context.Context, owner string, needHMC float64) error {
	owner = chain.OrdersPrepaidNormalizeAddr(owner)
	bal, err := a.chain.GetOrdersPrepaidAvailableHMC(ctx, owner)
	if err != nil {
		return &ordersAutoFundError{
			HTTPStatus: http.StatusInternalServerError,
			Code:       "prepaid_status_failed",
			Msg:        err.Error(),
		}
	}
	if bal+1e-9 >= needHMC {
		return nil
	}
	return &ordersAutoFundError{
		HTTPStatus: http.StatusPaymentRequired,
		Code:       "insufficient_prepaid",
		Msg: fmt.Sprintf("hub prepaid %.4f HMC < need %.4f — Fund Orders then confirm on hub",
			bal, needHMC),
		Extra: map[string]any{
			"spendable_hmc": bal,
			"need_hmc":      needHMC,
			"owner_ref":     owner,
			"action":        "fund_orders_then_hub_confirm",
		},
	}
}

func openFuzzEscrowForOwnerRetry(ctx context.Context, ch *chain.Service, campaignID, owner string, budgetHMC float64, budgetRuns int, escrowSplit string) (*chain.FuzzEscrowRow, error) {
	var escrow *chain.FuzzEscrowRow
	var err error
	for attempt := 0; attempt < 6; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt*50) * time.Millisecond)
		}
		escrow, err = ch.OpenFuzzEscrowForOwner(ctx, campaignID, owner, budgetHMC, budgetRuns, escrowSplit, chain.FeeAssetHMC)
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "database is locked") {
			return escrow, err
		}
	}
	return escrow, err
}

// ordersAllowLocalFallback is the lab-only escape hatch (default off for product pool).
func ordersAllowLocalFallback() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_ORDERS_ALLOW_LOCAL_FALLBACK")))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

func (a *app) handleOrdersPoolCancel(w http.ResponseWriter, r *http.Request) {
	if !a.allowRate("orders_pool_cancel:"+clientIP(r), 10) {
		writeAPIError(w, http.StatusTooManyRequests, "rate_limited", "rate limited", nil)
		return
	}
	owner, ok := a.requireOrdersPoolPublishAuth(w, r)
	if !ok {
		return
	}
	if !a.requireOrdersPoolOwnerProof(w, r, owner) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	defer r.Body.Close()
	var req struct {
		CampaignID string `json:"campaign_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_json", "invalid json", nil)
		return
	}
	campaignID := cleanFuzzID(strings.TrimSpace(req.CampaignID), "campaign")
	if campaignID == "" {
		writeAPIError(w, http.StatusBadRequest, "campaign_id_required", "campaign_id required", nil)
		return
	}
	c, err := a.getFuzzCampaign(r.Context(), campaignID)
	if err != nil {
		if pendingOwner, _, _, perr := a.chain.EscrowPendingByCampaignV2(r.Context(), campaignID); perr == nil {
			if pendingOwner != owner && chain.OrdersPrepaidNormalizeAddr(pendingOwner) != owner {
				writeAPIError(w, http.StatusForbidden, "owner_mismatch", "pending owner does not match Owner-Ref", nil)
				return
			}
			if cancelled, cerr := a.cancelEscrowV2PendingIfPresent(r.Context(), campaignID); cancelled {
				if cerr != nil {
					writeAPIError(w, http.StatusConflict, "pending_locked", cerr.Error(), nil)
					return
				}
				a.refundTenantPoHCharge(r.Context(), campaignID)
				writeJSON(w, map[string]any{
					"ok":          true,
					"campaign_id": campaignID,
					"status":      "cancelled",
					"pending":     false,
					"spendable":   false,
				})
				return
			}
		}
		writeAPIError(w, http.StatusNotFound, "campaign_not_found", "campaign not found", nil)
		return
	}
	campOwner := chain.OrdersPrepaidNormalizeAddr(strings.TrimSpace(c.OwnerRef))
	if campOwner == "" || campOwner != owner {
		writeAPIError(w, http.StatusForbidden, "owner_mismatch", "campaign owner_ref does not match Owner-Ref", nil)
		return
	}
	curStatus := strings.ToLower(strings.TrimSpace(c.Status))
	if curStatus == escrowV2CampaignPending {
		if cancelled, cerr := a.cancelEscrowV2PendingIfPresent(r.Context(), campaignID); cancelled {
			if cerr != nil {
				writeAPIError(w, http.StatusConflict, "pending_locked", cerr.Error(), nil)
				return
			}
			a.refundTenantPoHCharge(r.Context(), campaignID)
			writeJSON(w, map[string]any{
				"ok":          true,
				"campaign_id": campaignID,
				"status":      "cancelled",
				"pending":     false,
				"spendable":   false,
				"escrow":      nil,
			})
			return
		}
		if a.cancelUnadmittedPendingEscrow(r.Context(), campaignID) {
			a.refundTenantPoHCharge(r.Context(), campaignID)
			writeJSON(w, map[string]any{
				"ok":          true,
				"campaign_id": campaignID,
				"status":      "cancelled",
				"pending":     false,
				"spendable":   false,
				"escrow":      nil,
			})
			return
		}
		writeAPIError(w, http.StatusConflict, "pending_locked", "pending escrow cannot be cancelled yet", nil)
		return
	}
	if curStatus == "awaiting_launch" || a.escrowV2LaunchIncomplete(r.Context(), campaignID) {
		_ = a.pushCoordinatorCampaignStatus(r.Context(), campaignID, "cancelled")
		a.tryCloseFuzzEscrowForStatus(r.Context(), campaignID, "cancelled")
		row, err := a.chain.GetFuzzEscrow(r.Context(), campaignID)
		if err != nil && !errors.Is(err, chain.ErrFuzzEscrowNotFound) {
			writeAPIError(w, http.StatusInternalServerError, "escrow_load_failed", "awaiting-launch escrow lookup failed", nil)
			return
		}
		if err == nil && row != nil && strings.EqualFold(strings.TrimSpace(row.Status), "open") {
			queued, qerr := a.chain.FuzzEscrowCloseQueued(r.Context(), campaignID)
			if qerr != nil || !queued {
				writeAPIError(w, http.StatusConflict, "escrow_close_pending", "awaiting-launch escrow is still open", nil)
				return
			}
		}
		now := time.Now().Unix()
		res, uerr := a.db.ExecContext(r.Context(), `UPDATE fuzz_campaigns SET status='cancelled', completed_at=? WHERE id=? AND status IN ('awaiting_launch','planned')`, now, campaignID)
		if uerr != nil {
			writeAPIError(w, http.StatusInternalServerError, "cancel_failed", "awaiting-launch cancel failed", nil)
			return
		}
		if n, nerr := res.RowsAffected(); nerr != nil || n != 1 {
			writeAPIError(w, http.StatusConflict, "cancel_failed", "campaign left awaiting_launch before cancel", nil)
			return
		}
		a.refundTenantPoHCharge(r.Context(), campaignID)
		writeJSON(w, map[string]any{
			"ok":          true,
			"campaign_id": campaignID,
			"status":      "cancelled",
			"pending":     false,
			"spendable":   false,
		})
		return
	}
	if curStatus == "cancelled" || curStatus == "completed" {
		if curStatus == "cancelled" {
			a.refundTenantPoHCharge(r.Context(), campaignID)
		}
		escrow := a.retryTerminalEscrowClose(r.Context(), campaignID, curStatus)
		if escrowStillLocked(escrow) {
			writeAPIError(w, http.StatusConflict, "escrow_close_pending", "escrow is still locked", map[string]any{
				"campaign_id": campaignID, "status": curStatus, "escrow": escrow,
			})
			return
		}
		prepaid, _ := a.chain.GetOrdersPrepaidHMC(r.Context(), owner)
		writeJSON(w, map[string]any{
			"ok":               true,
			"campaign_id":      campaignID,
			"status":           curStatus,
			"already_terminal": true,
			"hub_pool":         true,
			"spendable_hmc":    prepaid,
			"escrow":           escrow,
		})
		return
	}
	// Stop miners first — do not mark cancelled until coordinator accepts.
	if cerr := a.pushCoordinatorCampaignStatus(r.Context(), campaignID, "cancelled"); cerr != nil {
		writeAPIError(w, http.StatusBadGateway, "pool_cancel_failed",
			"coordinator cancel failed: "+cerr.Error(), nil)
		return
	}
	// Pull settle then refund unused escrow to tenant prepaid (authoritative money path).
	a.tryCloseFuzzEscrowForStatus(r.Context(), campaignID, "cancelled")

	now := time.Now().Unix()
	statusOut := "cancelled"
	if res, uerr := a.db.ExecContext(r.Context(),
		`UPDATE fuzz_campaigns SET status='cancelled',
		 completed_at=CASE WHEN completed_at=0 THEN ? ELSE completed_at END
		 WHERE id=? AND status NOT IN ('cancelled','completed')`,
		now, campaignID); uerr == nil {
		if n, _ := res.RowsAffected(); n == 0 {
			if c2, err2 := a.getFuzzCampaign(r.Context(), campaignID); err2 == nil {
				statusOut = strings.ToLower(strings.TrimSpace(c2.Status))
			}
		}
	}
	if statusOut == "cancelled" {
		a.refundTenantPoHCharge(r.Context(), campaignID)
	}

	prepaid, _ := a.chain.GetOrdersPrepaidHMC(r.Context(), owner)
	escrow, _ := a.chain.GetFuzzEscrow(r.Context(), campaignID)
	if escrowStillLocked(escrow) {
		writeAPIError(w, http.StatusConflict, "escrow_close_pending", "escrow is still locked", map[string]any{
			"campaign_id": campaignID, "status": statusOut, "escrow": escrow,
		})
		return
	}
	writeJSON(w, map[string]any{
		"ok":            true,
		"campaign_id":   campaignID,
		"status":        statusOut,
		"hub_pool":      true,
		"spendable_hmc": prepaid,
		"escrow":        escrow,
	})
}

func (a *app) handleOrdersPoolFinalize(w http.ResponseWriter, r *http.Request) {
	if !a.allowRate("orders_pool_finalize:"+clientIP(r), 10) {
		writeAPIError(w, http.StatusTooManyRequests, "rate_limited", "rate limited", nil)
		return
	}
	owner, ok := a.requireOrdersPoolPublishAuth(w, r)
	if !ok {
		return
	}
	if !a.requireOrdersPoolOwnerProof(w, r, owner) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	defer r.Body.Close()
	var req struct {
		CampaignID string `json:"campaign_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_json", "invalid json", nil)
		return
	}
	campaignID := cleanFuzzID(strings.TrimSpace(req.CampaignID), "campaign")
	if campaignID == "" {
		writeAPIError(w, http.StatusBadRequest, "campaign_id_required", "campaign_id required", nil)
		return
	}
	c, err := a.getFuzzCampaign(r.Context(), campaignID)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "campaign_not_found", "campaign not found", nil)
		return
	}
	campOwner := chain.OrdersPrepaidNormalizeAddr(strings.TrimSpace(c.OwnerRef))
	if campOwner == "" || campOwner != owner {
		writeAPIError(w, http.StatusForbidden, "owner_mismatch", "campaign owner_ref does not match Owner-Ref", nil)
		return
	}
	curStatus := strings.ToLower(strings.TrimSpace(c.Status))
	if curStatus == escrowV2CampaignPending || curStatus == "awaiting_launch" || a.escrowV2LaunchIncomplete(r.Context(), campaignID) {
		writeAPIError(w, http.StatusConflict, "pending_locked", "pending escrow cannot be finalized before launch", nil)
		return
	}
	if curStatus == "cancelled" || curStatus == "completed" {
		escrow := a.retryTerminalEscrowClose(r.Context(), campaignID, curStatus)
		if escrowStillLocked(escrow) {
			writeAPIError(w, http.StatusConflict, "escrow_close_pending", "escrow is still locked", map[string]any{
				"campaign_id": campaignID, "status": curStatus, "escrow": escrow,
			})
			return
		}
		prepaid, _ := a.chain.GetOrdersPrepaidHMC(r.Context(), owner)
		writeJSON(w, map[string]any{
			"ok":               true,
			"campaign_id":      campaignID,
			"status":           curStatus,
			"already_terminal": true,
			"hub_pool":         true,
			"spendable_hmc":    prepaid,
			"escrow":           escrow,
		})
		return
	}
	if cerr := a.pushCoordinatorCampaignStatus(r.Context(), campaignID, "completed"); cerr != nil {
		writeAPIError(w, http.StatusBadGateway, "pool_finalize_failed",
			"coordinator complete failed: "+cerr.Error(), nil)
		return
	}
	a.tryCloseFuzzEscrowForStatus(r.Context(), campaignID, "completed")
	now := time.Now().Unix()
	statusOut := "completed"
	if res, uerr := a.db.ExecContext(r.Context(),
		`UPDATE fuzz_campaigns SET status='completed',
		 completed_at=CASE WHEN completed_at=0 THEN ? ELSE completed_at END
		 WHERE id=? AND status NOT IN ('cancelled','completed')`,
		now, campaignID); uerr == nil {
		if n, _ := res.RowsAffected(); n == 0 {
			if c2, err2 := a.getFuzzCampaign(r.Context(), campaignID); err2 == nil {
				statusOut = strings.ToLower(strings.TrimSpace(c2.Status))
			}
		}
	}
	prepaid, _ := a.chain.GetOrdersPrepaidHMC(r.Context(), owner)
	escrow, _ := a.chain.GetFuzzEscrow(r.Context(), campaignID)
	if escrowStillLocked(escrow) {
		writeAPIError(w, http.StatusConflict, "escrow_close_pending", "escrow is still locked", map[string]any{
			"campaign_id": campaignID, "status": statusOut, "escrow": escrow,
		})
		return
	}
	writeJSON(w, map[string]any{
		"ok":            true,
		"campaign_id":   campaignID,
		"status":        statusOut,
		"hub_pool":      true,
		"spendable_hmc": prepaid,
		"escrow":        escrow,
	})
}

func escrowStillLocked(escrow *chain.FuzzEscrowRow) bool {
	if escrow == nil {
		return false
	}
	st := strings.ToLower(strings.TrimSpace(escrow.Status))
	return st == "open" || st == "bounty_paid"
}

// retryTerminalEscrowClose retries the unpaid-remainder close when a campaign
// is already completed or cancelled but its escrow is still open. A later
// finalize/cancel used to return already_terminal and leave the leftover locked.
func (a *app) retryTerminalEscrowClose(ctx context.Context, campaignID, status string) *chain.FuzzEscrowRow {
	if a == nil || a.chain == nil {
		return nil
	}
	escrow, _ := a.chain.GetFuzzEscrow(ctx, campaignID)
	if escrow != nil {
		st := strings.ToLower(strings.TrimSpace(escrow.Status))
		if st == "open" || st == "bounty_paid" {
			a.tryCloseFuzzEscrowForStatus(ctx, campaignID, status)
			escrow, _ = a.chain.GetFuzzEscrow(ctx, campaignID)
		}
	}
	return escrow
}

func (a *app) pushCoordinatorCampaignStatus(ctx context.Context, campaignID, status string) error {
	coordURL := poolsync.ResolveCoordinatorURL()
	token := poolsync.CoordinatorAdminToken()
	if coordURL == "" || token == "" {
		return fmt.Errorf("coordinator admin URL/token not configured")
	}
	body, _ := json.Marshal(map[string]any{"id": campaignID, "status": status})
	reqCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, coordURL+"/api/fuzz/pool/campaigns/status", bytes.NewReader(body))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("X-Hackme-Admin-Token", token)
	resp, err := netutil.HTTPClientPoolOriginDial(30 * time.Second).Do(httpReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}
