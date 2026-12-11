package chain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"hackme/internal/fuzzescrow"
)

// ApplyFuzzSettleOnce credits a settle kind at most once per durable event_id.
// The applied-event row and the escrow credit share one SQLite transaction, so a
// crash cannot leave a marked event unpaid or allow a timeout retry to double-pay.
func (s *Service) ApplyFuzzSettleOnce(ctx context.Context, eventID, kind, campaignID, minerAddress, severity string) (*FuzzEscrowRow, bool, error) {
	if s == nil || s.db == nil {
		return nil, false, fmt.Errorf("chain: no database")
	}
	eventID = strings.TrimSpace(eventID)
	kind = strings.TrimSpace(strings.ToLower(kind))
	campaignID = strings.TrimSpace(campaignID)
	minerAddress = strings.TrimSpace(minerAddress)
	severity = strings.TrimSpace(strings.ToLower(severity))
	if eventID == "" || campaignID == "" || kind == "" {
		return nil, false, fmt.Errorf("chain: settle once requires event_id, campaign_id, kind")
	}
	if EconomyInBlockActiveForIndex(s.FeeEraTipHeight(ctx) + 1) {
		return nil, false, errors.New("chain: fuzz settle must be committed in a block above the economy activation height")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().Unix()
	res, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO fuzz_settle_applied (event_id, campaign_id, kind, applied_at) VALUES (?, ?, ?, ?)`,
		eventID, campaignID, kind, now)
	if err != nil {
		return nil, false, err
	}
	aff, _ := res.RowsAffected()
	if aff == 0 {
		// Already applied — safe no-op (lost ACK / relay timeout redelivery).
		_ = tx.Rollback()
		row, gerr := s.getFuzzEscrowUnlocked(ctx, campaignID)
		return row, false, gerr
	}

	var payErr error
	switch kind {
	case "run":
		payErr = s.payFuzzRunTx(ctx, tx, campaignID, minerAddress)
	case "run_floor":
		// Hunt CLEAN without proven edges — fractional shard (not full PayRun).
		payErr = s.payFuzzRunFloorTx(ctx, tx, campaignID, minerAddress)
	case "finding", "bounty":
		payErr = s.payFuzzBountyTx(ctx, tx, campaignID, minerAddress, severity)
	case "crash_bonus", "unique_crash":
		payErr = s.payFuzzCrashBonusTx(ctx, tx, campaignID, minerAddress)
	case "finalize", "close":
		payErr = s.finalizeFuzzEscrowTx(ctx, tx, campaignID)
	default:
		payErr = fmt.Errorf("chain: unknown settle kind %q", kind)
	}
	if payErr != nil {
		// M5: do not mark applied on deplete/closed/already-paid — miner must not lose
		// the event when finalize races settle. Rollback drops the INSERT OR IGNORE row.
		return nil, true, payErr
	}
	if err := tx.Commit(); err != nil {
		return nil, true, err
	}
	row, gerr := s.getFuzzEscrowUnlocked(ctx, campaignID)
	return row, true, gerr
}

func isFuzzSettleDrainErr(err error) bool {
	// Closed must not drain/ACK unpaid events (see fuzzSettleOutboxDrainOnErr).
	return errors.Is(err, ErrFuzzEscrowDepleted) ||
		errors.Is(err, ErrFuzzEscrowAlreadyPaid)
}

func (s *Service) getFuzzEscrowUnlocked(ctx context.Context, campaignID string) (*FuzzEscrowRow, error) {
	r, err := s.readFuzzEscrow(ctx, s.db, campaignID)
	if err != nil {
		return nil, err
	}
	return fuzzEscrowPublic(r), nil
}

func (s *Service) payFuzzRunTx(ctx context.Context, tx *sql.Tx, campaignID, minerAddress string) error {
	return s.payFuzzRunAmountTx(ctx, tx, campaignID, minerAddress, 0)
}

// payFuzzRunFloorTx pays a fractional Hunt CLEAN floor slice (default 10% of per_run_units).
func (s *Service) payFuzzRunFloorTx(ctx context.Context, tx *sql.Tx, campaignID, minerAddress string) error {
	return s.payFuzzRunAmountTx(ctx, tx, campaignID, minerAddress, HuntEngineFloorPayBPS())
}

// fuzzPreviewRunPay is the run-slice formula shared by queue-time stamping and apply.
// floorBPS==0 pays the full per-run slice; otherwise perRun * bps / 10000 (min 1),
// capped at the unpaid run pool.
func fuzzPreviewRunPay(row *fuzzEscrowDBRow, floorBPS int) (uint64, bool) {
	if row == nil || (row.status != "open" && row.status != "bounty_paid") {
		return 0, false
	}
	pay := row.perRunUnits
	if floorBPS > 0 {
		pay = row.perRunUnits * uint64(floorBPS) / 10000
		if pay == 0 && row.perRunUnits > 0 {
			pay = 1
		}
	}
	if row.runsPaidUnits+pay > row.runsPoolUnits {
		if row.runsPoolUnits <= row.runsPaidUnits {
			return 0, false
		}
		pay = row.runsPoolUnits - row.runsPaidUnits
	}
	if pay == 0 {
		return 0, false
	}
	return pay, true
}

// payFuzzRunAmountTx credits one run. floorBPS==0 → full perRunUnits; else pay = perRun * bps / 10000 (min 1).
func (s *Service) payFuzzRunAmountTx(ctx context.Context, tx *sql.Tx, campaignID, minerAddress string, floorBPS int) error {
	if !IsValidAddress(minerAddress) {
		return errors.New("chain: valid miner_address required")
	}
	// 0 means the full per-run slice. Anything outside the basis-point range can
	// multiply past one slice and, after the pool clamp, pay the whole runs pool
	// for a single run. Honest stamps stay inside 1..10000.
	if floorBPS < 0 || floorBPS > 10000 {
		return errFuzzSettlePayUnits
	}
	row, err := s.lockFuzzEscrowTx(ctx, tx, campaignID)
	if err != nil {
		return err
	}
	pay, ok := fuzzPreviewRunPay(row, floorBPS)
	if !ok {
		if row.status != "open" && row.status != "bounty_paid" {
			return ErrFuzzEscrowClosed
		}
		return ErrFuzzEscrowDepleted
	}
	return s.creditFuzzRunPay(ctx, tx, campaignID, minerAddress, pay)
}

// errFuzzSettlePayUnits is a committed pay_units larger than the row's per-run
// slice. Mapped to a soft amount_mismatch so the block still applies.
var errFuzzSettlePayUnits = errors.New("chain: fuzz settle pay exceeds per-run slice")

// errFuzzSettleSeverity is a committed bounty severity the row will not pay
// (not medium|high|critical, or a Hunt share the pool cannot release). It is a
// soft invalid_severity so the block still applies.
var errFuzzSettleSeverity = errors.New("chain: bounty severity must be medium|high|critical")

// payFuzzRunFixedTx credits the committed pay_units, still capped by the unpaid run pool.
func (s *Service) payFuzzRunFixedTx(ctx context.Context, tx *sql.Tx, campaignID, minerAddress string, pay uint64) error {
	if !IsValidAddress(minerAddress) {
		return errors.New("chain: valid miner_address required")
	}
	row, err := s.lockFuzzEscrowTx(ctx, tx, campaignID)
	if err != nil {
		return err
	}
	if row.status != "open" && row.status != "bounty_paid" {
		return ErrFuzzEscrowClosed
	}
	// Honest stamps are one per-run slice or a floor below it. A body that names
	// the whole runs pool would credit that and still count a single run.
	if pay == 0 || row.perRunUnits == 0 || pay > row.perRunUnits {
		return errFuzzSettlePayUnits
	}
	if row.runsPaidUnits+pay > row.runsPoolUnits {
		if row.runsPoolUnits <= row.runsPaidUnits {
			return ErrFuzzEscrowDepleted
		}
		pay = row.runsPoolUnits - row.runsPaidUnits
	}
	if pay == 0 {
		return ErrFuzzEscrowDepleted
	}
	return s.creditFuzzRunPay(ctx, tx, campaignID, minerAddress, pay)
}

func (s *Service) creditFuzzRunPay(ctx context.Context, tx *sql.Tx, campaignID, minerAddress string, pay uint64) error {
	if err := s.creditUnits(ctx, tx, minerAddress, pay); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx,
		`UPDATE fuzz_campaign_escrow SET runs_paid_units=runs_paid_units+?, runs_done=runs_done+1 WHERE campaign_id=?`,
		pay, campaignID)
	return err
}

// payFuzzCrashBonusTx pays a one-shot unique-crash bonus from the bounty pool without closing bounty.
func (s *Service) payFuzzCrashBonusTx(ctx context.Context, tx *sql.Tx, campaignID, minerAddress string) error {
	if !IsValidAddress(minerAddress) {
		return errors.New("chain: valid miner_address required")
	}
	row, err := s.lockFuzzEscrowTx(ctx, tx, campaignID)
	if err != nil {
		return err
	}
	// Runs and crash-bonus may still settle after a Hunt/Dig bounty slice (status bounty_paid).
	// Only fully closed escrow rejects further credits.
	if row.status != "open" && row.status != "bounty_paid" {
		return ErrFuzzEscrowClosed
	}
	if row.crashBonusPaidUnits > 0 {
		return ErrFuzzEscrowAlreadyPaid
	}
	if row.refundedBountyUnits > 0 {
		return ErrFuzzEscrowDepleted // bounty pool already went back to the payer (terminal)
	}
	remaining := row.bountyPoolUnits - row.bountyPaidUnits
	if remaining == 0 || row.bountyPoolUnits < row.bountyPaidUnits {
		return ErrFuzzEscrowDepleted
	}
	bonus := fuzzescrow.UniqueCrashBonusUnitsForSplit(row.bountyPoolUnits, row.escrowSplit)
	if bonus == 0 || bonus > remaining {
		return ErrFuzzEscrowDepleted
	}
	if err := s.creditUnits(ctx, tx, minerAddress, bonus); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx,
		`UPDATE fuzz_campaign_escrow SET crash_bonus_paid_units=? WHERE campaign_id=?`,
		bonus, campaignID)
	return err
}

func (s *Service) payFuzzBountyTx(ctx context.Context, tx *sql.Tx, campaignID, minerAddress, severity string) error {
	if !IsValidAddress(minerAddress) {
		return errors.New("chain: valid miner_address required")
	}
	if severity != "high" && severity != "critical" && severity != "medium" {
		return errFuzzSettleSeverity
	}
	row, err := s.lockFuzzEscrowTx(ctx, tx, campaignID)
	if err != nil {
		return err
	}
	if row.status == "bounty_paid" {
		// A later finding after the bounty was paid is a terminal no-op (AlreadyPaid is ACKed by
		// both drains); Closed kept it pending forever and blocked the escrow finalize.
		return ErrFuzzEscrowAlreadyPaid
	}
	if row.status != "open" {
		return ErrFuzzEscrowClosed
	}
	if row.bountyPaidUnits > 0 || row.findingWinner != "" {
		return ErrFuzzEscrowAlreadyPaid
	}
	if row.refundedBountyUnits > 0 {
		return ErrFuzzEscrowDepleted // bounty pool already went back to the payer (terminal)
	}
	remaining := row.bountyPoolUnits - row.crashBonusPaidUnits
	if remaining == 0 || row.bountyPoolUnits < row.crashBonusPaidUnits {
		return ErrFuzzEscrowDepleted
	}
	var minerUnits, feeUnits uint64
	var paidSlice uint64
	if row.escrowSplit == fuzzescrow.EscrowSplit5050 {
		var ok bool
		minerUnits, feeUnits, ok = fuzzescrow.HuntBountyPayoutUnits(remaining, severity)
		if !ok {
			// Medium is accepted above but Hunt pays only high (60%) and critical
			// (100%). A dust slice below the minimum is the same: do not pay, and
			// do not fail the block.
			return errFuzzSettleSeverity
		}
		paidSlice = minerUnits + feeUnits
	} else {
		minerUnits, feeUnits = fuzzescrow.BountyPayoutUnits(remaining)
		paidSlice = remaining
	}
	if row.orderFeeTakenAtOpen() {
		// Economics v2 took the 5% platform fee (and 5% burn) out of the price at open;
		// the bounty pool is already net. Charging 5% again here moved the finder's
		// money to DevFeeAddress (fimasw, Medium). Keep the Hunt severity share.
		minerUnits += feeUnits
		feeUnits = 0
	}
	if err := s.creditUnits(ctx, tx, minerAddress, minerUnits); err != nil {
		return err
	}
	if feeUnits > 0 {
		if err := s.creditUnits(ctx, tx, DevFeeAddress, feeUnits); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx,
		`UPDATE fuzz_campaign_escrow SET bounty_paid_units=?, finding_winner=?, status='bounty_paid' WHERE campaign_id=?`,
		paidSlice, minerAddress, campaignID)
	return err
}

func (s *Service) finalizeFuzzEscrowTx(ctx context.Context, tx *sql.Tx, campaignID string) error {
	row, err := s.lockFuzzEscrowTx(ctx, tx, campaignID)
	if err != nil {
		return err
	}
	if row.status == "closed" {
		return nil
	}
	runsRefund := row.runsPoolUnits - row.runsPaidUnits
	// Net of what an earlier finalize already refunded (a reopen for settle drain re-locks runs
	// only): without it a second finalize refunded the bounty pool again — HMC from nothing.
	bountyRefund := row.bountyLeftUnits()
	refund := runsRefund + bountyRefund
	if err := s.creditFuzzEscrowRefund(ctx, tx, campaignID, refund); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE fuzz_campaign_escrow SET status='closed', refunded_bounty_units=refunded_bounty_units+? WHERE campaign_id=?`,
		bountyRefund, campaignID); err != nil {
		return err
	}
	return s.checkEconomicInvariants(ctx, tx)
}
