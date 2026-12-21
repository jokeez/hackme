package chain

// Unregistered reopen kernel. The dispatcher calls it only after
// HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT. It debits the stored debit
// account only. Prepaid is a local projection after the receipt.

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strings"
	"unicode/utf8"

	"hackme/api/escrowreopenv2"
)

func (s *Service) applyFuzzEscrowReopenV2Kernel(ctx context.Context, tx *sql.Tx, height uint64, blockTime int64, body escrowreopenv2.Body) (escrowCloseV2Result, error) {
	var out escrowCloseV2Result
	if height == 0 || height > math.MaxInt64 || blockTime < 0 {
		return out, errors.New("chain: invalid escrow v2 block context")
	}
	if body.OperationID == "" || len(body.OperationID) > 128 || strings.TrimSpace(body.OperationID) != body.OperationID || !utf8.ValidString(body.OperationID) {
		out.Outcome = "malformed_operation_id"
		return out, nil
	}
	raw, err := body.CanonicalJSON()
	if err != nil {
		out.Outcome = "invalid_terms"
		return out, nil
	}
	if err := body.ValidateTerms(); err != nil {
		out.Outcome = "invalid_terms"
		out.BodyHash = (BlockTx{Kind: escrowReopenV2Kind, Body: raw}).HashHex()
		return out, nil
	}
	out.BodyHash = (BlockTx{Kind: escrowReopenV2Kind, Body: raw}).HashHex()
	out.BlockIndex = height
	if _, err = tx.ExecContext(ctx, `SAVEPOINT escrow_reopen_v2`); err != nil {
		return out, err
	}
	released := false
	defer func() {
		if !released {
			cleanupCtx := context.WithoutCancel(ctx)
			_, rbErr := tx.ExecContext(cleanupCtx, `ROLLBACK TO escrow_reopen_v2`)
			_, releaseErr := tx.ExecContext(cleanupCtx, `RELEASE escrow_reopen_v2`)
			err = errors.Join(err, rbErr, releaseErr)
		}
	}()
	var previousHash, previousOutcome string
	var previousHeight uint64
	lookupErr := tx.QueryRowContext(ctx, `SELECT body_hash,outcome,block_index FROM fuzz_escrow_reopen_receipts WHERE operation_id=?`, body.OperationID).Scan(&previousHash, &previousOutcome, &previousHeight)
	switch {
	case lookupErr == nil:
		if previousHash != out.BodyHash {
			out.Outcome = "operation_conflict"
		} else {
			out.Outcome, out.BlockIndex, out.Replay = previousOutcome, previousHeight, true
		}
	case !errors.Is(lookupErr, sql.ErrNoRows):
		return out, lookupErr
	default:
		out.Outcome, err = s.bookFuzzEscrowReopenV2(ctx, tx, body)
		if err != nil {
			return out, err
		}
		if out.Outcome != "accepted" {
			if _, err = tx.ExecContext(ctx, `ROLLBACK TO escrow_reopen_v2`); err != nil {
				return out, err
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO fuzz_escrow_reopen_receipts(operation_id,campaign_id,body_hash,outcome,block_index,block_time,debit_units,payer_address) VALUES(?,?,?,?,?,?,?,?)`,
			body.OperationID, body.CampaignID, out.BodyHash, out.Outcome, height, blockTime, body.DebitUnits, body.PayerAddress)
		if err != nil {
			return out, err
		}
	}
	_, err = tx.ExecContext(ctx, `RELEASE escrow_reopen_v2`)
	if err == nil {
		released = true
	}
	return out, err
}

func (s *Service) bookFuzzEscrowReopenV2(ctx context.Context, tx *sql.Tx, body escrowreopenv2.Body) (string, error) {
	if code, err := s.requireAcceptedEscrowOpenV2(ctx, tx, body.CampaignID); code != "" || err != nil {
		return code, err
	}
	var closes, reopens int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_escrow_close_receipts WHERE campaign_id=? AND outcome='accepted'`, body.CampaignID).Scan(&closes); err != nil {
		return "", err
	}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_escrow_reopen_receipts WHERE campaign_id=? AND outcome='accepted'`, body.CampaignID).Scan(&reopens); err != nil {
		return "", err
	}
	if closes == 0 || closes <= reopens {
		return "not_v2_close", nil
	}
	row, code, err := s.loadEscrowV2Ledger(ctx, tx, body.CampaignID)
	if code != "" || err != nil {
		return code, err
	}
	if row.status != "closed" {
		return "not_closed", nil
	}
	if body.DebitAddress != row.debitAddress || body.PayerAddress != row.payerAddress {
		return "address_mismatch", nil
	}
	need := row.runsLeft()
	if need == 0 {
		return "nothing_to_relock", nil
	}
	if body.DebitUnits != need {
		return "amount_mismatch", nil
	}
	if err := s.debitAccountsOnly(ctx, tx, body.DebitAddress, body.DebitUnits); err != nil {
		if errors.Is(err, ErrFuzzInsufficientBalance) {
			return "insufficient_balance", nil
		}
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE fuzz_campaign_escrow SET status='open' WHERE campaign_id=? AND status='closed'`, body.CampaignID); err != nil {
		return "", err
	}
	return "accepted", nil
}

func (s *Service) applyFuzzEscrowReopenV2Committed(ctx context.Context, tx *sql.Tx, blockIndex uint64, blockTime int64, bt BlockTx) (bool, string, error) {
	body, err := escrowreopenv2.DecodeCanonical(bt.Body)
	if err != nil {
		return false, "malformed_body", nil
	}
	res, err := s.applyFuzzEscrowReopenV2Kernel(ctx, tx, blockIndex, blockTime, body)
	if err != nil {
		return false, "", err
	}
	if res.Outcome == "accepted" {
		return true, "", nil
	}
	if res.Outcome == "" {
		return false, "", errors.New("chain: escrow reopen v2 kernel returned empty outcome")
	}
	return false, res.Outcome, nil
}
