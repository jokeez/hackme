package chain

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// projectEscrowReopenAcceptedV2 debits the tenant prepaid claim after an
// accepted reopen-v2 receipt. The kernel debits only the stored debit
// account. This projection runs only when the matching close projection
// already credited that claim on this node.
func (s *Service) projectEscrowReopenAcceptedV2(ctx context.Context) error {
	if s == nil || s.db == nil {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT r.operation_id, r.campaign_id, r.debit_units, r.payer_address, r.block_index
 FROM fuzz_escrow_reopen_receipts r
 WHERE r.outcome='accepted'
 AND NOT EXISTS (SELECT 1 FROM local_fuzz_escrow_reopen_projections p WHERE p.operation_id=r.operation_id)
 ORDER BY r.block_index, r.operation_id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type pending struct {
		operation, campaign, payer string
		debit                      uint64
		height                     int64
	}
	var todo []pending
	for rows.Next() {
		var item pending
		if err := rows.Scan(&item.operation, &item.campaign, &item.debit, &item.payer, &item.height); err != nil {
			return err
		}
		todo = append(todo, item)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, item := range todo {
		if err := s.projectOneEscrowReopenV2(ctx, item.operation, item.campaign, item.payer, item.debit, item.height); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) projectOneEscrowReopenV2(ctx context.Context, operationID, campaignID, payer string, debit uint64, height int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var existing int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM local_fuzz_escrow_reopen_projections WHERE operation_id=?`, operationID).Scan(&existing); err != nil {
		return err
	}
	if existing > 0 {
		return tx.Commit()
	}
	var credited int
	err = tx.QueryRowContext(ctx, `SELECT prepaid_credited FROM local_fuzz_escrow_close_projections WHERE campaign_id=? ORDER BY block_index DESC LIMIT 1`, campaignID).Scan(&credited)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	debited := 0
	payer = strings.TrimSpace(payer)
	if credited == 1 && debit > 0 && payer != "" {
		// Spend only prepaid that other campaigns are not holding. This
		// campaign's queued reopen hold is excluded and released after the debit.
		if err := s.debitReopenPrepaidTx(ctx, tx, campaignID, payer, debit); err != nil {
			return err
		}
		debited = 1
	} else if err := s.deleteCampaignPrepaidReservationTx(ctx, tx, campaignID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO local_fuzz_escrow_reopen_projections(operation_id,campaign_id,payer_address,debit_units,prepaid_debited,block_index) VALUES(?,?,?,?,?,?)`,
		operationID, campaignID, payer, debit, debited, height); err != nil {
		return err
	}
	return tx.Commit()
}
