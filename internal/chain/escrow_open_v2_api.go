package chain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"hackme/api/escrowv2"
)

// Exported pending errors for HTTP mapping. Values match the private sentinels.
var (
	ErrEscrowPendingOwner    = errEscrowPendingOwner
	ErrEscrowPendingSelected = errEscrowPendingSelected
	ErrEscrowIntentConflict  = errEscrowIntentConflict
	ErrEscrowIntentTerminal  = errEscrowIntentTerminal
)

// EscrowPendingWorkV2 is the sealed local work payload required at admission.
type EscrowPendingWorkV2 struct {
	CampaignType string
	Title        string
	TargetRef    string
	TaskID       string
	Config       []byte
}

// EscrowPendingStatusV2 is local pending identity. It is never a spendable escrow.
type EscrowPendingStatusV2 struct {
	OperationID string
	CampaignID  string
	BodyHash    string
	State       string
}

func (w EscrowPendingWorkV2) toInternal() escrowPendingWorkV2 {
	return escrowPendingWorkV2{
		CampaignType: w.CampaignType,
		Title:        w.Title,
		TargetRef:    w.TargetRef,
		TaskID:       w.TaskID,
		Config:       w.Config,
	}
}

func escrowPendingStatusExport(st escrowPendingStatus) EscrowPendingStatusV2 {
	return EscrowPendingStatusV2{
		OperationID: st.OperationID,
		CampaignID:  st.CampaignID,
		BodyHash:    st.BodyHash,
		State:       st.State,
	}
}

// AdmitEscrowPendingV2 reserves local availability for an authenticated owner.
func (s *Service) AdmitEscrowPendingV2(ctx context.Context, authenticatedOwner string, b escrowv2.Body, work EscrowPendingWorkV2) (EscrowPendingStatusV2, error) {
	if err := s.CheckEscrowOpenV2FeePolicy(ctx, b); err != nil {
		return EscrowPendingStatusV2{}, err
	}
	st, err := s.admitEscrowPendingV2(ctx, authenticatedOwner, b, work.toInternal())
	return escrowPendingStatusExport(st), err
}

// QueueEscrowPendingV2 queues an already admitted operation for producer selection.
func (s *Service) QueueEscrowPendingV2(ctx context.Context, owner, operationID string) (EscrowPendingStatusV2, error) {
	st, err := s.queueEscrowPendingV2(ctx, owner, operationID)
	return escrowPendingStatusExport(st), err
}

// CancelEscrowPendingV2 cancels unqueued or queued operations. Selected bodies stay locked.
func (s *Service) CancelEscrowPendingV2(ctx context.Context, owner, operationID string) error {
	st, err := s.EscrowPendingStatusV2(ctx, owner, operationID)
	if err != nil {
		return err
	}
	if st.State == "queued" {
		return s.cancelQueuedEscrowPendingV2(ctx, owner, operationID)
	}
	return s.cancelUnqueuedEscrowPendingV2(ctx, owner, operationID)
}

// EscrowPendingStatusV2 returns the local delivery cursor for the stored owner.
func (s *Service) EscrowPendingStatusV2(ctx context.Context, owner, operationID string) (EscrowPendingStatusV2, error) {
	var out EscrowPendingStatusV2
	out.OperationID = operationID
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	if err := lockEscrowIntentStore(ctx, tx); err != nil {
		return out, err
	}
	var storedOwner, admission string
	if err := tx.QueryRowContext(ctx, `SELECT owner_address,campaign_id,body_hash,state FROM local_fuzz_escrow_pending_owners WHERE operation_id=?`, operationID).Scan(&storedOwner, &out.CampaignID, &out.BodyHash, &admission); err != nil {
		return out, err
	}
	if owner == "" || owner != storedOwner {
		return out, errEscrowPendingOwner
	}
	out.State, err = escrowPendingDeliveryState(ctx, tx, operationID, admission)
	if err != nil {
		return out, err
	}
	return out, tx.Commit()
}

// AckEscrowDispatchV2 records a durable coordinator acknowledgement.
func (s *Service) AckEscrowDispatchV2(ctx context.Context, operationID, ackToken string) (string, error) {
	return s.ackEscrowDispatchV2(ctx, operationID, ackToken)
}

// EscrowOpenDebitPriceHMC returns the customer debit recorded in the v2 open body.
// The canonical escrow row stores the post-fee miner budget, which is not the
// pool claim. Missing rows return 0.
func (s *Service) EscrowOpenDebitPriceHMC(ctx context.Context, campaignID string) (float64, error) {
	campaignID = strings.TrimSpace(campaignID)
	if s == nil || s.db == nil || campaignID == "" {
		return 0, nil
	}
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT body_json FROM local_fuzz_escrow_pending_owners WHERE campaign_id=?`, campaignID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	body, err := escrowv2.DecodeCanonical([]byte(raw))
	if err != nil {
		return 0, err
	}
	if body.Open.DebitUnits == 0 {
		return 0, nil
	}
	return float64(body.Open.DebitUnits) / float64(UnitsPerHMC), nil
}

// ListEscrowDispatchPendingV2 returns operations waiting for coordinator send.
func (s *Service) ListEscrowDispatchPendingV2(ctx context.Context) ([]EscrowDispatchPendingV2, error) {
	ready, err := s.escrowLocalTablesReady(ctx)
	if err != nil {
		return nil, err
	}
	if !ready {
		return nil, nil
	}
	return s.listEscrowDispatchOutboxV2(ctx, `d.status='pending'`)
}

// ListEscrowDispatchLaunchV2 returns acknowledged operations whose coordinator
// campaign has not yet been marked started.
func (s *Service) ListEscrowDispatchLaunchV2(ctx context.Context) ([]EscrowDispatchPendingV2, error) {
	return s.listEscrowDispatchOutboxV2(ctx, `d.status='acked' AND d.launched_at=0`)
}

// EscrowDispatchLaunchedV2 reports whether an acknowledged dispatch has been
// marked started. Missing rows are not launched.
func (s *Service) EscrowDispatchLaunchedV2(ctx context.Context, operationID string) (bool, error) {
	ready, err := s.escrowLocalTablesReady(ctx)
	if err != nil {
		return false, err
	}
	if !ready {
		return false, nil
	}
	var launched int64
	var status string
	err = s.db.QueryRowContext(ctx, `SELECT status, launched_at FROM local_fuzz_escrow_dispatch_outbox WHERE operation_id=?`, strings.TrimSpace(operationID)).Scan(&status, &launched)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return status == "acked" && launched > 0, nil
}

// MarkEscrowDispatchLaunchedV2 records that the coordinator campaign is running.
func (s *Service) MarkEscrowDispatchLaunchedV2(ctx context.Context, operationID string) error {
	ready, err := s.escrowLocalTablesReady(ctx)
	if err != nil {
		return err
	}
	if !ready {
		return errEscrowIntentConflict
	}
	res, err := s.db.ExecContext(ctx, `UPDATE local_fuzz_escrow_dispatch_outbox SET launched_at=? WHERE operation_id=? AND status='acked' AND launched_at=0`, timeNowUnix(), operationID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 1 {
		return nil
	}
	var launched int64
	var status string
	if err := s.db.QueryRowContext(ctx, `SELECT status, launched_at FROM local_fuzz_escrow_dispatch_outbox WHERE operation_id=?`, operationID).Scan(&status, &launched); err != nil {
		return err
	}
	if status == "acked" && launched > 0 {
		return nil
	}
	return errEscrowIntentConflict
}

func timeNowUnix() int64 {
	now := time.Now().Unix()
	if now <= 0 {
		return 1
	}
	return now
}

func (s *Service) listEscrowDispatchOutboxV2(ctx context.Context, where string) ([]EscrowDispatchPendingV2, error) {
	ready, err := s.escrowLocalTablesReady(ctx)
	if err != nil {
		return nil, err
	}
	if !ready {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT d.operation_id, d.campaign_id, d.dispatch_key, d.body_hash, d.config_hash, c.config_json, o.owner_address
FROM local_fuzz_escrow_dispatch_outbox d
JOIN local_fuzz_escrow_pending_configs c ON c.operation_id=d.operation_id AND c.config_hash=d.config_hash
JOIN local_fuzz_escrow_pending_owners o ON o.operation_id=d.operation_id
WHERE `+where+`
ORDER BY d.operation_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EscrowDispatchPendingV2
	for rows.Next() {
		var row EscrowDispatchPendingV2
		if err := rows.Scan(&row.OperationID, &row.CampaignID, &row.DispatchKey, &row.BodyHash, &row.ConfigHash, &row.ConfigJSON, &row.OwnerAddress); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// EscrowDispatchPendingV2 is one durable outbox row awaiting coordinator ACK.
type EscrowDispatchPendingV2 struct {
	OperationID  string
	CampaignID   string
	DispatchKey  string
	BodyHash     string
	ConfigHash   string
	ConfigJSON   string
	OwnerAddress string
}

// LegacyFuzzEscrowInventoryRow is one still-open historical escrow booking.
type LegacyFuzzEscrowInventoryRow struct {
	CampaignID        string `json:"campaign_id"`
	Status            string `json:"status"`
	CampaignStatus    string `json:"campaign_status"`
	DebitAddress      string `json:"debit_address"`
	PayerAddress      string `json:"payer_address"`
	BudgetUnits       uint64 `json:"budget_units"`
	UnpaidRunsUnits   uint64 `json:"unpaid_runs_units"`
	UnpaidBountyUnits uint64 `json:"unpaid_bounty_units"`
	FeeAsset          string `json:"fee_asset"`
}

// LegacyFuzzEscrowDrainPlanRow is a read-only close plan for one historical
// open escrow. Close is the existing unpaid-remainder path, never a blanket
// refund of amounts already paid to miners. Active campaigns stay held.
type LegacyFuzzEscrowDrainPlanRow struct {
	LegacyFuzzEscrowInventoryRow
	Action       string `json:"action"`
	RefundPolicy string `json:"refund_policy"`
	HoldReason   string `json:"hold_reason,omitempty"`
}

// PlanLegacyFuzzEscrowDrain lists still-open legacy rows and the close each
// one still needs. It does not close, refund, reverse, or rewrite any row.
// Running work stays hold_until_idle so a drain rehearsal cannot interrupt
// paid campaigns. Only a completed or cancelled campaign is close-ready.
func (s *Service) PlanLegacyFuzzEscrowDrain(ctx context.Context) ([]LegacyFuzzEscrowDrainPlanRow, error) {
	rows, err := s.InventoryLegacyFuzzEscrow(ctx)
	if err != nil {
		return nil, err
	}
	return drainPlanFromInventory(rows), nil
}

// PlanOpenFuzzEscrowV2Drain lists still-locked v2 rows and the close each one
// still needs. It does not close, refund, reverse, or rewrite any row.
// Running work stays hold_until_idle. Only a completed or cancelled campaign
// is close-ready. This is not a claim that escrow v2 is complete.
func (s *Service) PlanOpenFuzzEscrowV2Drain(ctx context.Context) ([]LegacyFuzzEscrowDrainPlanRow, error) {
	rows, err := s.InventoryOpenFuzzEscrowV2(ctx)
	if err != nil {
		return nil, err
	}
	return drainPlanFromInventory(rows), nil
}

func drainPlanFromInventory(rows []LegacyFuzzEscrowInventoryRow) []LegacyFuzzEscrowDrainPlanRow {
	out := make([]LegacyFuzzEscrowDrainPlanRow, 0, len(rows))
	for _, row := range rows {
		action, hold := legacyFuzzEscrowDrainAction(row.CampaignStatus)
		out = append(out, LegacyFuzzEscrowDrainPlanRow{
			LegacyFuzzEscrowInventoryRow: row,
			Action:                       action,
			RefundPolicy:                 "unpaid_only",
			HoldReason:                   hold,
		})
	}
	return out
}

func legacyFuzzEscrowDrainAction(campaignStatus string) (action, hold string) {
	switch strings.ToLower(strings.TrimSpace(campaignStatus)) {
	case "completed", "cancelled":
		return "close_unpaid_remainder", ""
	case "running", "planned", "paused", "pending_escrow", "awaiting_launch":
		return "hold_until_idle", "campaign still active"
	case "":
		return "hold_for_review", "campaign row missing"
	default:
		return "hold_for_review", "campaign status " + strings.TrimSpace(campaignStatus)
	}
}

// InventoryLegacyFuzzEscrow lists canonical escrow rows that have no accepted
// v2 receipt and are still locked (`open` or `bounty_paid`). This is read-only:
// it never refunds, reverses, or rewrites rows.
func (s *Service) InventoryLegacyFuzzEscrow(ctx context.Context) ([]LegacyFuzzEscrowInventoryRow, error) {
	return s.inventoryOpenFuzzEscrow(ctx, false)
}

// InventoryOpenFuzzEscrowV2 lists still-locked rows that already have an accepted
// fuzz_escrow_open_v2 receipt. Hunt leftover after a finding sits in `bounty_paid`
// until close; that remainder is still locked. Read-only: it never closes,
// refunds, or mixes long and short accounts. This is not a claim that escrow v2
// is complete.
func (s *Service) InventoryOpenFuzzEscrowV2(ctx context.Context) ([]LegacyFuzzEscrowInventoryRow, error) {
	return s.inventoryOpenFuzzEscrow(ctx, true)
}

func (s *Service) inventoryOpenFuzzEscrow(ctx context.Context, v2 bool) ([]LegacyFuzzEscrowInventoryRow, error) {
	receiptPred := `NOT EXISTS (
  SELECT 1 FROM fuzz_escrow_open_receipts r
  WHERE r.campaign_id=e.campaign_id AND r.outcome='accepted'
)`
	if v2 {
		receiptPred = `EXISTS (
  SELECT 1 FROM fuzz_escrow_open_receipts r
  WHERE r.campaign_id=e.campaign_id AND r.outcome='accepted'
)`
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT e.campaign_id, e.status, COALESCE(c.status,''), COALESCE(e.debit_address,''), COALESCE(e.payer_address,''),
       e.budget_units, e.runs_pool_units, e.runs_paid_units, e.bounty_pool_units, e.bounty_paid_units,
       COALESCE(e.crash_bonus_paid_units,0), COALESCE(e.refunded_bounty_units,0), COALESCE(e.fee_asset,'')
FROM fuzz_campaign_escrow e
LEFT JOIN fuzz_campaigns c ON c.id=e.campaign_id
WHERE e.status IN ('open','bounty_paid') AND `+receiptPred+`
ORDER BY e.campaign_id`)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	defer rows.Close()
	var out []LegacyFuzzEscrowInventoryRow
	for rows.Next() {
		var row LegacyFuzzEscrowInventoryRow
		var runsPool, runsPaid, bountyPool, bountyPaid, crashPaid, refundedBounty uint64
		if err := rows.Scan(&row.CampaignID, &row.Status, &row.CampaignStatus, &row.DebitAddress, &row.PayerAddress,
			&row.BudgetUnits, &runsPool, &runsPaid, &bountyPool, &bountyPaid, &crashPaid, &refundedBounty, &row.FeeAsset); err != nil {
			return nil, err
		}
		if runsPool > runsPaid {
			row.UnpaidRunsUnits = runsPool - runsPaid
		}
		usedBounty := bountyPaid + crashPaid + refundedBounty
		if bountyPool > usedBounty {
			row.UnpaidBountyUnits = bountyPool - usedBounty
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// FuzzEscrowCloseQueued reports a pending unpaid-remainder close that has not
// yet been included. Above the economy height the canonical row stays open
// until that block applies, so drain callers must not treat the still-open
// row as a failed close.
func (s *Service) FuzzEscrowCloseQueued(ctx context.Context, campaignID string) (bool, error) {
	campaignID = strings.TrimSpace(campaignID)
	if campaignID == "" {
		return false, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT kind, body_json FROM economy_pool WHERE kind IN (?, ?) AND status='pending'`, BlockTxFuzzEscrowClose, escrowCloseV2Kind)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, raw string
		if err := rows.Scan(&kind, &raw); err != nil {
			return false, err
		}
		var body struct {
			CampaignID string `json:"campaign_id"`
		}
		if json.Unmarshal([]byte(raw), &body) != nil {
			continue
		}
		if strings.TrimSpace(body.CampaignID) == campaignID {
			return true, nil
		}
	}
	return false, rows.Err()
}
