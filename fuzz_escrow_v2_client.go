package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"hackme/internal/chain"
)

func (a *app) escrowV2OpenRequired(ctx context.Context) bool {
	return a != nil && a.chain != nil && a.chain.EscrowOpenV2RequiredForNextBlock(ctx)
}

func (a *app) escrowV2ClientReady(ctx context.Context) bool {
	return a.escrowV2OpenRequired(ctx) && escrowOpenV2DispatchEnabled()
}

// admitEscrowV2Client reserves a pending open and queues it. It does not create
// a campaign row, stamp a spendable budget, or register coordinator work.
func (a *app) admitEscrowV2Client(ctx context.Context, campaignID, payerAddr string, budgetHMC float64, budgetRuns int, escrowSplit, feeAsset, campaignType, title, targetRef, taskID string, cfg map[string]any) (chain.EscrowPendingStatusV2, error) {
	var zero chain.EscrowPendingStatusV2
	if !a.escrowV2ClientReady(ctx) {
		return zero, fmt.Errorf("escrow v2 client path is not ready")
	}
	body, owner, err := a.chain.BuildEscrowOpenV2FromPrice(ctx, campaignID, payerAddr, budgetHMC, budgetRuns, escrowSplit, feeAsset)
	if err != nil {
		return zero, err
	}
	if cfg == nil {
		cfg = map[string]any{}
	}
	// Projection replaces the campaign config with this sealed payload. Keep the
	// customer price here so pool dispatch does not fall back to the post-fee row.
	if budgetHMC > 0 {
		cfg["budget_hmc_price"] = budgetHMC
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return zero, err
	}
	config, err := canonicalEscrowV2WorkConfig(raw)
	if err != nil {
		return zero, err
	}
	if _, err := a.chain.AdmitEscrowPendingV2(ctx, owner, body, chain.EscrowPendingWorkV2{
		CampaignType: campaignType,
		Title:        title,
		TargetRef:    targetRef,
		TaskID:       taskID,
		Config:       config,
	}); err != nil {
		return zero, err
	}
	st, err := a.chain.QueueEscrowPendingV2(ctx, owner, body.OperationID)
	if err != nil {
		_ = a.chain.CancelEscrowPendingV2(ctx, owner, body.OperationID)
		return zero, err
	}
	if err := a.reserveEscrowV2SUPDiscount(ctx, campaignID, cfg); err != nil {
		_ = a.chain.CancelEscrowPendingV2(ctx, owner, body.OperationID)
		_ = a.chain.ReleaseEscrowSUPDiscount(ctx, campaignID)
		return zero, err
	}
	return st, nil
}

func (a *app) reserveEscrowV2SUPDiscount(ctx context.Context, campaignID string, cfg map[string]any) error {
	if a == nil || a.chain == nil || cfg == nil {
		return nil
	}
	raw, ok := cfg["escrow_v2_sup_burn"]
	if !ok || raw == nil {
		return nil
	}
	blob, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	var burn chain.ServiceBurnBody
	if err := json.Unmarshal(blob, &burn); err != nil {
		return err
	}
	return a.chain.ReserveEscrowSUPDiscount(ctx, campaignID, burn.From, burn.AmountUnits)
}

// finishEscrowV2ClientOpen handles a create once v2 inclusion is required.
// It returns true when the handler must stop: either pending admission wrote
// the response, or the request failed closed without a legacy prebook.
func (a *app) finishEscrowV2ClientOpen(w http.ResponseWriter, r *http.Request, campaignID, payerAddr string, budgetHMC float64, budgetRuns int, escrowSplit, feeAsset, campaignType, title, targetRef, taskID, reportToken, reportHash string, cfg map[string]any) bool {
	if !a.escrowV2OpenRequired(r.Context()) {
		return false
	}
	if !escrowOpenV2DispatchEnabled() {
		a.dropUnstartedEscrowV2Campaign(r.Context(), campaignID)
		writeAPIError(w, http.StatusServiceUnavailable, "escrow_v2_dispatch_required",
			"new escrow opens require the v2 dispatch worker", nil)
		return true
	}
	if cfg == nil {
		cfg = map[string]any{}
	}
	if reportHash != "" {
		cfg["escrow_v2_report_token_hash"] = reportHash
	}
	if a.db != nil {
		res, err := a.db.ExecContext(r.Context(), `UPDATE fuzz_campaigns SET status=?, started_at=0, completed_at=0 WHERE id=? AND status IN ('planned','running',?)`, escrowV2CampaignPending, campaignID, escrowV2CampaignPending)
		if err != nil {
			a.dropUnstartedEscrowV2Campaign(r.Context(), campaignID)
			writeAPIError(w, http.StatusInternalServerError, "escrow_v2_pending_failed", "pending campaign status failed", nil)
			return true
		}
		if n, nerr := res.RowsAffected(); nerr != nil || n != 1 {
			a.dropUnstartedEscrowV2Campaign(r.Context(), campaignID)
			writeAPIError(w, http.StatusConflict, "escrow_v2_pending_failed", "campaign is not adoptable for a v2 open", nil)
			return true
		}
	}
	st, err := a.admitEscrowV2Client(r.Context(), campaignID, payerAddr, budgetHMC, budgetRuns, escrowSplit, feeAsset, campaignType, title, targetRef, taskID, cfg)
	if err != nil {
		_, _ = a.cancelEscrowV2PendingIfPresent(r.Context(), campaignID)
		a.dropUnstartedEscrowV2Campaign(r.Context(), campaignID)
		writeAPIError(w, http.StatusBadRequest, "escrow_v2_pending_failed", err.Error(), nil)
		return true
	}
	extra := map[string]any{}
	if reportToken != "" {
		extra["customer_report_token"] = reportToken
		extra["customer_report_header"] = "X-Hackme-Report-Token"
	}
	if c, cerr := a.getFuzzCampaign(r.Context(), campaignID); cerr == nil {
		extra["campaign"] = scrubHuntResponseCampaign(c)
	}
	if cfg != nil {
		if _, ok := cfg["escrow_v2_sup_burn"]; ok {
			extra["sup_burn_status"] = "pending_inclusion"
		}
	}
	writeEscrowV2ClientPending(w, st, extra)
	return true
}

const escrowV2CampaignPending = "pending_escrow"

func (a *app) dropUnstartedEscrowV2Campaign(ctx context.Context, campaignID string) {
	if a == nil || a.db == nil {
		return
	}
	// The client often drops while the hub is still admitting the open, and Go
	// cancels the request context. Deleting on that context leaves the pending row.
	_ = ctx
	rbCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if !a.unstartedEscrowV2CampaignReleasable(rbCtx, campaignID) {
		return
	}
	_, _ = a.db.ExecContext(rbCtx, `DELETE FROM fuzz_campaigns WHERE id=? AND NOT EXISTS (SELECT 1 FROM fuzz_campaign_escrow WHERE campaign_id=?)`, campaignID, campaignID)
}

// unstartedEscrowV2CampaignReleasable is true only when this campaign never
// opened escrow and has no live v2 admission. A cancelled request must not
// delete the campaign row out from under a queued reservation.
func (a *app) unstartedEscrowV2CampaignReleasable(ctx context.Context, campaignID string) bool {
	if a == nil || a.db == nil {
		return false
	}
	if a.chain != nil {
		if _, err := a.chain.GetFuzzEscrow(ctx, campaignID); err == nil {
			return false
		} else if !errors.Is(err, chain.ErrFuzzEscrowNotFound) {
			return false
		}
		if _, _, state, err := a.chain.EscrowPendingByCampaignV2(ctx, campaignID); err == nil {
			switch state {
			case "cancelled", "rejected", "omitted":
			default:
				return false
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return false
		}
	}
	var escrowRows int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_campaign_escrow WHERE campaign_id=?`, campaignID).Scan(&escrowRows); err != nil || escrowRows != 0 {
		return false
	}
	return true
}

// cancelUnadmittedPendingEscrow cancels a pending_escrow campaign that never
// received a live admission and never opened escrow. Customer cancel used to
// answer pending_locked forever, and the campaign id stayed occupied.
func (a *app) cancelUnadmittedPendingEscrow(ctx context.Context, campaignID string) bool {
	if a == nil || a.db == nil || a.chain == nil {
		return false
	}
	if _, err := a.chain.GetFuzzEscrow(ctx, campaignID); err == nil {
		return false
	} else if !errors.Is(err, chain.ErrFuzzEscrowNotFound) {
		return false
	}
	if _, _, state, err := a.chain.EscrowPendingByCampaignV2(ctx, campaignID); err == nil {
		switch state {
		case "cancelled", "rejected", "omitted":
		default:
			return false
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return false
	}
	res, err := a.db.ExecContext(ctx,
		`UPDATE fuzz_campaigns SET status='cancelled', completed_at=? WHERE id=? AND status=?`,
		time.Now().Unix(), campaignID, escrowV2CampaignPending)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n == 1
}

func writeEscrowV2ClientPending(w http.ResponseWriter, st chain.EscrowPendingStatusV2, extra map[string]any) {
	resp := map[string]any{
		"ok":           true,
		"pending":      true,
		"spendable":    false,
		"operation_id": st.OperationID,
		"campaign_id":  st.CampaignID,
		"body_hash":    st.BodyHash,
		"state":        st.State,
		"escrow":       nil,
	}
	for k, v := range extra {
		resp[k] = v
	}
	writeJSON(w, resp)
}

func huntEscrowV2FeeAsset(cfg map[string]any) string {
	if cfg != nil {
		if asset := strings.TrimSpace(toString(cfg["fee_asset"])); asset != "" {
			return asset
		}
	}
	return chain.FeeAssetHMC
}

// escrowV2LaunchIncomplete is true while a v2 open exists and dispatch has not
// marked the campaign started. Legacy campaigns have no pending row and stay false.
func (a *app) escrowV2LaunchIncomplete(ctx context.Context, campaignID string) bool {
	if a == nil || a.chain == nil {
		return false
	}
	_, op, state, err := a.chain.EscrowPendingByCampaignV2(ctx, campaignID)
	if err != nil {
		// Missing pending rows are legacy campaigns. Any other lookup error must
		// keep unpaid or pre-launch work locked.
		return !errors.Is(err, sql.ErrNoRows)
	}
	switch state {
	case "cancelled", "rejected", "omitted":
		return false
	case "dispatched":
		launched, lerr := a.chain.EscrowDispatchLaunchedV2(ctx, op)
		return lerr != nil || !launched
	default:
		return true
	}
}

func (a *app) escrowV2CampaignTerminal(ctx context.Context, campaignID string) bool {
	if a == nil || a.db == nil {
		return false
	}
	var status string
	if err := a.db.QueryRowContext(ctx, `SELECT COALESCE(status,'') FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&status); err != nil {
		return false
	}
	status = strings.ToLower(strings.TrimSpace(status))
	return status == "cancelled" || status == "completed"
}

func (a *app) cancelEscrowV2PendingIfPresent(ctx context.Context, campaignID string) (bool, error) {
	if a == nil || a.chain == nil {
		return false, nil
	}
	_, _, state, err := a.chain.EscrowPendingByCampaignV2(ctx, campaignID)
	if err != nil {
		return false, nil
	}
	switch state {
	case "unqueued", "queued":
		if err := a.chain.CancelEscrowPendingByCampaignV2(ctx, campaignID); err != nil {
			return true, err
		}
	case "rejected", "omitted", "cancelled":
		_ = a.chain.RecoverEscrowOpenV2(ctx)
		if a.chain != nil {
			_ = a.chain.ReleaseEscrowSUPDiscount(ctx, campaignID)
		}
	default:
		return true, fmt.Errorf("pending escrow is %s", state)
	}
	if a.db != nil {
		_, _ = a.db.ExecContext(ctx, `UPDATE fuzz_campaigns SET status='cancelled', completed_at=? WHERE id=? AND status IN (?, 'awaiting_launch', 'planned')`, time.Now().Unix(), campaignID, escrowV2CampaignPending)
	}
	return true, nil
}

func (a *app) cancelEscrowV2BeforeLaunch(ctx context.Context, campaignID string) error {
	if a.escrowV2CampaignTerminal(ctx, campaignID) {
		a.tryCloseFuzzEscrowForStatus(ctx, campaignID, "cancelled")
		return nil
	}
	if poolSyncCoordinatorConfigured() {
		_ = a.pushCoordinatorCampaignStatus(ctx, campaignID, "cancelled")
	}
	a.tryCloseFuzzEscrowForStatus(ctx, campaignID, "cancelled")
	if a.chain != nil {
		row, err := a.chain.GetFuzzEscrow(ctx, campaignID)
		if err != nil && !errors.Is(err, chain.ErrFuzzEscrowNotFound) {
			return err
		}
		if err == nil && row != nil && strings.EqualFold(strings.TrimSpace(row.Status), "open") {
			queued, qerr := a.chain.FuzzEscrowCloseQueued(ctx, campaignID)
			if qerr != nil || !queued {
				return fmt.Errorf("escrow still open after cancel")
			}
		}
	}
	if a.db != nil {
		_, err := a.db.ExecContext(ctx, `UPDATE fuzz_campaigns SET status='cancelled', completed_at=? WHERE id=? AND status IN (?, 'awaiting_launch', 'planned')`, time.Now().Unix(), campaignID, escrowV2CampaignPending)
		return err
	}
	return nil
}

func escrowV2ReportTokenHash(cfg map[string]any) string {
	if cfg == nil {
		return ""
	}
	return strings.TrimSpace(toString(cfg["escrow_v2_report_token_hash"]))
}
