package chain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"hackme/api/escrowreopenv2"
)

// FuzzEscrowCloseBody is the committed cancel/finalize refund. The hub may report
// the escrow closed immediately; both nodes credit DebitAddress only when this body
// is applied. A second apply sees status=closed and does not pay again.
type FuzzEscrowCloseBody struct {
	CampaignID        string `json:"campaign_id"`
	RefundUnits       uint64 `json:"refund_units"`
	RunsRefundUnits   uint64 `json:"runs_refund_units"`
	BountyRefundUnits uint64 `json:"bounty_refund_units"`
	DebitAddress      string `json:"debit_address"`
	PayerAddress      string `json:"payer_address,omitempty"`
	// UndoUnstartedFee is set only for a failed create. Apply reverses the v2 fee
	// (platform leg and burn) and deletes the row. A normal cancel or finalize leaves
	// it false and keeps the fee. Replay after the row is gone does not pay again.
	UndoUnstartedFee bool `json:"undo_unstarted_fee,omitempty"`
}

// FuzzEscrowReopenBody re-locks the unpaid run pool. It is a debit, so it sorts
// before settles. The hub does not move HMC until apply.
type FuzzEscrowReopenBody struct {
	CampaignID   string `json:"campaign_id"`
	DebitUnits   uint64 `json:"debit_units"`
	DebitAddress string `json:"debit_address"`
	PayerAddress string `json:"payer_address,omitempty"`
}

func (s *Service) queueFuzzEscrowCloseTx(ctx context.Context, tx *sql.Tx, campaignID string, runsRefund, bountyRefund uint64, undoUnstarted bool) error {
	body, err := s.fuzzEscrowCloseBody(ctx, tx, campaignID, runsRefund, bountyRefund)
	if err != nil {
		return err
	}
	body.UndoUnstartedFee = undoUnstarted
	// Undo still reverses the v1 fee path. A v2 campaign with an accepted open
	// receipt cannot take this undo, and a missing receipt stays on v1.
	if !undoUnstarted && s.escrowCloseV2ProducerActive(ctx) {
		v2, ok, err := s.fuzzEscrowCloseV2BodyTx(ctx, tx, campaignID)
		if err != nil {
			return err
		}
		if ok {
			return insertEscrowCloseV2Tx(ctx, tx, v2)
		}
	}
	return insertEconomyPoolTx(ctx, tx, BlockTxFuzzEscrowClose, body, body.DebitAddress)
}

func (s *Service) queueFuzzEscrowReopenTx(ctx context.Context, tx *sql.Tx, campaignID string, need uint64) error {
	if s.escrowCloseV2ProducerActive(ctx) {
		queued, err := s.queueEscrowReopenV2Tx(ctx, tx, campaignID, need)
		if err != nil || queued {
			return err
		}
	}
	debit, payer, err := s.fuzzEscrowMoveTarget(ctx, tx, campaignID)
	if err != nil {
		return err
	}
	body := FuzzEscrowReopenBody{
		CampaignID:   campaignID,
		DebitUnits:   need,
		DebitAddress: debit,
		PayerAddress: payer,
	}
	return insertEconomyPoolTx(ctx, tx, BlockTxFuzzEscrowReopen, body, debit)
}

func (s *Service) queueEscrowReopenV2Tx(ctx context.Context, tx *sql.Tx, campaignID string, need uint64) (bool, error) {
	var closes, reopens int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_escrow_close_receipts WHERE campaign_id=? AND outcome='accepted'`, campaignID).Scan(&closes); err != nil {
		return false, err
	}
	if closes == 0 {
		return false, nil
	}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_escrow_reopen_receipts WHERE campaign_id=? AND outcome='accepted'`, campaignID).Scan(&reopens); err != nil {
		return false, err
	}
	row, code, err := s.loadEscrowV2Ledger(ctx, tx, campaignID)
	if err != nil {
		return false, err
	}
	if code != "" {
		return false, fmt.Errorf("escrow reopen v2: ledger %s", code)
	}
	claimed, found, err := s.localPrepaidClaimTx(ctx, tx, campaignID)
	if err != nil {
		return false, err
	}
	// A missing projection is not a self-funded close. Hold prepaid when this
	// node recorded the tenant debit, and also when the close projection has
	// not landed yet but the open stored a payer.
	if strings.TrimSpace(row.payerAddress) != "" && (!found || claimed) {
		if err := s.holdReopenPrepaidTx(ctx, tx, campaignID, row.payerAddress, need); err != nil {
			return false, err
		}
	}
	body := escrowreopenv2.Body{
		OperationID:  escrowReopenV2OperationID(campaignID, reopens+1, need),
		CampaignID:   campaignID,
		DebitUnits:   need,
		DebitAddress: row.debitAddress,
		PayerAddress: row.payerAddress,
	}
	if err := body.ValidateTerms(); err != nil {
		return false, err
	}
	raw, err := body.CanonicalJSON()
	if err != nil {
		return false, err
	}
	bt := BlockTx{Kind: escrowReopenV2Kind, Body: raw}
	_, err = tx.ExecContext(ctx,
		`INSERT INTO economy_pool (tx_hash, kind, body_json, from_address, received_at, status, reject_code)
		 VALUES (?,?,?,?,?, 'pending', '')
		 ON CONFLICT(tx_hash) DO UPDATE SET status='pending', reject_code='', received_at=excluded.received_at
		   WHERE economy_pool.status='rejected'`,
		bt.HashHex(), escrowReopenV2Kind, string(raw), body.DebitAddress, time.Now().Unix())
	return true, err
}

func (s *Service) fuzzEscrowCloseBody(ctx context.Context, tx *sql.Tx, campaignID string, runsRefund, bountyRefund uint64) (FuzzEscrowCloseBody, error) {
	debit, payer, err := s.fuzzEscrowMoveTarget(ctx, tx, campaignID)
	if err != nil {
		return FuzzEscrowCloseBody{}, err
	}
	refund := runsRefund + bountyRefund
	return FuzzEscrowCloseBody{
		CampaignID:        campaignID,
		RefundUnits:       refund,
		RunsRefundUnits:   runsRefund,
		BountyRefundUnits: bountyRefund,
		DebitAddress:      debit,
		PayerAddress:      payer,
	}, nil
}

// fuzzEscrowMoveTarget is the accounts address to credit or debit, plus the tenant
// prepaid owner when the escrow was opened from prepaid (payer non-empty).
func (s *Service) fuzzEscrowMoveTarget(ctx context.Context, tx *sql.Tx, campaignID string) (debit, payer string, err error) {
	addr, tenant, err := s.fuzzEscrowRefundAddr(ctx, tx, campaignID)
	if err != nil {
		return "", "", err
	}
	if tenant {
		return DevFeeAddress, addr, nil
	}
	return addr, "", nil
}

func insertEconomyPoolTx(ctx context.Context, tx *sql.Tx, kind string, body any, from string) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	bt := BlockTx{Kind: kind, Body: raw}
	// A rejected identical body must be retryable. The hash is the kind plus the
	// body, so a later reopen with the same unpaid remainder would otherwise sit
	// behind the earlier reject and never enter a block. Included rows are deleted,
	// and a pending row stays pending.
	_, err = tx.ExecContext(ctx,
		`INSERT INTO economy_pool (tx_hash, kind, body_json, from_address, received_at, status, reject_code)
		 VALUES (?,?,?,?,?, 'pending', '')
		 ON CONFLICT(tx_hash) DO UPDATE SET status='pending', reject_code='', received_at=excluded.received_at
		   WHERE economy_pool.status='rejected'`,
		bt.HashHex(), kind, string(raw), strings.TrimSpace(from), time.Now().Unix())
	return err
}

func (s *Service) applyFuzzEscrowCloseV1(ctx context.Context, tx *sql.Tx, body FuzzEscrowCloseBody) (bool, string, error) {
	body.CampaignID = strings.TrimSpace(body.CampaignID)
	body.DebitAddress = strings.TrimSpace(body.DebitAddress)
	body.PayerAddress = OrdersPrepaidNormalizeAddr(body.PayerAddress)
	if body.CampaignID == "" || body.DebitAddress == "" {
		return false, "malformed_body", nil
	}
	row, err := s.lockFuzzEscrowTx(ctx, tx, body.CampaignID)
	if errors.Is(err, ErrFuzzEscrowNotFound) {
		return false, "escrow_closed", nil
	}
	if err != nil {
		return false, "", err
	}
	if row.status == "closed" {
		return false, "idempotent_replay", nil
	}
	if body.UndoUnstartedFee {
		err := s.undoUnstartedFuzzEscrowTx(ctx, tx, body.CampaignID)
		switch {
		case err == nil:
			return true, "", nil
		case errors.Is(err, ErrFuzzEscrowNotFound):
			return false, "escrow_closed", nil
		case errors.Is(err, ErrFuzzEscrowStarted):
			// A payout won the race. Refund only the leftover and keep the fee.
			row, err = s.lockFuzzEscrowTx(ctx, tx, body.CampaignID)
			if errors.Is(err, ErrFuzzEscrowNotFound) {
				return false, "escrow_closed", nil
			}
			if err != nil {
				return false, "", err
			}
			if row.status == "closed" {
				return false, "idempotent_replay", nil
			}
		default:
			return false, "", err
		}
	}
	if !fuzzEscrowMoveMatches(body.DebitAddress, body.PayerAddress, row.debitAddress, row.payerAddress) {
		return false, "amount_mismatch", nil
	}
	runsLeft := uint64(0)
	if row.runsPoolUnits > row.runsPaidUnits {
		runsLeft = row.runsPoolUnits - row.runsPaidUnits
	}
	bountyLeft := row.bountyLeftUnits()
	runsCredit, bountyCredit := body.RunsRefundUnits, body.BountyRefundUnits
	if runsCredit == 0 && bountyCredit == 0 && body.RefundUnits > 0 {
		credit := body.RefundUnits
		totalLeft := runsLeft + bountyLeft
		if credit > totalLeft {
			credit = totalLeft
		}
		bountyCredit = bountyLeft
		if bountyCredit > credit {
			bountyCredit = credit
		}
		runsCredit = credit - bountyCredit
	}
	if runsCredit > runsLeft {
		runsCredit = runsLeft
	}
	if bountyCredit > bountyLeft {
		bountyCredit = bountyLeft
	}
	total := runsCredit + bountyCredit
	if total > 0 {
		if err := s.creditEscrowRefundTo(ctx, tx, body.DebitAddress, body.PayerAddress, total); err != nil {
			return false, "", err
		}
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE fuzz_campaign_escrow SET status='closed', refunded_bounty_units=refunded_bounty_units+? WHERE campaign_id=?`,
		bountyCredit, body.CampaignID); err != nil {
		return false, "", err
	}
	if err := s.checkEconomicInvariants(ctx, tx); err != nil {
		return false, "", err
	}
	return true, "", nil
}

func (s *Service) applyFuzzEscrowReopenV1(ctx context.Context, tx *sql.Tx, body FuzzEscrowReopenBody) (bool, string, error) {
	body.CampaignID = strings.TrimSpace(body.CampaignID)
	body.DebitAddress = strings.TrimSpace(body.DebitAddress)
	body.PayerAddress = OrdersPrepaidNormalizeAddr(body.PayerAddress)
	if body.CampaignID == "" || body.DebitAddress == "" || body.DebitUnits == 0 {
		return false, "malformed_body", nil
	}
	row, err := s.lockFuzzEscrowTx(ctx, tx, body.CampaignID)
	if errors.Is(err, ErrFuzzEscrowNotFound) {
		return false, "escrow_closed", nil
	}
	if err != nil {
		return false, "", err
	}
	if row.status == "open" {
		return false, "idempotent_replay", nil
	}
	if row.status != "closed" {
		return false, "not_closed", nil
	}
	need := uint64(0)
	if row.runsPoolUnits > row.runsPaidUnits {
		need = row.runsPoolUnits - row.runsPaidUnits
	}
	if need == 0 {
		return false, "nothing_to_relock", nil
	}
	// A later settle may have paid some runs after this reopen was queued, so the
	// body may name more than what is still unpaid. It may not name less: debiting
	// a token and flipping the row back to open would leave the rest of the pool
	// payable without funding it. Pay exactly what is still unpaid.
	if body.DebitUnits < need {
		return false, "amount_mismatch", nil
	}
	if !fuzzEscrowMoveMatches(body.DebitAddress, body.PayerAddress, row.debitAddress, row.payerAddress) {
		return false, "amount_mismatch", nil
	}
	debit := need
	if err := s.debitEscrowRelock(ctx, tx, body.DebitAddress, body.PayerAddress, debit); err != nil {
		if errors.Is(err, ErrFuzzInsufficientBalance) {
			return false, "insufficient_balance", nil
		}
		return false, "", err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE fuzz_campaign_escrow SET status='open' WHERE campaign_id=?`, body.CampaignID); err != nil {
		return false, "", err
	}
	if err := s.checkEconomicInvariants(ctx, tx); err != nil {
		return false, "", err
	}
	return true, "", nil
}

// fuzzEscrowMoveMatches requires the body to name the row's stored debit and
// payer when those were recorded at open. An empty stored address keeps the
// body, so a row opened before the columns existed still refunds as it did.
func fuzzEscrowMoveMatches(bodyDebit, bodyPayer, rowDebit, rowPayer string) bool {
	rowDebit = strings.TrimSpace(rowDebit)
	if rowDebit != "" && rowDebit != strings.TrimSpace(bodyDebit) {
		return false
	}
	rowPayer = OrdersPrepaidNormalizeAddr(rowPayer)
	if rowPayer != "" && rowPayer != OrdersPrepaidNormalizeAddr(bodyPayer) {
		return false
	}
	return true
}

func (s *Service) creditEscrowRefundTo(ctx context.Context, tx *sql.Tx, debitAddr, payerAddr string, units uint64) error {
	if units == 0 {
		return nil
	}
	payerAddr = OrdersPrepaidNormalizeAddr(payerAddr)
	if payerAddr != "" {
		if err := s.creditOrdersPrepaidTx(ctx, tx, payerAddr, units); err != nil {
			return err
		}
		return s.creditAccountsOnly(ctx, tx, debitAddr, units)
	}
	return s.creditUnits(ctx, tx, debitAddr, units)
}

func (s *Service) debitEscrowRelock(ctx context.Context, tx *sql.Tx, debitAddr, payerAddr string, units uint64) error {
	if units == 0 {
		return nil
	}
	debitAddr = strings.TrimSpace(debitAddr)
	payerAddr = OrdersPrepaidNormalizeAddr(payerAddr)
	if payerAddr != "" {
		if err := s.debitOrdersPrepaidAvailableTx(ctx, tx, payerAddr, units); err != nil {
			return err
		}
		return s.debitAccountsOnly(ctx, tx, debitAddr, units)
	}
	var walletAddr string
	var bal uint64
	err := tx.QueryRowContext(ctx, `SELECT address, balance_units FROM wallet WHERE id=1`).Scan(&walletAddr, &bal)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil && strings.TrimSpace(walletAddr) == debitAddr {
		if bal < units {
			return ErrFuzzInsufficientBalance
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE wallet SET balance_units = balance_units - ?, balance_hmc = (balance_units - ?) / ? WHERE id=1`,
			units, units, float64(UnitsPerHMC)); err != nil {
			return err
		}
	}
	return s.debitAccountsOnly(ctx, tx, debitAddr, units)
}

// detachPendingFuzzEscrowOpen removes a not-yet-included fuzz_escrow_open row in this
// transaction so the refund and the delete commit together. If a block already
// committed the open, it returns ErrFuzzEscrowOpenIncluded and does not leave a
// balance change in the caller's transaction (a stray pending twin is deleted and
// committed on its own so the next block cannot book the open again).
func (s *Service) detachPendingFuzzEscrowOpen(ctx context.Context, tx *sql.Tx, campaignID string) error {
	rows, err := tx.QueryContext(ctx,
		`SELECT tx_hash, status, reject_code, body_json FROM economy_pool WHERE kind=?`, BlockTxFuzzEscrowOpen)
	if err != nil {
		return err
	}
	defer rows.Close()
	var pending []string
	included := false
	for rows.Next() {
		var hash, status, reject, bodyJSON string
		if err := rows.Scan(&hash, &status, &reject, &bodyJSON); err != nil {
			return err
		}
		var body FuzzEscrowOpenBody
		if json.Unmarshal([]byte(bodyJSON), &body) != nil || body.CampaignID != campaignID {
			continue
		}
		if status == "pending" {
			pending = append(pending, hash)
			continue
		}
		if reject == "idempotent_replay" {
			included = true
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	if !included && EconomyInBlockActiveForIndex(s.FeeEraTipHeight(ctx)+1) {
		// The open is inserted into economy_pool in the same transaction as the
		// escrow row. Once a block applies it, that pool row is deleted. An empty
		// pending set means the open is already consensus — do not miss it because
		// a JSON search failed to see the campaign id.
		if len(pending) == 0 {
			included = true
		} else if err := s.blocksCommitFuzzEscrowOpen(ctx, tx, campaignID, &included); err != nil {
			return err
		}
	}
	if included {
		if len(pending) > 0 {
			for _, hash := range pending {
				if _, err := tx.ExecContext(ctx, `DELETE FROM economy_pool WHERE tx_hash=? AND status='pending'`, hash); err != nil {
					return err
				}
			}
			if err := tx.Commit(); err != nil {
				return err
			}
		}
		return ErrFuzzEscrowOpenIncluded
	}
	for _, hash := range pending {
		if _, err := tx.ExecContext(ctx, `DELETE FROM economy_pool WHERE tx_hash=? AND status='pending'`, hash); err != nil {
			return err
		}
	}
	return nil
}

// blocksCommitFuzzEscrowOpen reports whether any stored block commits an open for
// campaignID. The kind filter is a bound constant. The campaign id is compared in Go
// after JSON decode, so a quote inside the id cannot break out of a search string.
func (s *Service) blocksCommitFuzzEscrowOpen(ctx context.Context, tx *sql.Tx, campaignID string, included *bool) error {
	rows, err := tx.QueryContext(ctx, `SELECT json FROM blocks WHERE instr(json, ?) > 0`, BlockTxFuzzEscrowOpen)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return err
		}
		if blockCommitsFuzzEscrowOpen([]byte(raw), campaignID) {
			*included = true
			return nil
		}
	}
	return rows.Err()
}

func blockCommitsFuzzEscrowOpen(raw []byte, campaignID string) bool {
	campaignID = strings.TrimSpace(campaignID)
	if campaignID == "" || len(raw) == 0 {
		return false
	}
	var blk struct {
		TxSet []json.RawMessage `json:"tx_set"`
	}
	if json.Unmarshal(raw, &blk) != nil {
		return false
	}
	for _, rawTx := range blk.TxSet {
		var bt BlockTx
		if json.Unmarshal(rawTx, &bt) != nil || bt.Kind != BlockTxFuzzEscrowOpen {
			continue
		}
		var body FuzzEscrowOpenBody
		if json.Unmarshal(bt.Body, &body) != nil {
			continue
		}
		if strings.TrimSpace(body.CampaignID) == campaignID {
			return true
		}
	}
	return false
}
