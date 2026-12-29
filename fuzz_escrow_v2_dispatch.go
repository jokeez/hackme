package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"hackme/internal/chain"
	"hackme/internal/fuzzengine"
	"hackme/internal/fuzzingcli"
	"hackme/internal/hunt"
	"hackme/internal/poolfuzz"
	"hackme/internal/poolsync"
)

// ensureEscrowV2PoolPackage fills the publish-token package a pool register
// requires. Older pending Dig opens sealed the work config before dig_package
// was stamped, and those rows must still launch after inclusion.
func ensureEscrowV2PoolPackage(cfg map[string]any, campaignType string) {
	if cfg == nil {
		return
	}
	if strings.TrimSpace(toString(cfg["dig_package"])) != "" || strings.TrimSpace(toString(cfg["hunt_package"])) != "" || strings.TrimSpace(toString(cfg["guard_pack"])) != "" {
		return
	}
	if strings.EqualFold(strings.TrimSpace(campaignType), "hunt") {
		cfg["hunt_package"] = "hunt_lite"
		return
	}
	cfg["dig_package"] = fuzzingcli.DigPackageFromDepthTier(fuzzengine.ParseDepthTier(cfg))
}

func (a *app) persistEscrowV2PoolPackage(ctx context.Context, campaignID string, cfg map[string]any) error {
	if a == nil || a.db == nil || cfg == nil || strings.TrimSpace(campaignID) == "" {
		return nil
	}
	var raw string
	if err := a.db.QueryRowContext(ctx, `SELECT COALESCE(config_json,'{}') FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&raw); err != nil {
		return err
	}
	stored := parseMapJSON(raw)
	changed := false
	for _, key := range []string{"dig_package", "hunt_package", "guard_pack"} {
		if strings.TrimSpace(toString(stored[key])) == "" && strings.TrimSpace(toString(cfg[key])) != "" {
			stored[key] = cfg[key]
			changed = true
		}
	}
	if !changed {
		return nil
	}
	_, err := a.db.ExecContext(ctx, `UPDATE fuzz_campaigns SET config_json=? WHERE id=?`, marshalMapJSON(stored), campaignID)
	return err
}

// syncEscrowV2HuntHarness uploads a Hunt harness only after the v2 open is
// included. Create keeps the local artifact and leaves the coordinator empty.
func (a *app) syncEscrowV2HuntHarness(ctx context.Context, campaignType string, cfg map[string]any) error {
	if cfg == nil || !poolDistributedCampaign(cfg) {
		return nil
	}
	if !strings.EqualFold(strings.TrimSpace(campaignType), "hunt") && strings.TrimSpace(toString(cfg["harness_hash"])) == "" {
		return nil
	}
	if deferred, _ := cfg["harness_build_deferred"].(bool); deferred {
		return nil
	}
	if err := a.syncHuntHarnessToCoordinator(ctx, cfg); err != nil {
		return err
	}
	a.syncCorpusNamespaceToCoordinator(ctx, cfg)
	return nil
}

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

// finishTerminalEscrowDispatchV2 closes escrow for a cancelled or completed
// campaign, then acknowledges the dispatch. The outbox stays pending while the
// close has not landed or been queued, so the next poll can retry. A 404 close
// exception still requires a pending, unacked dispatch, so ACK waits for that
// close. The campaign is not relaunched.
func (a *app) finishTerminalEscrowDispatchV2(ctx context.Context, row chain.EscrowDispatchPendingV2) error {
	if a.chain == nil {
		return fmt.Errorf("terminal dispatch %s: chain unavailable", row.CampaignID)
	}
	closeStatus := "cancelled"
	if a.db != nil {
		var status string
		if err := a.db.QueryRowContext(ctx, `SELECT COALESCE(status,'') FROM fuzz_campaigns WHERE id=?`, row.CampaignID).Scan(&status); err == nil {
			if strings.EqualFold(strings.TrimSpace(status), "completed") {
				closeStatus = "completed"
			}
		}
	}
	a.tryCloseFuzzEscrowForStatus(ctx, row.CampaignID, closeStatus)
	esc, err := a.chain.GetFuzzEscrow(ctx, row.CampaignID)
	if err != nil && !errors.Is(err, chain.ErrFuzzEscrowNotFound) {
		return err
	}
	if err == nil && esc != nil && !strings.EqualFold(strings.TrimSpace(esc.Status), "closed") {
		queued, qerr := a.chain.FuzzEscrowCloseQueued(ctx, row.CampaignID)
		if qerr != nil {
			return qerr
		}
		if !queued {
			return fmt.Errorf("terminal dispatch %s waiting for escrow close", row.CampaignID)
		}
	}
	if _, err := a.chain.AckEscrowDispatchV2(ctx, row.OperationID, row.DispatchKey); err != nil {
		return err
	}
	return a.chain.MarkEscrowDispatchLaunchedV2(ctx, row.OperationID)
}

func (a *app) dispatchOneEscrowV2(ctx context.Context, row chain.EscrowDispatchPendingV2) error {
	if a.escrowV2CampaignTerminal(ctx, row.CampaignID) {
		return a.finishTerminalEscrowDispatchV2(ctx, row)
	}
	escrow, work, cfg, err := a.escrowV2DispatchPayload(ctx, row)
	if err != nil {
		return err
	}
	ownerRef := a.escrowV2DispatchOwner(ctx, row)
	if ownerRef == "" || !chain.IsValidAddress(ownerRef) {
		return fmt.Errorf("dispatch owner is not an exact chain address")
	}
	if hash := escrowV2ReportTokenHash(cfg); hash != "" && a.db != nil {
		_, _ = a.db.ExecContext(ctx, `UPDATE fuzz_campaigns SET report_token_hash=? WHERE id=? AND COALESCE(report_token_hash,'')=''`, hash, row.CampaignID)
	}
	if err := a.stampEscrowV2CampaignBudget(ctx, row.CampaignID, cfg, escrow); err != nil {
		return err
	}
	if err := a.prepareEscrowV2LocalLaunch(ctx, row.CampaignID, cfg); err != nil {
		return err
	}
	if poolDistributedCampaign(cfg) {
		ensureEscrowV2PoolPackage(cfg, work.CampaignType)
		if err := a.persistEscrowV2PoolPackage(ctx, row.CampaignID, cfg); err != nil {
			return err
		}
		if err := a.syncEscrowV2HuntHarness(ctx, work.CampaignType, cfg); err != nil {
			return err
		}
		regCfg := escrowV2CoordinatorConfig(cfg)
		claim := poolRegisterClaimBudgetHMC(a.escrowV2DispatchCustomerPrice(ctx, row.CampaignID, cfg, escrow), escrow)
		res, err := a.registerPoolCampaignOnCoordinatorStatus(ctx, row.CampaignID, ownerRef, work.CampaignType, "planned", escrow.BudgetRuns, a.escrowV2CampaignBudgetSeconds(ctx, row.CampaignID), claim, regCfg)
		if err != nil {
			return err
		}
		if err := a.ensureEscrowV2OwnerSecret(ctx, row.CampaignID, ownerRef, work.CampaignType, escrow.BudgetRuns, claim, regCfg, res); err != nil {
			return err
		}
	}
	if _, err = a.chain.AckEscrowDispatchV2(ctx, row.OperationID, row.DispatchKey); err != nil {
		return err
	}
	return a.launchOneEscrowV2(ctx, row)
}

func (a *app) launchOneEscrowV2(ctx context.Context, row chain.EscrowDispatchPendingV2) error {
	if a.escrowV2CampaignTerminal(ctx, row.CampaignID) {
		return a.finishTerminalEscrowDispatchV2(ctx, row)
	}
	escrow, work, cfg, err := a.escrowV2DispatchPayload(ctx, row)
	if err != nil {
		return err
	}
	ownerRef := a.escrowV2DispatchOwner(ctx, row)
	if ownerRef == "" || !chain.IsValidAddress(ownerRef) {
		return fmt.Errorf("dispatch owner is not an exact chain address")
	}
	if err := a.stampEscrowV2CampaignBudget(ctx, row.CampaignID, cfg, escrow); err != nil {
		return err
	}
	if poolDistributedCampaign(cfg) {
		ensureEscrowV2PoolPackage(cfg, work.CampaignType)
		if err := a.persistEscrowV2PoolPackage(ctx, row.CampaignID, cfg); err != nil {
			return err
		}
		if err := a.syncEscrowV2HuntHarness(ctx, work.CampaignType, cfg); err != nil {
			return err
		}
		regCfg := escrowV2CoordinatorConfig(cfg)
		claim := poolRegisterClaimBudgetHMC(a.escrowV2DispatchCustomerPrice(ctx, row.CampaignID, cfg, escrow), escrow)
		res, err := a.registerPoolCampaignOnCoordinatorStatus(ctx, row.CampaignID, ownerRef, work.CampaignType, "running", escrow.BudgetRuns, a.escrowV2CampaignBudgetSeconds(ctx, row.CampaignID), claim, regCfg)
		if err != nil {
			return err
		}
		if err := a.ensureEscrowV2OwnerSecret(ctx, row.CampaignID, ownerRef, work.CampaignType, escrow.BudgetRuns, claim, regCfg, res); err != nil {
			return err
		}
	}
	if a.db != nil {
		now := time.Now().Unix()
		if _, err := a.db.ExecContext(ctx, `UPDATE fuzz_campaigns SET status='running', started_at=CASE WHEN started_at=0 THEN ? ELSE started_at END WHERE id=? AND status IN (?, 'awaiting_launch', 'planned')`, now, row.CampaignID, escrowV2CampaignPending); err != nil {
			return err
		}
	}
	return a.chain.MarkEscrowDispatchLaunchedV2(ctx, row.OperationID)
}

func (a *app) ensureEscrowV2OwnerSecret(ctx context.Context, campaignID, ownerRef, ctype string, budgetRuns int, claim float64, cfg map[string]any, res poolsync.RegisterResult) error {
	if sec := strings.TrimSpace(res.OrdersOwnerSecret); sec != "" {
		return a.persistOrdersOwnerSecret(ctx, campaignID, sec)
	}
	if poolsync.LoadOrdersOwnerSecret(campaignID) != "" {
		return nil
	}
	token := poolsync.CoordinatorAdminToken()
	if token == "" {
		return fmt.Errorf("coordinator owner secret missing and admin rotate is unavailable")
	}
	if cfg == nil {
		cfg = map[string]any{}
	}
	cfg["pool_distributed"] = true
	regCfg := cfg
	if poolfuzz.IsHuntCampaign(cfg) || strings.EqualFold(strings.TrimSpace(ctype), "hunt") {
		regCfg = hunt.CloneConfigMap(cfg)
		hunt.StampPrivateRepoBoundary(regCfg)
		hunt.StripCoordinatorRepoPaths(regCfg)
	}
	_, rotated, err := poolsync.RegisterOnce(ctx, poolsync.ResolveCoordinatorURL(), token, poolsync.RegisterRequest{
		ID:                campaignID,
		CampaignType:      ctype,
		Title:             campaignID,
		OwnerRef:          ownerRef,
		Status:            "planned",
		BudgetRuns:        budgetRuns,
		BudgetHMC:         claim,
		Config:            regCfg,
		RotateOwnerSecret: true,
	})
	if err != nil {
		return err
	}
	if sec := strings.TrimSpace(rotated.OrdersOwnerSecret); sec != "" {
		return a.persistOrdersOwnerSecret(ctx, campaignID, sec)
	}
	return fmt.Errorf("coordinator owner secret missing before dispatch ACK")
}

func escrowV2CoordinatorConfig(cfg map[string]any) map[string]any {
	out := make(map[string]any, len(cfg))
	for k, v := range cfg {
		if k == "escrow_v2_report_token_hash" || k == "escrow_v2_poh_manifest" || k == "escrow_v2_sup_burn" {
			continue
		}
		out[k] = v
	}
	return out
}

func escrowV2CustomerPriceHMC(cfg map[string]any) float64 {
	if cfg == nil {
		return 0
	}
	if price := asFloat64(cfg["budget_hmc_price"]); price > 0 {
		return price
	}
	return asFloat64(cfg["budget_hmc"])
}

// escrowV2DispatchCustomerPrice prefers the sealed customer debit. A config
// price that only matches the post-fee escrow row is the rewritten miner budget,
// not the amount the coordinator floor checks.
func (a *app) escrowV2DispatchCustomerPrice(ctx context.Context, campaignID string, cfg map[string]any, escrow *chain.FuzzEscrowRow) float64 {
	price := escrowV2CustomerPriceHMC(cfg)
	if a == nil || a.chain == nil {
		return price
	}
	debit, err := a.chain.EscrowOpenDebitPriceHMC(ctx, campaignID)
	if err != nil || debit <= 0 {
		return price
	}
	if price <= 0 {
		return debit
	}
	if escrow != nil && price+1e-9 < debit && price <= escrow.BudgetHMC+1e-9 {
		return debit
	}
	return price
}

func (a *app) stampEscrowV2CampaignBudget(ctx context.Context, campaignID string, cfg map[string]any, escrow *chain.FuzzEscrowRow) error {
	if cfg == nil {
		return nil
	}
	price := a.escrowV2DispatchCustomerPrice(ctx, campaignID, cfg, escrow)
	stampEscrowBudgetClaim(cfg, price, escrow)
	if a == nil || a.db == nil || strings.TrimSpace(campaignID) == "" {
		return nil
	}
	var raw string
	if err := a.db.QueryRowContext(ctx, `SELECT COALESCE(config_json,'{}') FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&raw); err != nil {
		return err
	}
	stored := parseMapJSON(raw)
	if storedPrice := a.escrowV2DispatchCustomerPrice(ctx, campaignID, stored, escrow); storedPrice > price {
		price = storedPrice
		stampEscrowBudgetClaim(cfg, price, escrow)
	}
	stampEscrowBudgetClaim(stored, price, escrow)
	_, err := a.db.ExecContext(ctx, `UPDATE fuzz_campaigns SET config_json=? WHERE id=?`, marshalMapJSON(stored), campaignID)
	return err
}

func (a *app) prepareEscrowV2LocalLaunch(ctx context.Context, campaignID string, cfg map[string]any) error {
	if a == nil || a.chain == nil || cfg == nil {
		return nil
	}
	if err := a.submitEscrowV2SUPBurn(ctx, campaignID, cfg); err != nil {
		return err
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

func (a *app) submitEscrowV2SUPBurn(ctx context.Context, campaignID string, cfg map[string]any) error {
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
	code, err := a.chain.SubmitServiceBurnV1(ctx, burn)
	if err != nil {
		return err
	}
	if code != "" {
		return fmt.Errorf("sup burn %s", code)
	}
	return a.chain.ReleaseEscrowSUPDiscount(ctx, campaignID)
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

func (a *app) escrowV2DispatchOwner(ctx context.Context, row chain.EscrowDispatchPendingV2) string {
	if a != nil && a.db != nil {
		var owner string
		if err := a.db.QueryRowContext(ctx, `SELECT COALESCE(owner_ref,'') FROM fuzz_campaigns WHERE id=?`, row.CampaignID).Scan(&owner); err == nil {
			owner = strings.TrimSpace(owner)
			if chain.IsValidAddress(owner) {
				return owner
			}
		}
	}
	return strings.TrimSpace(row.OwnerAddress)
}

func (a *app) escrowV2CampaignBudgetSeconds(ctx context.Context, campaignID string) int {
	if a == nil || a.db == nil {
		return 0
	}
	var seconds int
	if err := a.db.QueryRowContext(ctx, `SELECT COALESCE(budget_seconds,0) FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&seconds); err != nil {
		return 0
	}
	return seconds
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
