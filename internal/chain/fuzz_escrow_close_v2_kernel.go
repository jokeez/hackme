package chain

// Unregistered close/settle kernels. The live dispatcher calls them only after
// HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT. They do not call applyFuzzEscrowCloseV1
// or applyFuzzSettleV1, and they do not rewrite historical replay.

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strings"
	"unicode/utf8"

	"hackme/api/escrowclosev2"
	"hackme/api/escrowsettlev2"
	"hackme/internal/fuzzescrow"
)

type escrowCloseV2Result struct {
	Outcome    string
	BodyHash   string
	BlockIndex uint64
	Replay     bool
}

type escrowV2LedgerRow struct {
	status              string
	runsPoolUnits       uint64
	bountyPoolUnits     uint64
	runsPaidUnits       uint64
	bountyPaidUnits     uint64
	crashBonusPaidUnits uint64
	perRunUnits         uint64
	findingWinner       string
	refundedBountyUnits uint64
	escrowSplit         string
	feeAsset            string
	payerAddress        string
	debitAddress        string
}

func (r escrowV2LedgerRow) bountyLeft() uint64 {
	used := r.bountyPaidUnits + r.crashBonusPaidUnits + r.refundedBountyUnits
	if r.bountyPoolUnits <= used {
		return 0
	}
	return r.bountyPoolUnits - used
}

func (r escrowV2LedgerRow) runsLeft() uint64 {
	if r.runsPoolUnits <= r.runsPaidUnits {
		return 0
	}
	return r.runsPoolUnits - r.runsPaidUnits
}

func (s *Service) applyFuzzEscrowCloseV2Kernel(ctx context.Context, tx *sql.Tx, height uint64, blockTime int64, body escrowclosev2.Body) (escrowCloseV2Result, error) {
	return s.applyEscrowTerminalV2(ctx, tx, height, blockTime, body.OperationID, body.CampaignID, "escrow_close_v2", func() (string, []byte, error) {
		if err := body.ValidateTerms(); err != nil {
			raw, encErr := body.CanonicalJSON()
			return "invalid_terms", raw, encErr
		}
		raw, err := body.CanonicalJSON()
		return "", raw, err
	}, func(raw []byte) (string, error) {
		return s.bookFuzzEscrowCloseV2(ctx, tx, blockTime, body)
	}, escrowCloseV2Kind)
}

func (s *Service) applyFuzzEscrowSettleV2Kernel(ctx context.Context, tx *sql.Tx, height uint64, blockTime int64, body escrowsettlev2.Body) (escrowCloseV2Result, error) {
	return s.applyEscrowTerminalV2(ctx, tx, height, blockTime, body.OperationID, body.CampaignID, "escrow_settle_v2", func() (string, []byte, error) {
		if err := body.ValidateTerms(); err != nil {
			raw, encErr := body.CanonicalJSON()
			return "invalid_terms", raw, encErr
		}
		raw, err := body.CanonicalJSON()
		return "", raw, err
	}, func(raw []byte) (string, error) {
		return s.bookFuzzEscrowSettleV2(ctx, tx, blockTime, body)
	}, escrowSettleV2Kind)
}

func (s *Service) applyEscrowTerminalV2(
	ctx context.Context,
	tx *sql.Tx,
	height uint64,
	blockTime int64,
	operationID, campaignID, savepoint string,
	prepare func() (string, []byte, error),
	book func([]byte) (string, error),
	kind string,
) (out escrowCloseV2Result, err error) {
	if height == 0 || height > math.MaxInt64 || blockTime < 0 {
		return out, errors.New("chain: invalid escrow v2 block context")
	}
	if operationID == "" || len(operationID) > 128 || strings.TrimSpace(operationID) != operationID || !utf8.ValidString(operationID) {
		out.Outcome = "malformed_operation_id"
		return out, nil
	}
	early, raw, err := prepare()
	if err != nil {
		return out, err
	}
	out.BodyHash = (BlockTx{Kind: kind, Body: raw}).HashHex()
	out.BlockIndex = height
	if _, err = tx.ExecContext(ctx, `SAVEPOINT `+savepoint); err != nil {
		return out, err
	}
	released := false
	defer func() {
		if !released {
			cleanupCtx := context.WithoutCancel(ctx)
			_, rbErr := tx.ExecContext(cleanupCtx, `ROLLBACK TO `+savepoint)
			_, releaseErr := tx.ExecContext(cleanupCtx, `RELEASE `+savepoint)
			err = errors.Join(err, rbErr, releaseErr)
		}
	}()
	table := "fuzz_escrow_close_receipts"
	if kind == escrowSettleV2Kind {
		table = "fuzz_escrow_settle_receipts"
	}
	var previousHash, previousOutcome string
	var previousHeight uint64
	lookupErr := tx.QueryRowContext(ctx, `SELECT body_hash,outcome,block_index FROM `+table+` WHERE operation_id=?`, operationID).Scan(&previousHash, &previousOutcome, &previousHeight)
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
		if early != "" {
			out.Outcome = early
		} else {
			out.Outcome, err = book(raw)
			if err != nil {
				return out, err
			}
		}
		if out.Outcome != "accepted" {
			if _, err = tx.ExecContext(ctx, `ROLLBACK TO `+savepoint); err != nil {
				return out, err
			}
		}
		if kind == escrowSettleV2Kind {
			eventID := ""
			if body, decErr := escrowsettlev2.DecodeCanonical(raw); decErr == nil {
				eventID = body.EventID
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO fuzz_escrow_settle_receipts(operation_id,event_id,campaign_id,body_hash,outcome,block_index,block_time) VALUES(?,?,?,?,?,?,?)`, operationID, eventID, campaignID, out.BodyHash, out.Outcome, height, blockTime)
		} else {
			refundUnits := uint64(0)
			payer := ""
			if body, decErr := escrowclosev2.DecodeCanonical(raw); decErr == nil {
				refundUnits = body.RefundUnits
				payer = body.PayerAddress
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO fuzz_escrow_close_receipts(operation_id,campaign_id,body_hash,outcome,block_index,block_time,refund_units,payer_address) VALUES(?,?,?,?,?,?,?,?)`, operationID, campaignID, out.BodyHash, out.Outcome, height, blockTime, refundUnits, payer)
		}
		if err != nil {
			return out, err
		}
	}
	_, err = tx.ExecContext(ctx, `RELEASE `+savepoint)
	if err == nil {
		released = true
	}
	return out, err
}

func (s *Service) bookFuzzEscrowCloseV2(ctx context.Context, tx *sql.Tx, blockTime int64, body escrowclosev2.Body) (string, error) {
	if code, err := s.requireAcceptedEscrowOpenV2(ctx, tx, body.CampaignID); code != "" || err != nil {
		return code, err
	}
	row, code, err := s.loadEscrowV2Ledger(ctx, tx, body.CampaignID)
	if code != "" || err != nil {
		return code, err
	}
	if row.status == "closed" {
		return "escrow_closed", nil
	}
	if row.status != "open" && row.status != "bounty_paid" {
		return "escrow_closed", nil
	}
	// Exact account match. A long address is not the legacy 16-hex account.
	if body.DebitAddress != row.debitAddress || body.PayerAddress != row.payerAddress {
		return "address_mismatch", nil
	}
	if body.RunsRefundUnits != row.runsLeft() || body.BountyRefundUnits != row.bountyLeft() || body.RefundUnits != row.runsLeft()+row.bountyLeft() {
		return "amount_mismatch", nil
	}
	if body.RefundUnits > 0 {
		if err := creditEscrowV2Account(ctx, tx, body.DebitAddress, body.RefundUnits, blockTime); err != nil {
			return "", err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE fuzz_campaign_escrow SET status='closed', refunded_bounty_units=refunded_bounty_units+? WHERE campaign_id=? AND status<>'closed'`, body.BountyRefundUnits, body.CampaignID); err != nil {
		return "", err
	}
	return "accepted", nil
}

func (s *Service) bookFuzzEscrowSettleV2(ctx context.Context, tx *sql.Tx, blockTime int64, body escrowsettlev2.Body) (string, error) {
	if code, err := s.requireAcceptedEscrowOpenV2(ctx, tx, body.CampaignID); code != "" || err != nil {
		return code, err
	}
	paid, err := s.settleEventAlreadyPaidTx(ctx, tx, body.EventID)
	if err != nil {
		return "", err
	}
	if paid {
		return "event_conflict", nil
	}
	row, code, err := s.loadEscrowV2Ledger(ctx, tx, body.CampaignID)
	if code != "" || err != nil {
		return code, err
	}
	pay, fee, paidSlice, code := quoteEscrowSettleV2(row, body)
	if code != "" {
		return code, nil
	}
	if body.PayUnits != pay || body.FeeUnits != fee {
		return "amount_mismatch", nil
	}
	if err := creditEscrowV2Account(ctx, tx, body.MinerAddress, pay, blockTime); err != nil {
		return "", err
	}
	if fee > 0 {
		if err := creditEscrowV2Account(ctx, tx, DevFeeAddress, fee, blockTime); err != nil {
			return "", err
		}
	}
	switch body.SettleKind {
	case "run", "run_floor":
		_, err = tx.ExecContext(ctx, `UPDATE fuzz_campaign_escrow SET runs_paid_units=runs_paid_units+?, runs_done=runs_done+1 WHERE campaign_id=?`, pay, body.CampaignID)
	case "finding", "bounty":
		_, err = tx.ExecContext(ctx, `UPDATE fuzz_campaign_escrow SET bounty_paid_units=?, finding_winner=?, status='bounty_paid' WHERE campaign_id=?`, paidSlice, body.MinerAddress, body.CampaignID)
	case "crash_bonus", "unique_crash":
		_, err = tx.ExecContext(ctx, `UPDATE fuzz_campaign_escrow SET crash_bonus_paid_units=? WHERE campaign_id=?`, pay, body.CampaignID)
	}
	if err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO fuzz_settle_applied(event_id,campaign_id,kind,applied_at) VALUES(?,?,?,?)`, body.EventID, body.CampaignID, body.SettleKind, blockTime); err != nil {
		return "", err
	}
	return "accepted", nil
}

func (s *Service) requireAcceptedEscrowOpenV2(ctx context.Context, tx *sql.Tx, campaignID string) (string, error) {
	var n int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_escrow_open_receipts WHERE campaign_id=? AND outcome='accepted'`, campaignID).Scan(&n)
	if err != nil {
		return "", err
	}
	if n != 1 {
		return "not_v2_escrow", nil
	}
	return "", nil
}

func (s *Service) loadEscrowV2Ledger(ctx context.Context, tx *sql.Tx, campaignID string) (escrowV2LedgerRow, string, error) {
	var row escrowV2LedgerRow
	err := tx.QueryRowContext(ctx, `SELECT status, runs_pool_units, bounty_pool_units, runs_paid_units, bounty_paid_units,
 COALESCE(crash_bonus_paid_units,0), per_run_units, COALESCE(finding_winner,''), COALESCE(refunded_bounty_units,0),
 COALESCE(escrow_split,'20_80'), COALESCE(fee_asset,''), COALESCE(payer_address,''), COALESCE(debit_address,'')
 FROM fuzz_campaign_escrow WHERE campaign_id=?`, campaignID).Scan(
		&row.status, &row.runsPoolUnits, &row.bountyPoolUnits, &row.runsPaidUnits, &row.bountyPaidUnits,
		&row.crashBonusPaidUnits, &row.perRunUnits, &row.findingWinner, &row.refundedBountyUnits,
		&row.escrowSplit, &row.feeAsset, &row.payerAddress, &row.debitAddress)
	if errors.Is(err, sql.ErrNoRows) {
		return row, "escrow_missing", nil
	}
	if err != nil {
		return row, "", err
	}
	return row, "", nil
}

func quoteEscrowSettleV2(row escrowV2LedgerRow, body escrowsettlev2.Body) (pay, fee, paidSlice uint64, code string) {
	switch body.SettleKind {
	case "run", "run_floor":
		if row.status != "open" && row.status != "bounty_paid" {
			return 0, 0, 0, "escrow_closed"
		}
		floor := 0
		if body.SettleKind == "run_floor" {
			floor = body.FloorBPS
		}
		quoted, ok := previewEscrowV2RunPay(row, floor)
		if !ok {
			return 0, 0, 0, "depleted"
		}
		return quoted, 0, quoted, ""
	case "finding", "bounty":
		if row.status != "open" {
			if row.status == "bounty_paid" {
				return 0, 0, 0, "already_paid"
			}
			return 0, 0, 0, "escrow_closed"
		}
		if row.bountyPaidUnits > 0 || row.findingWinner != "" {
			return 0, 0, 0, "already_paid"
		}
		if row.refundedBountyUnits > 0 || row.bountyPoolUnits < row.crashBonusPaidUnits {
			return 0, 0, 0, "depleted"
		}
		remaining := row.bountyPoolUnits - row.crashBonusPaidUnits
		if remaining == 0 {
			return 0, 0, 0, "depleted"
		}
		var minerUnits, feeUnits, slice uint64
		if row.escrowSplit == fuzzescrow.EscrowSplit5050 {
			var ok bool
			minerUnits, feeUnits, ok = fuzzescrow.HuntBountyPayoutUnits(remaining, body.Severity)
			if !ok {
				return 0, 0, 0, "invalid_severity"
			}
			slice = minerUnits + feeUnits
		} else {
			minerUnits, feeUnits = fuzzescrow.BountyPayoutUnits(remaining)
			slice = remaining
		}
		if strings.TrimSpace(row.feeAsset) != "" {
			minerUnits += feeUnits
			feeUnits = 0
		}
		if minerUnits == 0 {
			return 0, 0, 0, "depleted"
		}
		return minerUnits, feeUnits, slice, ""
	case "crash_bonus", "unique_crash":
		if row.status != "open" && row.status != "bounty_paid" {
			return 0, 0, 0, "escrow_closed"
		}
		if row.crashBonusPaidUnits > 0 {
			return 0, 0, 0, "already_paid"
		}
		if row.refundedBountyUnits > 0 || row.bountyPoolUnits < row.bountyPaidUnits {
			return 0, 0, 0, "depleted"
		}
		remaining := row.bountyPoolUnits - row.bountyPaidUnits
		bonus := fuzzescrow.UniqueCrashBonusUnitsForSplit(row.bountyPoolUnits, row.escrowSplit)
		if bonus == 0 || bonus > remaining {
			return 0, 0, 0, "depleted"
		}
		return bonus, 0, bonus, ""
	default:
		return 0, 0, 0, "invalid_terms"
	}
}

func previewEscrowV2RunPay(row escrowV2LedgerRow, floorBPS int) (uint64, bool) {
	if floorBPS < 0 || floorBPS > 10000 {
		return 0, false
	}
	pay := row.perRunUnits
	if floorBPS > 0 {
		pay = row.perRunUnits * uint64(floorBPS) / 10000
		if pay == 0 && row.perRunUnits > 0 {
			pay = 1
		}
	}
	if pay == 0 || pay > row.perRunUnits {
		return 0, false
	}
	if row.runsPaidUnits+pay > row.runsPoolUnits {
		if row.runsPoolUnits <= row.runsPaidUnits {
			return 0, false
		}
		// A partial last slice is not silently shrunk. The body must name the
		// exact remainder, and only when that remainder is below one slice.
		pay = row.runsPoolUnits - row.runsPaidUnits
	}
	if pay == 0 {
		return 0, false
	}
	return pay, true
}

func creditEscrowV2Account(ctx context.Context, tx *sql.Tx, addr string, units uint64, blockTime int64) error {
	if units == 0 {
		return nil
	}
	if !FitsSQLiteBindUint64(units) {
		return errors.New("chain: credit units out of supported range")
	}
	var cur uint64
	err := tx.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address=?`, addr).Scan(&cur)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil && (cur > math.MaxUint64-units || cur+units > math.MaxInt64) {
		return errors.New("chain: balance overflow")
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO accounts(address,balance_units,next_nonce,updated_at) VALUES(?,?,0,?)
 ON CONFLICT(address) DO UPDATE SET balance_units=accounts.balance_units+excluded.balance_units, updated_at=excluded.updated_at`, addr, units, blockTime)
	return err
}
