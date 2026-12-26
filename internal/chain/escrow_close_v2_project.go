package chain

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// projectEscrowCloseAcceptedV2 restores a tenant prepaid claim after an
// accepted close-v2 receipt. The close kernel credits only the stored debit
// account and does not write orders_prepaid. This projection runs locally,
// after the receipt, and credits the prepaid key only when this node already
// recorded that claim as debited on the matching open. It does not merge a
// long on-chain account into a short account, and it does not invent a
// prepaid balance on a node that never held the claim.
func (s *Service) projectEscrowCloseAcceptedV2(ctx context.Context) error {
	if s == nil || s.db == nil {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT r.operation_id, r.campaign_id, r.refund_units, r.payer_address, r.block_index
 FROM fuzz_escrow_close_receipts r
 WHERE r.outcome='accepted'
 AND NOT EXISTS (SELECT 1 FROM local_fuzz_escrow_close_projections p WHERE p.operation_id=r.operation_id)
 ORDER BY r.block_index, r.operation_id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type pending struct {
		operation, campaign, payer string
		refund                     uint64
		height                     int64
	}
	var todo []pending
	for rows.Next() {
		var item pending
		if err := rows.Scan(&item.operation, &item.campaign, &item.refund, &item.payer, &item.height); err != nil {
			return err
		}
		todo = append(todo, item)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, item := range todo {
		if err := s.projectOneEscrowCloseV2(ctx, item.operation, item.campaign, item.payer, item.refund, item.height); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) projectOneEscrowCloseV2(ctx context.Context, operationID, campaignID, payer string, refund uint64, height int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var existing int
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM local_fuzz_escrow_close_projections WHERE operation_id=?`, operationID).Scan(&existing)
	if err != nil {
		return err
	}
	if existing > 0 {
		return tx.Commit()
	}
	var prepaidDebited int
	err = tx.QueryRowContext(ctx, `SELECT prepaid_debited FROM local_fuzz_escrow_projections WHERE campaign_id=?`, campaignID).Scan(&prepaidDebited)
	if errors.Is(err, sql.ErrNoRows) {
		// The open claim is not on this node yet, or this node never held it.
		// Leave the receipt unprojected so a later open projection can restore.
		return nil
	}
	if err != nil {
		return err
	}
	credited := 0
	payer = strings.TrimSpace(payer)
	if prepaidDebited == 1 && refund > 0 && payer != "" {
		// Credit the prepaid key stored on the open. The on-chain debit account
		// stays whatever the close kernel already credited. The refund stays
		// spendable; a later reopen reserves the runs amount only while queued.
		if err := s.creditOrdersPrepaidTx(ctx, tx, payer, refund); err != nil {
			return err
		}
		credited = 1
	}
	pending, pendingErr := pendingEscrowReopenCampaignsTx(ctx, tx)
	// A malformed pending reopen must not block the prepaid refund. Keep the
	// hold until recovery can prove that no reopen is queued.
	if pendingErr == nil {
		if _, queued := pending[campaignID]; !queued {
			if err := s.deleteCampaignPrepaidReservationTx(ctx, tx, campaignID); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO local_fuzz_escrow_close_projections(operation_id,campaign_id,payer_address,refund_units,prepaid_credited,block_index) VALUES(?,?,?,?,?,?)`,
		operationID, campaignID, payer, refund, credited, height); err != nil {
		return err
	}
	return tx.Commit()
}
