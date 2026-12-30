package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"hackme/api/escrowv2"
	"hackme/internal/chain"
	"hackme/internal/fuzzescrow"
	"hackme/internal/poolsync"
)

func escrowOpenV2HTTPEnabled() bool {
	return envBool("HACKME_ESCROW_OPEN_V2_HTTP", false)
}

func (a *app) handleFuzzEscrowV2(w http.ResponseWriter, r *http.Request) {
	path := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/fuzz/escrow/v2"), "/")
	drainRead := r.Method == http.MethodGet && (path == "legacy-inventory" || path == "legacy-drain-plan" || path == "open-inventory" || path == "open-drain-plan" || path == "pending-no-escrow")
	if !drainRead && !escrowOpenV2HTTPEnabled() {
		http.NotFound(w, r)
		return
	}
	if a == nil || a.chain == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "escrow_v2_unavailable", "chain unavailable", nil)
		return
	}
	switch {
	case path == "legacy-inventory" && r.Method == http.MethodGet:
		// Drain rehearsal stays available while v2 client HTTP is off.
		a.handleFuzzEscrowV2LegacyInventory(w, r)
	case path == "legacy-drain-plan" && r.Method == http.MethodGet:
		a.handleFuzzEscrowV2LegacyDrainPlan(w, r)
	case path == "open-inventory" && r.Method == http.MethodGet:
		a.handleFuzzEscrowV2OpenInventory(w, r)
	case path == "open-drain-plan" && r.Method == http.MethodGet:
		a.handleFuzzEscrowV2OpenDrainPlan(w, r)
	case path == "pending-no-escrow" && r.Method == http.MethodGet:
		a.handleFuzzEscrowV2PendingNoEscrow(w, r)
	case path == "pending" && r.Method == http.MethodPost:
		a.handleFuzzEscrowV2Admit(w, r)
	case strings.HasPrefix(path, "pending/"):
		a.handleFuzzEscrowV2PendingOp(w, r, strings.TrimPrefix(path, "pending/"))
	default:
		http.NotFound(w, r)
	}
}

func (a *app) requireEscrowV2Owner(w http.ResponseWriter, r *http.Request) (string, bool) {
	if !ordersPoolPublishTokenOK(extractOrdersPoolSecret(r)) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="hackme-orders-pool"`)
		writeAPIError(w, http.StatusUnauthorized, "auth_required", "orders publish token required", nil)
		return "", false
	}
	owner := strings.TrimSpace(r.Header.Get("X-Hackme-Orders-Owner-Ref"))
	if owner == "" || !chain.IsValidAddress(owner) {
		writeAPIError(w, http.StatusBadRequest, "owner_ref_required",
			"X-Hackme-Orders-Owner-Ref must be the exact HMC debit or prepaid owner", nil)
		return "", false
	}
	return owner, true
}

func (a *app) requireEscrowV2OwnerProof(w http.ResponseWriter, r *http.Request, owner, bodyHash string) bool {
	nonce := ordersPoolOwnerNonceFromRequest(r)
	pub, sig, ts := ordersPoolOwnerProofFromRequest(r)
	if err := verifyEscrowV2OwnerProof(owner, r.Method, r.URL.Path, bodyHash, pub, sig, nonce, ts); err != nil {
		writeAPIError(w, http.StatusUnauthorized, "owner_proof_required", err.Error(), nil)
		return false
	}
	if !a.consumeOrdersPoolProofNonce(nonce) {
		writeAPIError(w, http.StatusUnauthorized, "owner_proof_replayed", "owner proof already used", nil)
		return false
	}
	return true
}

func (a *app) handleFuzzEscrowV2Admit(w http.ResponseWriter, r *http.Request) {
	tip, _, err := a.chain.Tip(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusServiceUnavailable, "escrow_v2_unavailable", "chain tip unavailable", nil)
		return
	}
	next := tip + 1
	if !chain.EscrowOpenV2ActiveForIndex(next) || !chain.EconomyInBlockActiveForIndex(next) {
		writeAPIError(w, http.StatusServiceUnavailable, "escrow_v2_inactive",
			"fuzz_escrow_open_v2 is not active for the next block", nil)
		return
	}
	if !escrowOpenV2DispatchEnabled() {
		writeAPIError(w, http.StatusServiceUnavailable, "escrow_v2_dispatch_required",
			"pending admission requires the v2 dispatch worker", nil)
		return
	}
	presented, ok := a.requireEscrowV2Owner(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	var req struct {
		Body escrowv2.Body `json:"body"`
		Work struct {
			CampaignType string          `json:"campaign_type"`
			Title        string          `json:"title"`
			TargetRef    string          `json:"target_ref"`
			TaskID       string          `json:"task_id"`
			Config       json.RawMessage `json:"config"`
		} `json:"work"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_json", "invalid pending admission json", nil)
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeAPIError(w, http.StatusBadRequest, "invalid_json", "trailing pending admission json", nil)
		return
	}
	config, err := canonicalEscrowV2HTTPWorkConfig(req.Work.Config)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_config", "pending work config must be a JSON object", nil)
		return
	}
	bodyHash, err := req.Body.Fingerprint()
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_body", "pending escrow body is not canonical", nil)
		return
	}
	if !a.requireEscrowV2OwnerProof(w, r, presented, bodyHash) {
		return
	}
	owner := escrowV2HTTPOwner(presented, req.Body.Open.PayerAddress != "")
	if err := a.chain.CheckEscrowOpenV2FeePolicy(r.Context(), req.Body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "escrow_v2_fee_policy", err.Error(), nil)
		return
	}
	if err := escrowV2HTTPProductFloor(req.Work.CampaignType, config, req.Body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "budget_too_low", err.Error(), nil)
		return
	}
	if _, err := a.chain.AdmitEscrowPendingV2(r.Context(), owner, req.Body, chain.EscrowPendingWorkV2{
		CampaignType: req.Work.CampaignType,
		Title:        req.Work.Title,
		TargetRef:    req.Work.TargetRef,
		TaskID:       req.Work.TaskID,
		Config:       config,
	}); err != nil {
		writeEscrowV2PendingError(w, err)
		return
	}
	st, err := a.chain.QueueEscrowPendingV2(r.Context(), owner, req.Body.OperationID)
	if err != nil {
		_ = a.chain.CancelEscrowPendingV2(r.Context(), owner, req.Body.OperationID)
		writeEscrowV2PendingError(w, err)
		return
	}
	writeEscrowV2PendingStatus(w, st)
}

func (a *app) handleFuzzEscrowV2PendingOp(w http.ResponseWriter, r *http.Request, rest string) {
	op, action, _ := strings.Cut(rest, "/")
	op = strings.TrimSpace(op)
	if op == "" {
		http.NotFound(w, r)
		return
	}
	presented, ok := a.requireEscrowV2Owner(w, r)
	if !ok {
		return
	}
	if !a.requireEscrowV2OwnerProof(w, r, presented, "") {
		return
	}
	owner, err := a.escrowV2PendingOwner(r, presented, op)
	if err != nil {
		writeEscrowV2PendingError(w, err)
		return
	}
	switch {
	case action == "" && r.Method == http.MethodGet:
		st, err := a.chain.EscrowPendingStatusV2(r.Context(), owner, op)
		if err != nil {
			writeEscrowV2PendingError(w, err)
			return
		}
		writeEscrowV2PendingStatus(w, st)
	case action == "cancel" && r.Method == http.MethodPost:
		st, err := a.chain.EscrowPendingStatusV2(r.Context(), owner, op)
		if err != nil {
			writeEscrowV2PendingError(w, err)
			return
		}
		switch st.State {
		case "unqueued", "queued":
			if err := a.chain.CancelEscrowPendingV2(r.Context(), owner, op); err != nil {
				writeEscrowV2PendingError(w, err)
				return
			}
		case "rejected", "omitted", "cancelled":
			_ = a.chain.RecoverEscrowOpenV2(r.Context())
			_ = a.chain.ReleaseEscrowSUPDiscount(r.Context(), st.CampaignID)
		default:
			writeEscrowV2PendingError(w, chain.ErrEscrowPendingSelected)
			return
		}
		st, err = a.chain.EscrowPendingStatusV2(r.Context(), owner, op)
		if err != nil {
			writeEscrowV2PendingError(w, err)
			return
		}
		if a.db != nil && st.CampaignID != "" {
			_, _ = a.db.ExecContext(r.Context(), `UPDATE fuzz_campaigns SET status='cancelled', completed_at=? WHERE id=? AND status IN (?, 'awaiting_launch')`, timeNowUnixApp(), st.CampaignID, escrowV2CampaignPending)
		}
		writeEscrowV2PendingStatus(w, st)
	default:
		http.NotFound(w, r)
	}
}

func (a *app) handleFuzzEscrowV2LegacyInventory(w http.ResponseWriter, r *http.Request) {
	if !requireAdminAuthStrict(w, r) {
		return
	}
	rows, err := a.chain.InventoryLegacyFuzzEscrow(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "inventory_failed", "legacy escrow inventory failed", nil)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":      true,
		"drain":   "read_only",
		"note":    "legacy rows stay until they close, including bounty_paid remainder; this inventory never refunds or reverses",
		"count":   len(rows),
		"escrows": rows,
	})
}

func (a *app) handleFuzzEscrowV2OpenInventory(w http.ResponseWriter, r *http.Request) {
	if !requireAdminAuthStrict(w, r) {
		return
	}
	rows, err := a.chain.InventoryOpenFuzzEscrowV2(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "inventory_failed", "v2 escrow inventory failed", nil)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":      true,
		"drain":   "read_only",
		"note":    "locked rows (open or bounty_paid) with an accepted fuzz_escrow_open_v2 receipt; this inventory never closes, refunds, or mixes address formats. Escrow v2 is not complete.",
		"count":   len(rows),
		"escrows": rows,
	})
}

func (a *app) handleFuzzEscrowV2OpenDrainPlan(w http.ResponseWriter, r *http.Request) {
	if !requireAdminAuthStrict(w, r) {
		return
	}
	rows, err := a.chain.PlanOpenFuzzEscrowV2Drain(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "drain_plan_failed", "v2 escrow drain plan failed", nil)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":      true,
		"drain":   "read_only",
		"note":    "close_unpaid_remainder is only for completed or cancelled v2 rows after settle drain; running and paused campaigns stay hold_until_idle; this plan never closes, refunds, or reverses. Escrow v2 is not complete.",
		"count":   len(rows),
		"escrows": rows,
	})
}

func (a *app) handleFuzzEscrowV2PendingNoEscrow(w http.ResponseWriter, r *http.Request) {
	if !requireAdminAuthStrict(w, r) {
		return
	}
	if poolsync.CoordinatorAdminToken() == "" {
		writeAPIError(w, http.StatusServiceUnavailable, "coordinator_admin_required",
			"pending no-escrow inventory needs the coordinator admin token", nil)
		return
	}
	holds, err := a.inventoryPendingSettlesWithoutHubEscrow(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, "pending_no_escrow_scan_failed",
			"coordinator pending settle scan failed", nil)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":        true,
		"drain":     "read_only",
		"hold":      "hold_for_review",
		"note":      "pending coordinator settles whose campaign has no hub escrow. This inventory never ACKs, pays, closes, or invents a payout. Escrow v2 is not complete.",
		"count":     len(holds),
		"campaigns": holds,
	})
}

type pendingNoEscrowHold struct {
	CampaignID string                      `json:"campaign_id"`
	Pending    int                         `json:"pending"`
	Kinds      map[string]int              `json:"kinds"`
	Hold       string                      `json:"hold"`
	Items      []poolsync.SettleOutboxItem `json:"items"`
}

func (a *app) inventoryPendingSettlesWithoutHubEscrow(ctx context.Context) ([]pendingNoEscrowHold, error) {
	items, err := poolsync.FetchSettleOutboxAdmin(ctx, 500)
	if err != nil {
		return nil, err
	}
	byCamp := map[string]*pendingNoEscrowHold{}
	for _, it := range items {
		cid := strings.TrimSpace(it.CampaignID)
		if cid == "" {
			continue
		}
		_, err := a.chain.GetFuzzEscrow(ctx, cid)
		if err == nil {
			continue
		}
		if !errors.Is(err, chain.ErrFuzzEscrowNotFound) {
			return nil, err
		}
		hold := byCamp[cid]
		if hold == nil {
			hold = &pendingNoEscrowHold{
				CampaignID: cid,
				Kinds:      map[string]int{},
				Hold:       "hold_for_review",
			}
			byCamp[cid] = hold
		}
		hold.Pending++
		hold.Kinds[strings.TrimSpace(it.Kind)]++
		hold.Items = append(hold.Items, it)
	}
	out := make([]pendingNoEscrowHold, 0, len(byCamp))
	for _, hold := range byCamp {
		out = append(out, *hold)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CampaignID < out[j].CampaignID })
	return out, nil
}

func (a *app) handleFuzzEscrowV2LegacyDrainPlan(w http.ResponseWriter, r *http.Request) {
	if !requireAdminAuthStrict(w, r) {
		return
	}
	rows, err := a.chain.PlanLegacyFuzzEscrowDrain(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "drain_plan_failed", "legacy escrow drain plan failed", nil)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":      true,
		"drain":   "read_only",
		"note":    "close_unpaid_remainder is only for completed or cancelled rows after settle drain; running campaigns stay hold_until_idle; this plan never closes, refunds, or reverses",
		"count":   len(rows),
		"escrows": rows,
	})
}

func writeEscrowV2PendingStatus(w http.ResponseWriter, st chain.EscrowPendingStatusV2) {
	spendable := st.State == "dispatched"
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":           true,
		"pending":      !spendable && st.State != "rejected" && st.State != "omitted" && st.State != "cancelled",
		"spendable":    spendable,
		"operation_id": st.OperationID,
		"campaign_id":  st.CampaignID,
		"body_hash":    st.BodyHash,
		"state":        st.State,
	})
}

func canonicalEscrowV2WorkConfig(raw json.RawMessage) ([]byte, error) {
	return canonicalEscrowV2Config(raw, false)
}

func canonicalEscrowV2HTTPWorkConfig(raw json.RawMessage) ([]byte, error) {
	return canonicalEscrowV2Config(raw, true)
}

func canonicalEscrowV2Config(raw json.RawMessage, stripHubKeys bool) ([]byte, error) {
	if len(raw) == 0 {
		return nil, errors.New("empty config")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil, errors.New("config object")
	}
	for _, key := range []string{"escrow_v2_dispatch_key", "escrow_v2_operation_id", "escrow_v2_body_hash", "orders_owner_secret"} {
		delete(obj, key)
	}
	if stripHubKeys {
		for _, key := range []string{"escrow_v2_poh_manifest", "escrow_v2_sup_burn", "escrow_v2_report_token_hash"} {
			delete(obj, key)
		}
	}
	return json.Marshal(obj)
}

func escrowV2HTTPOwner(presented string, prepaid bool) string {
	presented = strings.TrimSpace(presented)
	if !prepaid {
		return presented
	}
	if owner := chain.OrdersPrepaidNormalizeAddr(presented); owner != "" {
		return owner
	}
	return presented
}

func (a *app) escrowV2PendingOwner(r *http.Request, presented, op string) (string, error) {
	if _, err := a.chain.EscrowPendingStatusV2(r.Context(), presented, op); err == nil {
		return presented, nil
	} else if !errors.Is(err, chain.ErrEscrowPendingOwner) {
		return "", err
	}
	if normalized := chain.OrdersPrepaidNormalizeAddr(presented); normalized != "" && normalized != presented {
		if _, err := a.chain.EscrowPendingStatusV2(r.Context(), normalized, op); err == nil {
			return normalized, nil
		}
	}
	return "", chain.ErrEscrowPendingOwner
}

func timeNowUnixApp() int64 {
	now := time.Now().Unix()
	if now <= 0 {
		return 1
	}
	return now
}

func escrowV2HTTPProductFloor(campaignType string, config []byte, body escrowv2.Body) error {
	price := chain.UnitsToHMC(body.Open.DebitUnits)
	if body.Open.FeeAsset != chain.FeeAssetHMC && body.Open.FeeAsset != "HMC" {
		price = chain.UnitsToHMC(body.Open.BudgetUnits)
	}
	switch strings.ToLower(strings.TrimSpace(campaignType)) {
	case "hunt":
		pkg := ""
		var cfg map[string]any
		if json.Unmarshal(config, &cfg) == nil {
			if v, ok := cfg["hunt_package"].(string); ok {
				pkg = v
			} else if v, ok := cfg["package"].(string); ok {
				pkg = v
			}
		}
		if min := fuzzescrow.MinBudgetHMCForHuntPackage(pkg); price+1e-12 < min {
			return errors.New("hunt package requires a higher customer budget")
		}
	case "dig", "property":
		pkg := ""
		var cfg map[string]any
		if json.Unmarshal(config, &cfg) == nil {
			if v, ok := cfg["dig_package"].(string); ok {
				pkg = v
			}
		}
		if min := fuzzescrow.MinBudgetHMCForDigPackage(pkg); price+1e-12 < min {
			return errors.New("dig package requires a higher customer budget")
		}
	}
	return nil
}

func writeEscrowV2PendingError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, chain.ErrEscrowPendingOwner):
		writeAPIError(w, http.StatusForbidden, "owner_mismatch", "pending owner mismatch", nil)
	case errors.Is(err, chain.ErrEscrowPendingSelected):
		writeAPIError(w, http.StatusConflict, "selected", "selected operation cannot be cancelled", nil)
	case errors.Is(err, chain.ErrEscrowIntentTerminal):
		writeAPIError(w, http.StatusConflict, "terminal", "pending operation is terminal", nil)
	case errors.Is(err, chain.ErrEscrowIntentConflict):
		writeAPIError(w, http.StatusConflict, "conflict", "pending operation conflict", nil)
	case errors.Is(err, chain.ErrFuzzInsufficientBalance):
		writeAPIError(w, http.StatusPaymentRequired, "insufficient_balance", "insufficient reserved availability", nil)
	default:
		writeAPIError(w, http.StatusBadRequest, "pending_rejected", "pending escrow request rejected", nil)
	}
}
