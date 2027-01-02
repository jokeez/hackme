package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"hackme/internal/chain"
	"hackme/internal/hunt"
	"hackme/internal/netutil"
	"hackme/internal/poolsync"
)

// ordersHubURL is the public hub origin for Fund confirm + pool Dig/Hunt start (rc20).
// Empty disables the thin-client path (CI / local-only Dig).
func ordersHubURL() string {
	for _, k := range []string{"HACKME_ORDERS_HUB_URL", "HACKME_POOL_HUB_URL"} {
		if u := strings.TrimRight(strings.TrimSpace(os.Getenv(k)), "/"); u != "" {
			return u
		}
	}
	return ""
}

// poolDistributedHubForward is true only when this node explicitly forwards
// product pool work to the hub. Canonical chain URL is not enough: a local
// pool_distributed campaign must stay local even if the node follows the hub.
func poolDistributedHubForward(cfg map[string]any) bool {
	return poolDistributedCampaign(cfg) && ordersHubURL() != ""
}

// hubPoolAuthorityURL is where cancel/finalize for hub-held escrow must go.
// Per-order clients discover the hub via canonical chain URL and may not set
// HACKME_ORDERS_HUB_URL (U20-04).
func (a *app) hubPoolAuthorityURL() string {
	if u := ordersHubURL(); u != "" {
		return u
	}
	if a == nil {
		return ""
	}
	return strings.TrimRight(strings.TrimSpace(a.canonicalChainBaseURL()), "/")
}

func (a *app) customerPoolOwnerRef() string {
	if a != nil {
		if ref := strings.TrimSpace(a.defaultOrdersOwnerRef()); ref != "" {
			return chain.OrdersPrepaidNormalizeAddr(ref)
		}
	}
	return ""
}

func (a *app) customerPoolAuthHeaders(method, path string) (http.Header, error) {
	tok := poolsync.OrdersPublishToken()
	if tok == "" {
		return nil, fmt.Errorf("orders publish token not configured")
	}
	owner := a.customerPoolOwnerRef()
	if owner == "" || !chain.IsValidAddress(owner) {
		return nil, fmt.Errorf("orders owner wallet unavailable")
	}
	pub, sig, nonce, ts, err := a.signOrdersPoolOwnerProofV2(owner, method, path)
	if err != nil {
		return nil, err
	}
	h := make(http.Header)
	h.Set("Content-Type", "application/json")
	h.Set("X-Hackme-Admin-Token", tok)
	h.Set("X-Hackme-Orders-Owner-Ref", owner)
	h.Set("X-Hackme-Orders-Owner-PubKey", pub)
	h.Set("X-Hackme-Orders-Owner-Sig", sig)
	h.Set("X-Hackme-Orders-Owner-Ts", strconv.FormatInt(ts, 10))
	h.Set(ordersPoolOwnerNonceHeader, nonce)
	return h, nil
}

// tryCustomerPoolDigViaHub proxies product Dig to the hub when pool_distributed and hub URL are set.
// Returns true when the request was handled (success or error written).
func (a *app) tryCustomerPoolDigViaHub(w http.ResponseWriter, r *http.Request, req securityAuditRequest) bool {
	poolDist := true
	if req.PoolDistributed != nil {
		poolDist = *req.PoolDistributed
	}
	if !poolDist || ordersHubURL() == "" {
		return false
	}
	// Hub minting node handles pool Dig locally — do not HTTP-loop to self.
	if a.ordersPoolHubCapable() && envBool("HACKME_CHAIN_MINTING_HUB", false) {
		return false
	}
	body, err := json.Marshal(req)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_json", "encode failed", nil)
		return true
	}
	a.proxyOrdersPoolHub(w, r, "/api/orders/pool/dig", body)
	return true
}

func (a *app) customerForwardsHuntToHub() bool {
	if a == nil || ordersHubURL() == "" {
		return false
	}
	return !(a.ordersPoolHubCapable() && envBool("HACKME_CHAIN_MINTING_HUB", false))
}

// customerHubHuntCreateRejected mirrors hub pool create rules so a product
// Orders node fail-closes before forwarding a customer filesystem path.
func customerHubHuntCreateRejected(req hunt.CreateRequest) (code, message string, rejected bool) {
	hire, diff, hubPin := false, false, false
	if pkg, err := hunt.ResolveHuntCreatePackage(req); err == nil {
		hire = hunt.IsHirePackage(pkg)
		diff = hunt.IsDiffPackage(pkg)
		hubPin = hire || (diff && hunt.DiffCommitBuildRequested(req))
	}
	if req.Repo != nil && strings.TrimSpace(req.Repo.Path) != "" {
		return "hub_local_repo_unsupported",
			"hub pool Hunt rejects a customer path and inventory.path for Lite/Standard/Heavy — compiled harness attach is not a Start path. Use catalog:true + target_id, or hunt_harness / two-commit hunt_diff with a public git_url + commit pin",
			true
	}
	if req.Repo != nil && strings.TrimSpace(req.Repo.GitURL) != "" && !hubPin {
		return "hub_local_repo_unsupported",
			"hub pool Hunt rejects a customer git_url for Lite/Standard/Heavy — compiled harness attach is not a Start path. Use catalog:true + target_id, or hunt_harness / two-commit hunt_diff with a public git_url + commit pin",
			true
	}
	if hubPin && req.Repo != nil && strings.TrimSpace(req.Repo.GitURL) != "" {
		if err := hunt.ValidateHireHubGitURL(req.Repo.GitURL); err != nil {
			return "hub_git_url_rejected", "git_url rejected", true
		}
	}
	if req.Inventory != nil && strings.TrimSpace(req.Inventory.Path) != "" {
		return "hub_inventory_path_unsupported",
			"hub pool Hunt rejects a customer path and inventory.path for Lite/Standard/Heavy — compiled harness attach is not a Start path. Use catalog:true + target_id",
			true
	}
	if !hire && !diff && (strings.TrimSpace(req.HarnessHash) != "" || strings.TrimSpace(req.HarnessContentSHA256) != "") {
		return "hub_harness_attach_unsupported",
			"hub pool Hunt rejects compiled harness_hash attach for Lite/Standard/Heavy — compiled harness attach is not a Start path. Use catalog:true + target_id, or hunt_harness / two-commit hunt_diff with a public git_url + commit pin",
			true
	}
	if strings.TrimSpace(req.LeftHarness) != "" || strings.TrimSpace(req.RightHarness) != "" || strings.TrimSpace(req.CorpusDir) != "" {
		return "hub_diff_path_unsupported",
			"hub differential cannot accept local harness paths or corpus_dir — use catalog target ids or published harness hashes",
			true
	}
	return "", "", false
}

func (a *app) tryCustomerPoolHuntViaHub(w http.ResponseWriter, r *http.Request, req hunt.CreateRequest) bool {
	hireOrDiff := false
	if pkg, err := hunt.ResolveHuntCreatePackage(req); err == nil {
		hireOrDiff = hunt.IsHirePackage(pkg) || hunt.IsDiffPackage(pkg)
	}
	// hunt_diff executes on the hub coordinator, not pool workers. A product
	// Orders node still has to forward the paid create, even if the caller
	// left pool_distributed false.
	if (!req.PoolDistributed && !hireOrDiff) || ordersHubURL() == "" {
		return false
	}
	if a.ordersPoolHubCapable() && envBool("HACKME_CHAIN_MINTING_HUB", false) {
		return false
	}
	if code, message, rejected := customerHubHuntCreateRejected(req); rejected {
		writeAPIError(w, http.StatusBadRequest, code, message, nil)
		return true
	}
	body, err := json.Marshal(req)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_json", "encode failed", nil)
		return true
	}
	a.proxyOrdersPoolHub(w, r, "/api/orders/pool/hunt", body)
	return true
}

func (a *app) proxyOrdersPoolHub(w http.ResponseWriter, r *http.Request, path string, body []byte) {
	ctx := context.Background()
	if r != nil {
		ctx = r.Context()
	}
	hdr, err := a.customerPoolAuthHeaders(http.MethodPost, path)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "pool_unavailable", err.Error(), nil)
		return
	}
	if r != nil {
		if k := strings.TrimSpace(r.Header.Get(idempotencyHeader)); k != "" {
			hdr.Set(idempotencyHeader, k)
		}
	}
	base := ordersHubURL()
	url := base + path
	timeout := 90 * time.Second
	if strings.Contains(path, "/api/orders/pool/hunt") {
		// Hire and two-commit differential pin and compile before escrow.
		timeout = 12 * time.Minute
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, "pool_unavailable", err.Error(), nil)
		return
	}
	httpReq.Header = hdr
	// HTTP/1.1 with public TLS. Go HTTP/2 to hackme.tech stalls on some Windows
	// paths. The origin pin is not used here: origin TLS is not publicly trusted.
	resp, err := netutil.HTTPClientHTTP1NoRedirect(timeout).Do(httpReq)
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, "pool_unavailable",
			"hub pool unreachable: "+err.Error(), map[string]any{"hub_url": base})
		return
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		// Hub minting returns relative report/gate/pulse URLs. Customer Orders must
		// rewrite them to absolute hub URLs so CLI/dashboard never open a local mirror.
		var parsed map[string]any
		if json.Unmarshal(raw, &parsed) == nil {
			id := strings.TrimSpace(toString(parsed["campaign_id"]))
			if id == "" {
				if camp, ok := parsed["campaign"].(map[string]any); ok {
					id = strings.TrimSpace(toString(camp["id"]))
				}
			}
			if id != "" {
				mergeDeliverableURLs(parsed, id)
			}
			if mirrorErr := a.mirrorHubPoolCampaignLocal(ctx, raw); mirrorErr != nil {
				parsed["local_mirror_warning"] = mirrorErr.Error()
			}
			writeJSON(w, parsed)
			return
		}
		if mirrorErr := a.mirrorHubPoolCampaignLocal(ctx, raw); mirrorErr != nil {
			writeAPIError(w, http.StatusBadGateway, "local_mirror_failed", mirrorErr.Error(), map[string]any{"hub_url": base})
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(raw)
		return
	}
	var parsed map[string]any
	code := "pool_unavailable"
	msg := strings.TrimSpace(string(raw))
	if json.Unmarshal(raw, &parsed) == nil {
		if c, ok := parsed["code"].(string); ok && c != "" {
			code = c
		}
		if e, ok := parsed["error"].(string); ok && e != "" {
			msg = e
		}
	}
	if msg == "" {
		msg = fmt.Sprintf("hub pool HTTP %d", resp.StatusCode)
	}
	st := resp.StatusCode
	if st < 400 {
		st = http.StatusBadGateway
	}
	writeAPIError(w, st, code, msg, map[string]any{"hub_url": base, "hub_status": resp.StatusCode})
}

// mirrorHubPoolCampaignLocal stores a UI-facing campaign row without local escrow.
func (a *app) mirrorHubPoolCampaignLocal(ctx context.Context, hubJSON []byte) error {
	if a == nil || a.db == nil {
		return nil
	}
	var resp struct {
		OK                  bool           `json:"ok"`
		CampaignID          string         `json:"campaign_id"`
		CustomerReportToken string         `json:"customer_report_token"`
		OrdersOwnerSecret   string         `json:"orders_owner_secret"`
		Campaign            map[string]any `json:"campaign"`
		HubPool             bool           `json:"hub_pool"`
		PoolDistributed     bool           `json:"pool_distributed"`
		Pending             bool           `json:"pending"`
	}
	if err := json.Unmarshal(hubJSON, &resp); err != nil {
		return err
	}
	id := strings.TrimSpace(resp.CampaignID)
	if id == "" && resp.Campaign != nil {
		id = strings.TrimSpace(toString(resp.Campaign["id"]))
	}
	if id == "" {
		return nil
	}
	owner := a.customerPoolOwnerRef()
	title := id
	if resp.Campaign != nil {
		if t := strings.TrimSpace(toString(resp.Campaign["title"])); t != "" {
			title = t
		}
	}
	ctype := "property"
	if resp.Campaign != nil {
		if t := strings.TrimSpace(toString(resp.Campaign["campaign_type"])); t != "" {
			ctype = t
		}
	}
	budgetRuns := 64
	budgetSeconds := 3600
	targetRef := ""
	status := "running"
	if resp.Campaign != nil {
		if n := intFromAny(resp.Campaign["budget_runs"]); n > 0 {
			budgetRuns = n
		}
		if n := intFromAny(resp.Campaign["budget_seconds"]); n > 0 {
			budgetSeconds = n
		}
		targetRef = strings.TrimSpace(toString(resp.Campaign["target_ref"]))
		if st := strings.TrimSpace(strings.ToLower(toString(resp.Campaign["status"]))); st != "" {
			status = st
		}
	}
	if resp.Pending || status == escrowV2CampaignPending || status == "awaiting_launch" {
		status = escrowV2CampaignPending
	}
	cfg := map[string]any{
		"pool_distributed":   true,
		"hub_pool":           true,
		"orders_pool_mirror": true,
		"hub_url":            ordersHubURL(),
		"auto_runner":        "0",
	}
	reportHash := ""
	if tok := strings.TrimSpace(resp.CustomerReportToken); tok != "" {
		reportHash = reportTokenHash(tok)
	}
	now := time.Now().Unix()
	_, err := a.db.ExecContext(ctx, `
		INSERT INTO fuzz_campaigns
		 (id, campaign_type, status, title, description, owner_ref, task_id, target_ref, budget_runs, budget_seconds,
		  config_json, summary_json, report_token_hash, report_token_issued_at, created_at, started_at, completed_at)
		 VALUES (?, ?, ?, ?, '', ?, '', ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)
		 ON CONFLICT(id) DO UPDATE SET
		   status=CASE WHEN fuzz_campaigns.status IN ('completed','cancelled','failed') THEN fuzz_campaigns.status ELSE excluded.status END,
		   target_ref=CASE WHEN excluded.target_ref!='' THEN excluded.target_ref ELSE fuzz_campaigns.target_ref END,
		   config_json=excluded.config_json, summary_json=excluded.summary_json,
		   report_token_hash=CASE WHEN excluded.report_token_hash!='' THEN excluded.report_token_hash ELSE fuzz_campaigns.report_token_hash END`,
		id, ctype, status, title, owner, targetRef, budgetRuns, budgetSeconds,
		marshalMapJSON(cfg),
		marshalMapJSON(map[string]any{"hub_pool": true, "pool_register_status": "ok", "execution": "hub_pool"}),
		reportHash, now, now, now)
	if err != nil {
		return err
	}
	if sec := strings.TrimSpace(resp.OrdersOwnerSecret); sec != "" {
		a.persistOrdersOwnerSecret(ctx, id, sec)
	}
	if tok := strings.TrimSpace(resp.CustomerReportToken); tok != "" {
		a.persistHubPoolReportToken(id, tok)
	}
	return nil
}

// hubPoolCIProxyTimeout covers hub Hunt CI freeze/replay on a product Orders
// node: public pin clone (180s) plus hub replay window (wall up to 5m + 30s),
// with a small margin so a still-running hub call is not aborted as
// hub_ci_unavailable. The process WriteTimeout stays 120s; CI handlers extend
// the per-request write deadline to this window.
const hubPoolCIProxyTimeout = 9 * time.Minute

func extendCIHuntWriteDeadline(w http.ResponseWriter) {
	if w == nil {
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(hubPoolCIProxyTimeout))
}

func hubPoolReportTokenDirPublic(dir string) bool {
	clean := filepath.Clean(dir)
	slash := filepath.ToSlash(clean)
	return strings.Contains(slash, "/web/site") || strings.HasSuffix(slash, "/web") || strings.Contains(slash, "/web/")
}

func (a *app) hubPoolReportTokenDir() string {
	var dir string
	if a != nil && strings.TrimSpace(a.dataDir) != "" {
		dir = filepath.Join(a.dataDir, "hub_pool_report_tokens")
	} else if d := strings.TrimSpace(os.Getenv("HACKME_DATA_DIR")); d != "" {
		dir = filepath.Join(d, "hub_pool_report_tokens")
	}
	if dir == "" || hubPoolReportTokenDirPublic(dir) {
		return ""
	}
	return dir
}

func sanitizeHubPoolCampaignID(campaignID string) (string, error) {
	campaignID = strings.TrimSpace(campaignID)
	if campaignID == "" || len(campaignID) > 128 {
		return "", fmt.Errorf("campaign_id invalid")
	}
	for _, r := range campaignID {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' || r == '.' {
			continue
		}
		return "", fmt.Errorf("campaign_id invalid")
	}
	if strings.Contains(campaignID, "..") {
		return "", fmt.Errorf("campaign_id invalid")
	}
	return campaignID, nil
}

func (a *app) persistHubPoolReportToken(campaignID, tok string) {
	tok = strings.TrimSpace(tok)
	id, err := sanitizeHubPoolCampaignID(campaignID)
	if err != nil || tok == "" {
		return
	}
	dir := a.hubPoolReportTokenDir()
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	path := filepath.Join(dir, id)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(tok+"\n"), 0o600); err != nil {
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return
	}
	_ = os.Chmod(path, 0o600)
}

func (a *app) loadHubPoolReportToken(campaignID string) string {
	id, err := sanitizeHubPoolCampaignID(campaignID)
	if err != nil {
		return ""
	}
	dir := a.hubPoolReportTokenDir()
	if dir == "" {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(dir, id))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.SplitN(string(b), "\n", 2)[0])
}

func hubPoolMirrorLiveStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "planned", "running", "paused", "completed", "cancelled", "failed":
		return true
	default:
		return false
	}
}

func (a *app) isCustomerHubPoolMirror(ctx context.Context, campaignID string) bool {
	if a == nil || a.db == nil {
		return false
	}
	if a.ordersPoolHubCapable() && envBool("HACKME_CHAIN_MINTING_HUB", false) {
		return false
	}
	if a.hubPoolAuthorityURL() == "" {
		return false
	}
	var cfgRaw string
	if err := a.db.QueryRowContext(ctx, `SELECT COALESCE(config_json,'{}') FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&cfgRaw); err != nil {
		return false
	}
	cfg := parseMapJSON(cfgRaw)
	return hubPoolCampaign(cfg) || poolEscrowMirrorCampaign(cfg) ||
		poolDistributedHubForward(cfg)
}

func (a *app) applyHubPoolMirrorStatus(ctx context.Context, campaignID, next string) error {
	if a == nil || a.db == nil {
		return nil
	}
	next = strings.ToLower(strings.TrimSpace(next))
	if next == "" {
		return nil
	}
	if next == "awaiting_launch" {
		next = escrowV2CampaignPending
	}
	switch next {
	case escrowV2CampaignPending, "planned", "running", "paused", "completed", "cancelled", "failed":
	default:
		return nil
	}
	var cur string
	if err := a.db.QueryRowContext(ctx, `SELECT COALESCE(status,'') FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&cur); err != nil {
		return err
	}
	cur = strings.ToLower(strings.TrimSpace(cur))
	if cur == "completed" || cur == "cancelled" || cur == "failed" {
		return nil
	}
	if next == cur {
		return nil
	}
	// Do not walk a launched mirror back to pending escrow.
	if (next == escrowV2CampaignPending) && hubPoolMirrorLiveStatus(cur) {
		return nil
	}
	now := time.Now().Unix()
	started := int64(0)
	if next == "running" || next == "paused" || next == "completed" || next == "failed" {
		started = now
	}
	completed := int64(0)
	if next == "completed" || next == "cancelled" || next == "failed" {
		completed = now
	}
	_, err := a.db.ExecContext(ctx,
		`UPDATE fuzz_campaigns
		 SET status=?,
		     started_at=CASE WHEN ? > 0 AND started_at=0 THEN ? ELSE started_at END,
		     completed_at=CASE WHEN ? IN ('completed','cancelled','failed') AND completed_at=0 THEN ? ELSE completed_at END
		 WHERE id=? AND lower(status)=?`,
		next, started, started, next, completed, campaignID, cur)
	return err
}

func (a *app) fetchHubPoolCampaignPulseStatus(ctx context.Context, campaignID, reportTok string) (string, error) {
	base := a.hubPoolAuthorityURL()
	reportTok = strings.TrimSpace(reportTok)
	if base == "" || reportTok == "" || campaignID == "" {
		return "", nil
	}
	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodGet, base+"/api/fuzz/campaigns/"+campaignID+"/pulse", nil)
	if err != nil {
		return "", err
	}
	httpReq.Header.Set("X-Hackme-Report-Token", reportTok)
	resp, err := netutil.HTTPClientHTTP1NoRedirect(8 * time.Second).Do(httpReq)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("hub pulse HTTP %d", resp.StatusCode)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", err
	}
	st := strings.ToLower(strings.TrimSpace(toString(parsed["status"])))
	if st == "" {
		if camp, ok := parsed["campaign"].(map[string]any); ok {
			st = strings.ToLower(strings.TrimSpace(toString(camp["status"])))
		}
	}
	return st, nil
}

// refreshHubPoolMirrorStatus copies hub/coordinator launch state onto a
// customer hub-pool mirror. Local escrow is never created. Unreachable hub
// leaves the stored row unchanged so unlaunched pending stays pending.
func (a *app) refreshHubPoolMirrorStatus(ctx context.Context, campaignID, reportTok string) {
	if !a.isCustomerHubPoolMirror(ctx, campaignID) {
		return
	}
	tok := strings.TrimSpace(reportTok)
	if tok == "" {
		tok = a.loadHubPoolReportToken(campaignID)
	}
	if st, err := a.fetchHubPoolCampaignPulseStatus(ctx, campaignID, tok); err == nil && st != "" {
		_ = a.applyHubPoolMirrorStatus(ctx, campaignID, st)
	}
	var cur string
	if err := a.db.QueryRowContext(ctx, `SELECT COALESCE(status,'') FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&cur); err != nil {
		return
	}
	cur = strings.ToLower(strings.TrimSpace(cur))
	if cur == escrowV2CampaignPending || cur == "awaiting_launch" || cur == "planned" || cur == "running" || cur == "paused" {
		_ = a.syncPoolCampaignProgressFromCoordinator(ctx, campaignID)
	}
}

func (a *app) postHubPoolCampaignAction(ctx context.Context, action, campaignID string) (map[string]any, error) {
	base := a.hubPoolAuthorityURL()
	if base == "" {
		return nil, fmt.Errorf("hub authority URL not set (HACKME_ORDERS_HUB_URL or HACKME_CANONICAL_CHAIN_URL)")
	}
	if a.ordersPoolHubCapable() && envBool("HACKME_CHAIN_MINTING_HUB", false) {
		return nil, nil
	}
	hdr, err := a.customerPoolAuthHeaders(http.MethodPost, "/api/orders/pool/"+action)
	if err != nil {
		return nil, err
	}
	body, _ := json.Marshal(map[string]any{"campaign_id": campaignID})
	reqCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, base+"/api/orders/pool/"+action, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header = hdr
	resp, err := netutil.HTTPClientHTTP1NoRedirect(90 * time.Second).Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("hub %s unreachable: %w", action, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var parsed map[string]any
	_ = json.Unmarshal(raw, &parsed)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Hub cancel/finalize marks the campaign terminal, then returns 409 while
		// unused escrow is still closing. That is an accepted close, not a failure.
		if hubPoolCloseAcceptedPending(resp.StatusCode, parsed) {
			return parsed, nil
		}
		msg := strings.TrimSpace(string(raw))
		if parsed != nil {
			if e, ok := parsed["error"].(string); ok && e != "" {
				msg = e
			}
		}
		if msg == "" {
			msg = fmt.Sprintf("hub %s HTTP %d", action, resp.StatusCode)
		}
		return parsed, fmt.Errorf("%s", msg)
	}
	return parsed, nil
}

func hubPoolCloseAcceptedPending(statusCode int, parsed map[string]any) bool {
	if statusCode != http.StatusConflict || parsed == nil {
		return false
	}
	code, _ := parsed["code"].(string)
	if !strings.EqualFold(strings.TrimSpace(code), "escrow_close_pending") {
		return false
	}
	st, _ := parsed["status"].(string)
	st = strings.ToLower(strings.TrimSpace(st))
	return st == "cancelled" || st == "completed"
}

// cancelHubPoolCampaign asks the hub to stop miners and refund unused escrow to prepaid.
func (a *app) cancelHubPoolCampaign(ctx context.Context, campaignID string) (map[string]any, error) {
	return a.postHubPoolCampaignAction(ctx, "cancel", campaignID)
}

// finalizeHubPoolCampaign asks the hub to finalize escrow after budget/work completes.
func (a *app) finalizeHubPoolCampaign(ctx context.Context, campaignID string) (map[string]any, error) {
	return a.postHubPoolCampaignAction(ctx, "finalize", campaignID)
}

// fetchHubOrdersPrepaidHMC reads authoritative tenant prepaid from the hub (rc20 UI).
func (a *app) fetchHubOrdersPrepaidHMC(ctx context.Context) (float64, error) {
	base := ordersHubURL()
	if base == "" {
		return 0, fmt.Errorf("HACKME_ORDERS_HUB_URL not set")
	}
	if a.ordersPoolHubCapable() && envBool("HACKME_CHAIN_MINTING_HUB", false) {
		owner := ""
		if a.signer != nil {
			owner = chain.OrdersPrepaidNormalizeAddr(a.signer.Address())
		}
		return a.chain.GetOrdersPrepaidHMC(ctx, owner)
	}
	hdr, err := a.customerPoolAuthHeaders(http.MethodGet, "/api/orders/pool/prepaid")
	if err != nil {
		return 0, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodGet, base+"/api/orders/pool/prepaid", nil)
	if err != nil {
		return 0, err
	}
	httpReq.Header = hdr
	resp, err := netutil.HTTPClientHTTP1NoRedirect(12 * time.Second).Do(httpReq)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, fmt.Errorf("hub prepaid HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var parsed struct {
		OK           bool    `json:"ok"`
		SpendableHMC float64 `json:"spendable_hmc"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return 0, err
	}
	return parsed.SpendableHMC, nil
}

// fetchHubOrdersEscrowLockedHMC reads hub-held Dig/Hunt escrow for this tenant.
// A missing field means an older hub; callers must not treat that as zero locked.
func (a *app) fetchHubOrdersEscrowLockedHMC(ctx context.Context) (float64, bool, error) {
	base := ordersHubURL()
	if base == "" {
		return 0, false, fmt.Errorf("HACKME_ORDERS_HUB_URL not set")
	}
	if a.ordersPoolHubCapable() && envBool("HACKME_CHAIN_MINTING_HUB", false) {
		owner := ""
		if a.signer != nil {
			owner = chain.OrdersPrepaidNormalizeAddr(a.signer.Address())
		}
		hmc, _, err := a.chain.OrdersEscrowLockedHMCForPayer(ctx, owner)
		return hmc, true, err
	}
	hdr, err := a.customerPoolAuthHeaders(http.MethodGet, "/api/orders/pool/prepaid")
	if err != nil {
		return 0, false, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodGet, base+"/api/orders/pool/prepaid", nil)
	if err != nil {
		return 0, false, err
	}
	httpReq.Header = hdr
	resp, err := netutil.HTTPClientHTTP1NoRedirect(12 * time.Second).Do(httpReq)
	if err != nil {
		return 0, false, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, false, fmt.Errorf("hub prepaid HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return 0, false, err
	}
	if _, ok := parsed["escrow_locked_hmc"]; !ok {
		return 0, false, nil
	}
	return floatFromAny(parsed["escrow_locked_hmc"]), true, nil
}

// confirmOrdersFundOnHub credits tenant prepaid on the hub after a proven Fund Orders tx.
func (a *app) confirmOrdersFundOnHub(ctx context.Context, txHash string, amountUnits uint64) error {
	base := ordersHubURL()
	if base == "" {
		return nil
	}
	if a.ordersPoolHubCapable() && envBool("HACKME_CHAIN_MINTING_HUB", false) {
		// Already on hub — local CreditOrdersFundForOwner is handled by fund confirm path.
		return nil
	}
	hdr, err := a.customerPoolAuthHeaders(http.MethodPost, "/api/orders/pool/fund/confirm")
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]any{
		"tx_hash":      txHash,
		"amount_units": amountUnits,
	})
	reqCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, base+"/api/orders/pool/fund/confirm", bytes.NewReader(body))
	if err != nil {
		return err
	}
	httpReq.Header = hdr
	resp, err := netutil.HTTPClientHTTP1NoRedirect(30 * time.Second).Do(httpReq)
	if err != nil {
		return fmt.Errorf("hub fund confirm unreachable: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		var parsed map[string]any
		if json.Unmarshal(raw, &parsed) == nil {
			if e, ok := parsed["error"].(string); ok && e != "" {
				msg = e
			}
		}
		if msg == "" {
			msg = fmt.Sprintf("hub fund confirm HTTP %d", resp.StatusCode)
		}
		return fmt.Errorf("%s", msg)
	}
	return nil
}

// hubPoolCustomerGETProxied is true when this Orders node must fetch report/gate/pulse
// from the public hub instead of the local mirror (mirror has no authoritative findings).
func (a *app) hubPoolCustomerGETProxied(ctx context.Context, campaignID string) (base string, ok bool) {
	if a == nil || a.db == nil {
		return "", false
	}
	if a.ordersPoolHubCapable() && envBool("HACKME_CHAIN_MINTING_HUB", false) {
		return "", false
	}
	base = a.hubPoolAuthorityURL()
	if base == "" {
		return "", false
	}
	var cfgRaw string
	err := a.db.QueryRowContext(ctx, `SELECT COALESCE(config_json,'{}') FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&cfgRaw)
	if err != nil {
		return "", false
	}
	cfg := parseMapJSON(cfgRaw)
	if hubPoolCampaign(cfg) || poolEscrowMirrorCampaign(cfg) ||
		poolDistributedHubForward(cfg) {
		return base, true
	}
	return "", false
}

// maybeProxyHubPoolFuzzGET forwards customer report/gate/pulse/csv reads to the hub.
// Returns true when the response was written (caller must return).
func (a *app) maybeProxyHubPoolFuzzGET(w http.ResponseWriter, r *http.Request, campaignID, hubPath string) bool {
	base, ok := a.hubPoolCustomerGETProxied(r.Context(), campaignID)
	if !ok {
		return false
	}
	q := ""
	if r.URL != nil && r.URL.RawQuery != "" {
		q = "?" + r.URL.RawQuery
	}
	reqCtx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodGet, base+hubPath+q, nil)
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, "hub_report_unavailable", err.Error(), map[string]any{"hub_url": base})
		return true
	}
	// Forward only the customer report credential (+ Accept). Never forward
	// X-Hackme-Admin-Token / Authorization: those are the local node admin secret
	// and would exfiltrate HACKME_ADMIN_TOKEN to the hub (and fail hub auth anyway).
	reportTok := strings.TrimSpace(r.Header.Get("X-Hackme-Report-Token"))
	if reportTok == "" {
		writeAPIError(w, http.StatusUnauthorized, "report_token_required",
			"hub pool reports require X-Hackme-Report-Token (local admin is not forwarded)",
			map[string]any{"hub_url": base})
		return true
	}
	httpReq.Header.Set("X-Hackme-Report-Token", reportTok)
	if accept := strings.TrimSpace(r.Header.Get("Accept")); accept != "" {
		httpReq.Header.Set("Accept", accept)
	}
	resp, err := netutil.HTTPClientHTTP1NoRedirect(45 * time.Second).Do(httpReq)
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, "hub_report_unavailable",
			"hub report unreachable: "+err.Error(), map[string]any{"hub_url": base})
		return true
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	ct := resp.Header.Get("Content-Type")
	if ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Hackme-Report-Source", "hub_proxy")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(raw)
	return true
}

// maybeProxyHubPoolFuzzPOST forwards a payer-token Hunt CI freeze or replay to
// the hub. The customer mirror has no coordinator corpus or frozen baseline.
func (a *app) maybeProxyHubPoolFuzzPOST(w http.ResponseWriter, r *http.Request, campaignID, hubPath string, body []byte) bool {
	base, ok := a.hubPoolCustomerGETProxied(r.Context(), campaignID)
	if !ok {
		return false
	}
	return a.proxyHubPoolCIPOST(w, r, base, hubPath, body)
}

// presentedReportTokenMatchesHubPoolCampaign is true when the presented payer
// token hashes to a local hub-pool (or paid pool-mirror) campaign. A local-only
// campaign token must not leave this Orders node.
func (a *app) presentedReportTokenMatchesHubPoolCampaign(ctx context.Context, tok string) bool {
	if a == nil || a.db == nil {
		return false
	}
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return false
	}
	want := reportTokenHash(tok)
	rows, err := a.db.QueryContext(ctx,
		`SELECT COALESCE(report_token_hash,''), COALESCE(config_json,'{}') FROM fuzz_campaigns WHERE report_token_hash=?`,
		want)
	if err != nil {
		return false
	}
	defer rows.Close()
	matched := false
	for rows.Next() {
		var hash, cfgRaw string
		if err := rows.Scan(&hash, &cfgRaw); err != nil {
			return false
		}
		if !secretsEqualConstantTime(strings.ToLower(strings.TrimSpace(hash)), want) {
			continue
		}
		cfg := parseMapJSON(cfgRaw)
		if hubPoolCampaign(cfg) || poolEscrowMirrorCampaign(cfg) ||
			poolDistributedHubForward(cfg) {
			matched = true
		}
	}
	return matched
}

// maybeProxyMissingHubPoolCIReplay forwards a payer-token replay when this
// Orders node has no local baseline. Hub-pool freeze stores the corpus on the hub.
// The presented token must belong to a local hub-pool campaign; otherwise refuse
// without contacting the hub.
func (a *app) maybeProxyMissingHubPoolCIReplay(w http.ResponseWriter, r *http.Request, hubPath string, body []byte) bool {
	if a == nil {
		return false
	}
	if a.ordersPoolHubCapable() && envBool("HACKME_CHAIN_MINTING_HUB", false) {
		return false
	}
	base := a.hubPoolAuthorityURL()
	if base == "" {
		return false
	}
	tok := strings.TrimSpace(r.Header.Get("X-Hackme-Report-Token"))
	if tok == "" {
		return false
	}
	ctx := context.Background()
	if r != nil {
		ctx = r.Context()
	}
	if !a.presentedReportTokenMatchesHubPoolCampaign(ctx, tok) {
		return false
	}
	return a.proxyHubPoolCIPOST(w, r, base, hubPath, body)
}

func (a *app) proxyHubPoolCIPOST(w http.ResponseWriter, r *http.Request, base, hubPath string, body []byte) bool {
	reportTok := strings.TrimSpace(r.Header.Get("X-Hackme-Report-Token"))
	if reportTok == "" {
		writeAPIError(w, http.StatusUnauthorized, "report_token_required",
			"hub pool Hunt CI requires X-Hackme-Report-Token (local admin is not forwarded)",
			map[string]any{"hub_url": base})
		return true
	}
	extendCIHuntWriteDeadline(w)
	timeout := hubPoolCIProxyTimeout
	reqCtx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, base+hubPath, bytes.NewReader(body))
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, "hub_ci_unavailable", err.Error(), map[string]any{"hub_url": base})
		return true
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("X-Hackme-Report-Token", reportTok)
	resp, err := netutil.HTTPClientHTTP1NoRedirect(timeout).Do(httpReq)
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, "hub_ci_unavailable",
			"hub Hunt CI unreachable: "+err.Error(), map[string]any{"hub_url": base})
		return true
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	ct := resp.Header.Get("Content-Type")
	if ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Hackme-Report-Source", "hub_proxy")
	if resp.StatusCode == http.StatusOK {
		_ = a.mirrorHubPoolCIReplayLocal(r.Context(), raw)
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(raw)
	return true
}

// mirrorHubPoolCIReplayLocal stores the hub replay campaign so a later
// payer-token GET /gate or /pulse on this Orders node can proxy to the hub.
// The replay id is new; the original Hunt mirror does not cover it.
func (a *app) mirrorHubPoolCIReplayLocal(ctx context.Context, hubJSON []byte) error {
	if a == nil || a.db == nil {
		return nil
	}
	var resp struct {
		CampaignID          string `json:"campaign_id"`
		CustomerReportToken string `json:"customer_report_token"`
		Complete            bool   `json:"complete"`
	}
	if err := json.Unmarshal(hubJSON, &resp); err != nil {
		return err
	}
	id := strings.TrimSpace(resp.CampaignID)
	tok := strings.TrimSpace(resp.CustomerReportToken)
	if id == "" || tok == "" {
		return nil
	}
	status := "running"
	if resp.Complete {
		status = "completed"
	}
	body, err := json.Marshal(map[string]any{
		"ok":                    true,
		"campaign_id":           id,
		"hub_pool":              true,
		"pool_distributed":      true,
		"customer_report_token": tok,
		"campaign": map[string]any{
			"id":            id,
			"status":        status,
			"campaign_type": "hunt",
		},
	})
	if err != nil {
		return err
	}
	return a.mirrorHubPoolCampaignLocal(ctx, body)
}
