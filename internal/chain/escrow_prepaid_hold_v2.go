package chain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// A close-v2 refund is spendable. The runs amount stays reserved only while a
// reopen is queued, so a customer cannot spend the relock and the reopen
// cannot take prepaid that another campaign already holds.
func (s *Service) escrowReservationTableTx(ctx context.Context, tx *sql.Tx) (bool, error) {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='local_fuzz_escrow_reservations'`).Scan(&n); err != nil {
		return false, err
	}
	return n == 1, nil
}

func (s *Service) deleteCampaignPrepaidReservationTx(ctx context.Context, tx *sql.Tx, campaignID string) error {
	ready, err := s.escrowReservationTableTx(ctx, tx)
	if err != nil || !ready {
		return err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM local_fuzz_escrow_reservations WHERE campaign_id=? AND resource_kind='prepaid'`, campaignID)
	return err
}

func (s *Service) campaignPrepaidReservationTx(ctx context.Context, tx *sql.Tx, campaignID string) (uint64, error) {
	ready, err := s.escrowReservationTableTx(ctx, tx)
	if err != nil || !ready {
		return 0, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT units FROM local_fuzz_escrow_reservations WHERE campaign_id=? AND resource_kind='prepaid'`, campaignID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var total uint64
	for rows.Next() {
		var units uint64
		if err := rows.Scan(&units); err != nil {
			return 0, err
		}
		if total > ^uint64(0)-units {
			return 0, ErrFuzzInsufficientBalance
		}
		total += units
	}
	return total, rows.Err()
}

// prepaidAvailableForCampaignTx is spendable prepaid after other campaigns'
// holds. This campaign's own reopen hold is excluded so it is not counted twice.
func (s *Service) prepaidAvailableForCampaignTx(ctx context.Context, tx *sql.Tx, ownerAddr, campaignID string) (uint64, error) {
	ownerAddr = OrdersPrepaidNormalizeAddr(ownerAddr)
	if ownerAddr == "" {
		return 0, nil
	}
	var balance uint64
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(balance_units,0) FROM orders_prepaid WHERE address=?`, ownerAddr).Scan(&balance)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	ready, err := s.escrowReservationTableTx(ctx, tx)
	if err != nil || !ready {
		return balance, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT campaign_id, units FROM local_fuzz_escrow_reservations WHERE resource_kind='prepaid' AND address=?`, ownerAddr)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var heldCampaign string
		var units uint64
		if err := rows.Scan(&heldCampaign, &units); err != nil {
			return 0, err
		}
		if heldCampaign == campaignID {
			continue
		}
		if units > balance {
			return 0, ErrFuzzInsufficientBalance
		}
		balance -= units
	}
	return balance, rows.Err()
}

func (s *Service) holdReopenPrepaidTx(ctx context.Context, tx *sql.Tx, campaignID, payer string, need uint64) error {
	if need == 0 {
		return nil
	}
	if !FitsSQLiteBindUint64(need) {
		return fmt.Errorf("escrow reopen v2: hold units out of range (%d)", need)
	}
	key := OrdersPrepaidNormalizeAddr(payer)
	if key == "" {
		return errors.New("escrow reopen v2: prepaid payer required")
	}
	ready, err := s.escrowReservationTableTx(ctx, tx)
	if err != nil {
		return err
	}
	if !ready {
		return errors.New("escrow reopen v2: reservation table missing")
	}
	available, err := s.prepaidAvailableForCampaignTx(ctx, tx, key, campaignID)
	if err != nil {
		return err
	}
	if available < need {
		return ErrFuzzInsufficientBalance
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO local_fuzz_escrow_reservations(campaign_id,resource_kind,address,units) VALUES(?,?,?,?)
 ON CONFLICT(campaign_id,resource_kind,address) DO UPDATE SET units=excluded.units`,
		campaignID, "prepaid", key, need)
	return err
}

func (s *Service) debitReopenPrepaidTx(ctx context.Context, tx *sql.Tx, campaignID, payer string, debit uint64) error {
	key := OrdersPrepaidNormalizeAddr(payer)
	if key == "" || debit == 0 {
		return nil
	}
	available, err := s.prepaidAvailableForCampaignTx(ctx, tx, key, campaignID)
	if err != nil {
		return err
	}
	if available < debit {
		return ErrFuzzInsufficientBalance
	}
	if err := s.debitOrdersPrepaidTx(ctx, tx, key, debit); err != nil {
		return err
	}
	return s.deleteCampaignPrepaidReservationTx(ctx, tx, campaignID)
}

func (s *Service) localPrepaidClaimTx(ctx context.Context, tx *sql.Tx, campaignID string) (debited bool, found bool, err error) {
	var prepaidDebited int
	err = tx.QueryRowContext(ctx, `SELECT prepaid_debited FROM local_fuzz_escrow_projections WHERE campaign_id=?`, campaignID).Scan(&prepaidDebited)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	return prepaidDebited == 1, true, nil
}

// releaseClosedPrepaidHolds drops a leftover close-time prepaid hold once the
// campaign is closed and no reopen is waiting. A queued reopen keeps its hold.
func (s *Service) releaseClosedPrepaidHolds(ctx context.Context) error {
	if s == nil || s.db == nil {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ready, err := s.escrowReservationTableTx(ctx, tx)
	if err != nil || !ready {
		return err
	}
	pending, err := pendingEscrowReopenCampaignsTx(ctx, tx)
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT r.campaign_id
 FROM local_fuzz_escrow_reservations r
 JOIN fuzz_campaign_escrow e ON e.campaign_id=r.campaign_id
 WHERE r.resource_kind='prepaid' AND e.status='closed'`)
	if err != nil {
		return err
	}
	var closed []string
	for rows.Next() {
		var campaign string
		if err := rows.Scan(&campaign); err != nil {
			rows.Close()
			return err
		}
		closed = append(closed, campaign)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, campaign := range closed {
		if _, keep := pending[campaign]; keep {
			continue
		}
		if err := s.deleteCampaignPrepaidReservationTx(ctx, tx, campaign); err != nil {
			return err
		}
	}
	for campaign := range pending {
		if err := s.ensurePendingReopenHoldTx(ctx, tx, campaign); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func pendingEscrowReopenCampaignsTx(ctx context.Context, tx *sql.Tx) (map[string]struct{}, error) {
	out := make(map[string]struct{})
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='economy_pool'`).Scan(&n); err != nil {
		return nil, err
	}
	if n == 0 {
		return out, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT body_json FROM economy_pool WHERE status='pending' AND kind IN (?,?)`, BlockTxFuzzEscrowReopen, escrowReopenV2Kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var body struct {
			CampaignID string `json:"campaign_id"`
		}
		if err := json.Unmarshal([]byte(raw), &body); err != nil {
			return nil, err
		}
		campaign := strings.TrimSpace(body.CampaignID)
		if campaign == "" {
			return nil, errors.New("escrow reopen: pending body missing campaign_id")
		}
		out[campaign] = struct{}{}
	}
	return out, rows.Err()
}

func (s *Service) ensurePendingReopenHoldTx(ctx context.Context, tx *sql.Tx, campaignID string) error {
	held, err := s.campaignPrepaidReservationTx(ctx, tx, campaignID)
	if err != nil || held > 0 {
		return err
	}
	row, code, err := s.loadEscrowV2Ledger(ctx, tx, campaignID)
	if err != nil || code != "" || row.status != "closed" {
		return err
	}
	need := row.runsLeft()
	if need == 0 || strings.TrimSpace(row.payerAddress) == "" {
		return nil
	}
	claimed, found, err := s.localPrepaidClaimTx(ctx, tx, campaignID)
	if err != nil || !found || !claimed {
		return err
	}
	available, err := s.prepaidAvailableForCampaignTx(ctx, tx, row.payerAddress, campaignID)
	if err != nil {
		return err
	}
	if available < need {
		return nil
	}
	return s.holdReopenPrepaidTx(ctx, tx, campaignID, row.payerAddress, need)
}
