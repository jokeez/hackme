package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"hackme/internal/chain"
)

func escrowOpenV2DispatchEnabled() bool {
	return envBool("HACKME_ESCROW_OPEN_V2_DISPATCH", false) && chain.EscrowOpenV2ActivationConfigured()
}

func (a *app) startEscrowV2DispatchWorker() {
	if a == nil || a.chain == nil || !escrowOpenV2DispatchEnabled() {
		return
	}
	go func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		a.dispatchEscrowV2Once(context.Background())
		for range ticker.C {
			a.dispatchEscrowV2Once(context.Background())
		}
	}()
}

func (a *app) dispatchEscrowV2Once(ctx context.Context) {
	if a == nil || a.chain == nil {
		return
	}
	if err := a.chain.RecoverEscrowOpenV2(ctx); err != nil {
		log.Printf("escrow v2 recovery before dispatch: %v", err)
		return
	}
	rows, err := a.chain.ListEscrowDispatchPendingV2(ctx)
	if err != nil {
		log.Printf("escrow v2 dispatch list: %v", err)
		return
	}
	for _, row := range rows {
		if err := a.dispatchOneEscrowV2(ctx, row); err != nil {
			log.Printf("escrow v2 dispatch %s: %v", row.OperationID, err)
		}
	}
	launches, err := a.chain.ListEscrowDispatchLaunchV2(ctx)
	if err != nil {
		log.Printf("escrow v2 launch list: %v", err)
		return
	}
	for _, row := range launches {
		if err := a.launchOneEscrowV2(ctx, row); err != nil {
			log.Printf("escrow v2 launch %s: %v", row.OperationID, err)
		}
	}
}

func (a *app) dispatchOneEscrowV2(ctx context.Context, row chain.EscrowDispatchPendingV2) error {
	escrow, work, cfg, err := a.escrowV2DispatchPayload(ctx, row)
	if err != nil {
		return err
	}
	ownerRef := strings.TrimSpace(row.OwnerAddress)
	if ownerRef == "" || !chain.IsValidAddress(ownerRef) {
		return fmt.Errorf("dispatch owner is not an exact chain address")
	}
	if hash := escrowV2ReportTokenHash(cfg); hash != "" && a.db != nil {
		_, _ = a.db.ExecContext(ctx, `UPDATE fuzz_campaigns SET report_token_hash=? WHERE id=? AND COALESCE(report_token_hash,'')=''`, hash, row.CampaignID)
	}
	if err := a.prepareEscrowV2LocalLaunch(ctx, row.CampaignID, cfg); err != nil {
		return err
	}
	if poolDistributedCampaign(cfg) {
		regCfg := escrowV2CoordinatorConfig(cfg)
		_, err = a.registerPoolCampaignOnCoordinatorStatus(ctx, row.CampaignID, ownerRef, work.CampaignType, "planned", escrow.BudgetRuns, 0, escrow.BudgetHMC, regCfg)
		if err != nil {
			return err
		}
	}
	if _, err = a.chain.AckEscrowDispatchV2(ctx, row.OperationID, row.DispatchKey); err != nil {
		return err
	}
	return a.launchOneEscrowV2(ctx, row)
}

func (a *app) launchOneEscrowV2(ctx context.Context, row chain.EscrowDispatchPendingV2) error {
	escrow, work, cfg, err := a.escrowV2DispatchPayload(ctx, row)
	if err != nil {
		return err
	}
	ownerRef := strings.TrimSpace(row.OwnerAddress)
	if ownerRef == "" || !chain.IsValidAddress(ownerRef) {
		return fmt.Errorf("dispatch owner is not an exact chain address")
	}
	if poolDistributedCampaign(cfg) {
		regCfg := escrowV2CoordinatorConfig(cfg)
		_, err = a.registerPoolCampaignOnCoordinatorStatus(ctx, row.CampaignID, ownerRef, work.CampaignType, "running", escrow.BudgetRuns, 0, escrow.BudgetHMC, regCfg)
		if err != nil {
			return err
		}
	} else if a.db != nil {
		now := time.Now().Unix()
		if _, err := a.db.ExecContext(ctx, `UPDATE fuzz_campaigns SET status='running', started_at=CASE WHEN started_at=0 THEN ? ELSE started_at END WHERE id=? AND status IN (?, 'awaiting_launch', 'planned')`, now, row.CampaignID, escrowV2CampaignPending); err != nil {
			return err
		}
	}
	return a.chain.MarkEscrowDispatchLaunchedV2(ctx, row.OperationID)
}

func escrowV2CoordinatorConfig(cfg map[string]any) map[string]any {
	out := make(map[string]any, len(cfg))
	for k, v := range cfg {
		if k == "escrow_v2_report_token_hash" || k == "escrow_v2_poh_manifest" {
			continue
		}
		out[k] = v
	}
	return out
}

func (a *app) prepareEscrowV2LocalLaunch(ctx context.Context, campaignID string, cfg map[string]any) error {
	if a == nil || a.chain == nil || cfg == nil {
		return nil
	}
	raw, ok := cfg["escrow_v2_poh_manifest"]
	if !ok || raw == nil {
		return nil
	}
	manifest, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	var manifestID struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(manifest, &manifestID)
	if id := strings.TrimSpace(manifestID.ID); id != "" && a.db != nil {
		var n int
		if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE id=?`, id).Scan(&n); err == nil && n > 0 {
			return nil
		}
	}
	_, err = a.chain.InsertOrderTask(ctx, manifest)
	_ = campaignID
	return err
}

type escrowV2DispatchWork struct {
	CampaignType string          `json:"campaign_type"`
	Title        string          `json:"title"`
	Config       json.RawMessage `json:"config"`
}

func (a *app) escrowV2DispatchPayload(ctx context.Context, row chain.EscrowDispatchPendingV2) (*chain.FuzzEscrowRow, escrowV2DispatchWork, map[string]any, error) {
	var work escrowV2DispatchWork
	escrow, err := a.chain.GetFuzzEscrow(ctx, row.CampaignID)
	if err != nil {
		return nil, work, nil, err
	}
	if escrow == nil || !strings.EqualFold(strings.TrimSpace(escrow.Status), "open") {
		return nil, work, nil, fmt.Errorf("canonical escrow is not open")
	}
	if err := json.Unmarshal([]byte(row.ConfigJSON), &work); err != nil {
		return nil, work, nil, err
	}
	cfg := map[string]any{}
	if len(work.Config) > 0 {
		if err := json.Unmarshal(work.Config, &cfg); err != nil {
			return nil, work, nil, err
		}
	}
	cfg["title"] = work.Title
	cfg["escrow_v2_dispatch_key"] = row.DispatchKey
	cfg["escrow_v2_operation_id"] = row.OperationID
	cfg["escrow_v2_body_hash"] = row.BodyHash
	return escrow, work, cfg, nil
}

func escrowV2DispatchConfiguredLog() {
	if escrowOpenV2DispatchEnabled() {
		log.Printf("escrow v2 dispatch worker enabled")
		return
	}
	if envBool("HACKME_ESCROW_OPEN_V2_DISPATCH", false) {
		log.Printf("escrow v2 dispatch requested but activation height is unset")
	}
}
