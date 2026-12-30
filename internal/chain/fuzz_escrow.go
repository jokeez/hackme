package chain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"hackme/internal/fuzzescrow"
)

var (
	ErrFuzzEscrowNotFound      = errors.New("chain: fuzz escrow not found")
	ErrFuzzEscrowClosed        = errors.New("chain: fuzz escrow closed")
	ErrFuzzEscrowDepleted      = errors.New("chain: fuzz escrow pool depleted")
	ErrFuzzEscrowAlreadyPaid   = errors.New("chain: fuzz bounty already paid")
	ErrFuzzInsufficientBalance = errors.New("chain: insufficient wallet balance for fuzz escrow")
	// ErrFuzzEscrowOpenIncluded: the open is already in a block. A hub-only balance
	// rollback would diverge from the witness, so callers must not move accounts.
	ErrFuzzEscrowOpenIncluded = errors.New("chain: fuzz escrow open already included in a block")
	// ErrFuzzWalletMissing is returned when wallet id=1 is absent (no genesis).
	// Mapped to HTTP escrow_unavailable — never surface sql.ErrNoRows to clients.
	ErrFuzzWalletMissing = errors.New("chain: genesis required (wallet row missing)")
)

// FuzzEscrowRow is the locked 20/80 state for a campaign.
type FuzzEscrowRow struct {
	CampaignID        string  `json:"campaign_id"`
	BudgetHMC         float64 `json:"budget_hmc"`
	RunsPoolHMC       float64 `json:"runs_pool_hmc"`
	BountyPoolHMC     float64 `json:"bounty_pool_hmc"`
	RunsPaidHMC       float64 `json:"runs_paid_hmc"`
	BountyPaidHMC     float64 `json:"bounty_paid_hmc"`
	CrashBonusPaidHMC float64 `json:"crash_bonus_paid_hmc,omitempty"`
	RunsDone          int     `json:"runs_done"`
	BudgetRuns        int     `json:"budget_runs"`
	FindingWinner     string  `json:"finding_winner,omitempty"`
	Status            string  `json:"status"`
	RefundedBountyHMC float64 `json:"refunded_bounty_hmc,omitempty"`
	RefundedRunsHMC   float64 `json:"refunded_runs_hmc,omitempty"`

	// Live transparency fields for CLI / status (computed; safe to omit when zero only where noted).
	SpentRunsHMC     float64 `json:"spent_runs_hmc"`
	LockedBountyHMC  float64 `json:"locked_bounty_hmc"`
	RunsRemainingHMC float64 `json:"runs_remaining_hmc"`
	RefundableHMC    float64 `json:"refundable_hmc"`
	RefundPath       string  `json:"refund_path"`
	// PayerAddress is set for hub tenant prepaid escrows (rc20); empty = primary wallet.
	PayerAddress string `json:"payer_address,omitempty"`
	// FeeAsset is empty for a v1 lock (100% of the customer price). HMC or SUP
	// means the row already holds the post-fee budget. Covering must not treat
	// a v1 lock as if the network's current fee had already been taken.
	FeeAsset string `json:"fee_asset,omitempty"`
}

// OpenFuzzEscrow locks budget from the primary wallet into a 20/80 split.
func (s *Service) OpenFuzzEscrow(ctx context.Context, campaignID string, budgetHMC float64, budgetRuns int) (*FuzzEscrowRow, error) {
	return s.OpenFuzzEscrowSplit(ctx, campaignID, budgetHMC, budgetRuns, fuzzescrow.EscrowSplit2080)
}

// OpenHuntEscrow locks budget using Hunt 50/50 split (budgetRuns = shard count).
func (s *Service) OpenHuntEscrow(ctx context.Context, campaignID string, budgetHMC float64, budgetShards int) (*FuzzEscrowRow, error) {
	return s.OpenFuzzEscrowSplit(ctx, campaignID, budgetHMC, budgetShards, fuzzescrow.EscrowSplit5050)
}

// OpenFuzzEscrowSplit locks budget with the selected escrow split (fee in HMC).
func (s *Service) OpenFuzzEscrowSplit(ctx context.Context, campaignID string, budgetHMC float64, budgetRuns int, escrowSplit string) (*FuzzEscrowRow, error) {
	return s.OpenFuzzEscrowWithFee(ctx, campaignID, budgetHMC, budgetRuns, escrowSplit, FeeAssetHMC)
}

// OpenFuzzEscrowWithFee locks a Dig/Hunt campaign from the primary wallet.
func (s *Service) OpenFuzzEscrowWithFee(ctx context.Context, campaignID string, budgetHMC float64, budgetRuns int, escrowSplit, feeAsset string) (*FuzzEscrowRow, error) {
	return s.openFuzzEscrowWithFee(ctx, campaignID, "", budgetHMC, budgetRuns, escrowSplit, feeAsset)
}

// OpenFuzzEscrowForOwner locks budget from hub tenant prepaid (rc20 pool Dig/Hunt).
func (s *Service) OpenFuzzEscrowForOwner(ctx context.Context, campaignID, ownerAddr string, budgetHMC float64, budgetRuns int, escrowSplit, feeAsset string) (*FuzzEscrowRow, error) {
	ownerAddr = OrdersPrepaidNormalizeAddr(ownerAddr)
	if ownerAddr == "" || !IsValidAddress(ownerAddr) {
		return nil, errors.New("chain: payer address required for tenant escrow")
	}
	return s.openFuzzEscrowWithFee(ctx, campaignID, ownerAddr, budgetHMC, budgetRuns, escrowSplit, feeAsset)
}

// OpenHuntEscrowForOwner is OpenFuzzEscrowForOwner with Hunt 50/50 split.
func (s *Service) OpenHuntEscrowForOwner(ctx context.Context, campaignID, ownerAddr string, budgetHMC float64, budgetShards int) (*FuzzEscrowRow, error) {
	return s.OpenFuzzEscrowForOwner(ctx, campaignID, ownerAddr, budgetHMC, budgetShards, fuzzescrow.EscrowSplit5050, FeeAssetHMC)
}

// openFuzzEscrowWithFee locks a Dig/Hunt campaign. Under Economics v2 budgetHMC is the customer
// price: the order fee comes out of it and the rest is miner escrow (same escrow for HMC and
// SUP fees — with SUP the payer spends escrow HMC + fee SUP). Before v2 the whole budget is escrow.
// When payerAddr is non-empty, debit orders_prepaid[payer] (hub tenant); otherwise primary wallet.
func (s *Service) openFuzzEscrowWithFee(ctx context.Context, campaignID, payerAddr string, budgetHMC float64, budgetRuns int, escrowSplit, feeAsset string) (*FuzzEscrowRow, error) {
	asset, err := NormalizeFeeAsset(feeAsset)
	if err != nil {
		return nil, err
	}
	if err := s.checkFeeAssetAllowed(asset); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	campaignID = strings.TrimSpace(campaignID)
	payerAddr = OrdersPrepaidNormalizeAddr(payerAddr)
	if campaignID == "" {
		return nil, errors.New("chain: campaign_id required")
	}
	if s.EscrowOpenV2RequiredForNextBlock(ctx) {
		return nil, errors.New("chain: fuzz_escrow_open_v2 required")
	}
	minBudget := fuzzescrow.MinCampaignBudgetHMC
	switch escrowSplit {
	case fuzzescrow.EscrowSplit5050:
		minBudget = fuzzescrow.HuntMinLiteBudgetHMC
	case fuzzescrow.EscrowSplit4060:
		minBudget = fuzzescrow.MinDeepCampaignBudgetHMC
	}
	if budgetHMC < minBudget {
		return nil, fmt.Errorf("fuzz escrow: budget below minimum %.2f HMC", minBudget)
	}
	if budgetHMC > fuzzescrow.MaxCampaignBudgetHMC {
		return nil, fmt.Errorf("fuzz escrow: budget above maximum %.0f HMC", fuzzescrow.MaxCampaignBudgetHMC)
	}
	total := HMCToUnits(budgetHMC)
	if total == 0 {
		return nil, errors.New("fuzz escrow: budget rounds to zero units")
	}
	// Prefer FeeEraTipHeight so desktop/follower nodes with empty local blocks still
	// charge Economics v2 order fees once the network tip has crossed activation.
	tipH := s.FeeEraTipHeight(ctx)
	var fee OrderFeeV2
	if EconomicsV2ActiveForIndex(tipH + 1) {
		fee, total = OrderFeeV2FromPrice(tipH, total, asset)
	} else if asset != FeeAssetHMC {
		return nil, errors.New("chain: fee_asset SUP requires Economics v2")
	}
	var split fuzzescrow.SplitUnits
	switch escrowSplit {
	case fuzzescrow.EscrowSplit5050:
		split, err = fuzzescrow.ComputeHuntSplitUnits(total, budgetRuns)
	case fuzzescrow.EscrowSplit4060:
		split, err = fuzzescrow.ComputeSplitUnitsShare(total, budgetRuns, fuzzescrow.DeepRunsPoolShare)
	default:
		escrowSplit = fuzzescrow.EscrowSplit2080
		split, err = fuzzescrow.ComputeSplitUnits(total, budgetRuns)
	}
	if err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM fuzz_campaign_escrow WHERE campaign_id=?`, campaignID).Scan(&exists); err == nil {
		return nil, fmt.Errorf("chain: fuzz escrow already exists for %s", campaignID)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	debitUnits := split.TotalUnits + fee.HMCUnits()
	// Tenant prepaid draws HMC from DevFee custody. A self-funded open draws
	// the covering long account when that account alone can pay, otherwise
	// the primary wallet. Long and short stay distinct accounts.
	debitAddr := ""
	debitWallet := payerAddr == ""
	if payerAddr != "" {
		if asset != FeeAssetHMC {
			return nil, errors.New("chain: tenant prepaid escrow requires HMC fee_asset")
		}
		debitAddr = DevFeeAddress
	} else {
		var err error
		debitAddr, err = s.selectSelfFundedEscrowDebit(ctx, debitUnits)
		if err != nil {
			return nil, err
		}
	}
	body := FuzzEscrowOpenBody{
		CampaignID:       campaignID,
		PayerAddress:     payerAddr,
		DebitAddress:     debitAddr,
		DebitUnits:       debitUnits,
		DebitWallet:      debitWallet,
		BudgetUnits:      split.TotalUnits,
		RunsPoolUnits:    split.RunsPoolUnits,
		BountyPoolUnits:  split.BountyPoolUnits,
		BudgetRuns:       budgetRuns,
		PerRunUnits:      split.PerRunUnits,
		EscrowSplit:      escrowSplit,
		FeeAsset:         fee.Asset,
		FeeBurnUnits:     fee.BurnUnits,
		FeePlatformUnits: fee.PlatformUnits,
		FeeSUPUnits:      fee.SUPUnits,
		CreatedAt:        time.Now().Unix(),
	}
	if _, err := s.applyFuzzEscrowOpenTx(ctx, tx, body, true); err != nil {
		return nil, err
	}
	// Above the economy height the same body rides in the next block. This node already
	// booked it; the block apply is idempotent here and is what a witness replays.
	if EconomyInBlockActiveForIndex(tipH + 1) {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		bt := BlockTx{Kind: BlockTxFuzzEscrowOpen, Body: raw}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO economy_pool (tx_hash, kind, body_json, from_address, received_at, status, reject_code)
			 VALUES (?,?,?,?,?, 'pending', '') ON CONFLICT(tx_hash) DO NOTHING`,
			bt.HashHex(), BlockTxFuzzEscrowOpen, string(raw), debitAddr, body.CreatedAt); err != nil {
			return nil, err
		}
	}
	if err := s.checkEconomicInvariants(ctx, tx); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetFuzzEscrow(ctx, campaignID)
}

// fuzzEscrowRefundAddr picks tenant prepaid payer or primary wallet for refunds.
func (s *Service) fuzzEscrowRefundAddr(ctx context.Context, tx *sql.Tx, campaignID string) (string, bool, error) {
	var payer, debit string
	err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(payer_address,''), COALESCE(debit_address,'') FROM fuzz_campaign_escrow WHERE campaign_id=?`, campaignID).Scan(&payer, &debit)
	if err != nil {
		return "", false, err
	}
	payer = OrdersPrepaidNormalizeAddr(payer)
	if payer != "" {
		return payer, true, nil
	}
	if debit = strings.TrimSpace(debit); debit != "" {
		return debit, false, nil
	}
	var walletAddr string
	if err := tx.QueryRowContext(ctx, `SELECT address FROM wallet WHERE id=1`).Scan(&walletAddr); err != nil {
		return "", false, err
	}
	return strings.TrimSpace(walletAddr), false, nil
}

func (s *Service) creditFuzzEscrowRefund(ctx context.Context, tx *sql.Tx, campaignID string, units uint64) error {
	if units == 0 {
		return nil
	}
	addr, tenant, err := s.fuzzEscrowRefundAddr(ctx, tx, campaignID)
	if err != nil {
		return err
	}
	if tenant {
		// Restore customer prepaid claim and the DevFee custody that backed it.
		if err := s.creditOrdersPrepaidTx(ctx, tx, addr, units); err != nil {
			return err
		}
		// Accounts-only: when primary wallet == DevFee, creditUnits would also bump
		// wallet — open never debited wallet on the tenant path, so that skews dual-ledger.
		return s.creditAccountsOnly(ctx, tx, DevFeeAddress, units)
	}
	return s.creditUnits(ctx, tx, addr, units)
}

// debitFuzzEscrowRefund is the inverse of creditFuzzEscrowRefund: it takes the
// re-lock back from the party that received the finalize refund.
func (s *Service) debitFuzzEscrowRefund(ctx context.Context, tx *sql.Tx, campaignID string, units uint64) error {
	if units == 0 {
		return nil
	}
	addr, tenant, err := s.fuzzEscrowRefundAddr(ctx, tx, campaignID)
	if err != nil {
		return err
	}
	if tenant {
		if err := s.debitOrdersPrepaidAvailableTx(ctx, tx, addr, units); err != nil {
			return err
		}
		return s.debitAccountsOnly(ctx, tx, DevFeeAddress, units)
	}
	var walletAddr string
	var bal uint64
	werr := tx.QueryRowContext(ctx, `SELECT address, balance_units FROM wallet WHERE id=1`).Scan(&walletAddr, &bal)
	if werr != nil && !errors.Is(werr, sql.ErrNoRows) {
		return werr
	}
	// The primary wallet is only the hub mirror of the short account. A long
	// debit must not move that row, or reopen would spend the short balance
	// after the close refunded the distinct long account.
	if werr == nil && strings.TrimSpace(walletAddr) == addr {
		if bal < units {
			return ErrFuzzInsufficientBalance
		}
		res, err := tx.ExecContext(ctx,
			`UPDATE wallet SET balance_units = balance_units - ?, balance_hmc = (balance_units - ?) / ? WHERE id=1 AND balance_units >= ?`,
			units, units, float64(UnitsPerHMC), units)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrFuzzInsufficientBalance
		}
	}
	return s.debitAccountsOnly(ctx, tx, addr, units)
}

// debitAccountsOnly debits the accounts row without touching the primary wallet ledger.
func (s *Service) debitAccountsOnly(ctx context.Context, tx *sql.Tx, addr string, units uint64) error {
	addr = strings.TrimSpace(addr)
	if addr == "" || units == 0 {
		return nil
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE accounts SET balance_units = balance_units - ?, updated_at = strftime('%s','now')
		 WHERE address = ? AND balance_units >= ?`,
		units, addr, units)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		return ErrFuzzInsufficientBalance
	}
	return nil
}

// creditAccountsOnly credits the accounts row without syncing the primary wallet ledger.
func (s *Service) creditAccountsOnly(ctx context.Context, tx *sql.Tx, addr string, units uint64) error {
	addr = strings.TrimSpace(addr)
	if addr == "" || units == 0 {
		return nil
	}
	if !FitsSQLiteBindUint64(units) {
		return fmt.Errorf("chain: credit units out of supported range (%d)", units)
	}
	var cur uint64
	err := tx.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address=?`, addr).Scan(&cur)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil && cur > math.MaxUint64-units {
		return fmt.Errorf("chain: balance overflow crediting %d to %s", units, addr)
	}
	_, err = tx.ExecContext(ctx,
		`INSERT INTO accounts (address, balance_units, next_nonce, updated_at) VALUES (?, ?, 0, strftime('%s','now'))
		 ON CONFLICT(address) DO UPDATE SET balance_units=accounts.balance_units + excluded.balance_units, updated_at=excluded.updated_at`,
		addr, units)
	return err
}

func (s *Service) creditUnits(ctx context.Context, tx *sql.Tx, addr string, units uint64) error {
	addr = strings.TrimSpace(addr)
	if addr == "" || units == 0 {
		return nil
	}
	if !FitsSQLiteBindUint64(units) {
		return fmt.Errorf("chain: credit units out of supported range (%d)", units)
	}
	var cur uint64
	err := tx.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address=?`, addr).Scan(&cur)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil && cur > math.MaxUint64-units {
		return fmt.Errorf("chain: balance overflow crediting %d to %s", units, addr)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO accounts (address, balance_units, next_nonce, updated_at) VALUES (?, ?, 0, strftime('%s','now'))
		 ON CONFLICT(address) DO UPDATE SET balance_units=accounts.balance_units + excluded.balance_units, updated_at=excluded.updated_at`,
		addr, units); err != nil {
		return err
	}
	var walletAddr string
	if err := tx.QueryRowContext(ctx, `SELECT address FROM wallet WHERE id=1`).Scan(&walletAddr); err != nil {
		return err
	}
	if addr == strings.TrimSpace(walletAddr) {
		_, werr := tx.ExecContext(ctx,
			`UPDATE wallet SET balance_units = balance_units + ?, balance_hmc = (balance_units + ?) / ? WHERE id=1`,
			units, units, float64(UnitsPerHMC))
		return werr
	}
	return nil
}

// PayFuzzRun pays one run slice from the 20% pool to miner_address.
func (s *Service) PayFuzzRun(ctx context.Context, campaignID, minerAddress string) (*FuzzEscrowRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	campaignID = strings.TrimSpace(campaignID)
	minerAddress = strings.TrimSpace(minerAddress)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.payFuzzRunTx(ctx, tx, campaignID, minerAddress); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.getFuzzEscrowUnlocked(ctx, campaignID)
}

// PayFuzzBounty pays the 80% pool to the first qualifying finder (minus 5% platform fee).
func (s *Service) PayFuzzBounty(ctx context.Context, campaignID, minerAddress, severity string) (*FuzzEscrowRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	campaignID = strings.TrimSpace(campaignID)
	minerAddress = strings.TrimSpace(minerAddress)
	severity = strings.TrimSpace(strings.ToLower(severity))
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.payFuzzBountyTx(ctx, tx, campaignID, minerAddress, severity); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.getFuzzEscrowUnlocked(ctx, campaignID)
}

// PayFuzzCrashBonus pays a one-shot unique-crash micro-bonus from the bounty pool.
func (s *Service) PayFuzzCrashBonus(ctx context.Context, campaignID, minerAddress string) (*FuzzEscrowRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	campaignID = strings.TrimSpace(campaignID)
	minerAddress = strings.TrimSpace(minerAddress)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.payFuzzCrashBonusTx(ctx, tx, campaignID, minerAddress); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.getFuzzEscrowUnlocked(ctx, campaignID)
}

// CancelFuzzEscrow refunds all unpaid escrow slices to the operator wallet and closes.
func (s *Service) CancelFuzzEscrow(ctx context.Context, campaignID string) (*FuzzEscrowRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	campaignID = strings.TrimSpace(campaignID)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	row, err := s.lockFuzzEscrowTx(ctx, tx, campaignID)
	if err != nil {
		return nil, err
	}
	if row.status == "closed" {
		return s.GetFuzzEscrow(ctx, campaignID)
	}
	// Align with finalizeFuzzEscrowTx: Hunt high pays a slice; unused bounty must refund on cancel too.
	runsRefund := row.runsPoolUnits - row.runsPaidUnits
	// Net of what an earlier finalize already refunded (a reopen for settle drain re-locks runs
	// only): without it a second finalize refunded the bounty pool again — HMC from nothing.
	bountyRefund := row.bountyLeftUnits()
	refund := runsRefund + bountyRefund
	if EconomyInBlockActiveForIndex(s.FeeEraTipHeight(ctx) + 1) {
		if err := s.queueFuzzEscrowCloseTx(ctx, tx, campaignID, runsRefund, bountyRefund, false); err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		out, err := s.GetFuzzEscrow(ctx, campaignID)
		if err != nil {
			return nil, err
		}
		// The row stays open until the block credits. Callers still see a closed refund.
		out.Status = "closed"
		out.RefundPath = "already_closed"
		out.RefundableHMC = 0
		out.RefundedBountyHMC = UnitsToHMC(bountyRefund)
		out.RefundedRunsHMC = UnitsToHMC(runsRefund)
		return out, nil
	}
	if err := s.creditFuzzEscrowRefund(ctx, tx, campaignID, refund); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE fuzz_campaign_escrow SET status='closed', refunded_bounty_units=refunded_bounty_units+? WHERE campaign_id=?`,
		bountyRefund, campaignID); err != nil {
		return nil, err
	}
	if err := s.checkEconomicInvariants(ctx, tx); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	out, err := s.GetFuzzEscrow(ctx, campaignID)
	if err != nil {
		return nil, err
	}
	out.RefundedBountyHMC = UnitsToHMC(bountyRefund)
	out.RefundedRunsHMC = UnitsToHMC(runsRefund)
	return out, nil
}

// ReopenFuzzEscrowForSettleDrain re-locks the unpaid run pool after a premature
// finalize left coordinator outbox rows unpaid (closed escrow + pending runs).
// Debits the same party the finalize refunded (tenant prepaid, or the stored
// self-funded debit account) for (runs_pool - runs_paid) and sets status=open so pull can PayFuzzRun
// + ACK. Bounty stays closed/refunded (not re-locked).
func (s *Service) ReopenFuzzEscrowForSettleDrain(ctx context.Context, campaignID string) (*FuzzEscrowRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	campaignID = strings.TrimSpace(campaignID)
	if campaignID == "" {
		return nil, fmt.Errorf("chain: campaign_id required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	row, err := s.lockFuzzEscrowTx(ctx, tx, campaignID)
	if err != nil {
		return nil, err
	}
	if row.status != "closed" {
		return nil, fmt.Errorf("chain: reopen settle drain requires closed escrow (have %q)", row.status)
	}
	need := uint64(0)
	if row.runsPoolUnits > row.runsPaidUnits {
		need = row.runsPoolUnits - row.runsPaidUnits
	}
	if need == 0 {
		return nil, fmt.Errorf("chain: no unpaid run pool to re-lock")
	}
	if EconomyInBlockActiveForIndex(s.FeeEraTipHeight(ctx) + 1) {
		if err := s.queueFuzzEscrowReopenTx(ctx, tx, campaignID, need); err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		out, err := s.getFuzzEscrowUnlocked(ctx, campaignID)
		if err != nil {
			return nil, err
		}
		out.Status = "open"
		out.RefundPath = "finalize_or_cancel_refunds_unused_runs_and_locked_bounty"
		return out, nil
	}
	// Re-lock from the same party the finalize refunded. Debiting the hub wallet
	// on a tenant escrow, then finalizing again, credited the customer prepaid
	// a second time out of the hub balance.
	if err := s.debitFuzzEscrowRefund(ctx, tx, campaignID, need); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE fuzz_campaign_escrow SET status='open' WHERE campaign_id=?`, campaignID); err != nil {
		return nil, err
	}
	if err := s.checkEconomicInvariants(ctx, tx); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.getFuzzEscrowUnlocked(ctx, campaignID)
}

// FinalizeFuzzEscrow refunds unused run-pool + bounty to the primary wallet and closes escrow.
// Previously only bounty was refunded, which stranded unpaid runs_pool funds after time/budget complete.
func (s *Service) FinalizeFuzzEscrow(ctx context.Context, campaignID string) (*FuzzEscrowRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	campaignID = strings.TrimSpace(campaignID)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	row, err := s.lockFuzzEscrowTx(ctx, tx, campaignID)
	if err != nil {
		return nil, err
	}
	if row.status == "closed" {
		return s.getFuzzEscrowUnlocked(ctx, campaignID)
	}
	runsRefund := row.runsPoolUnits - row.runsPaidUnits
	// Net of what an earlier finalize already refunded (a reopen for settle drain re-locks runs
	// only): without it a second finalize refunded the bounty pool again — HMC from nothing.
	bountyRefund := row.bountyLeftUnits()
	if EconomyInBlockActiveForIndex(s.FeeEraTipHeight(ctx) + 1) {
		if err := s.queueFuzzEscrowCloseTx(ctx, tx, campaignID, runsRefund, bountyRefund, false); err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		out, err := s.getFuzzEscrowUnlocked(ctx, campaignID)
		if err != nil {
			return nil, err
		}
		out.Status = "closed"
		out.RefundPath = "already_closed"
		out.RefundableHMC = 0
		out.RefundedBountyHMC = UnitsToHMC(bountyRefund)
		out.RefundedRunsHMC = UnitsToHMC(runsRefund)
		return out, nil
	}
	if err := s.finalizeFuzzEscrowTx(ctx, tx, campaignID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	out, err := s.getFuzzEscrowUnlocked(ctx, campaignID)
	if err != nil {
		return nil, err
	}
	out.RefundedBountyHMC = UnitsToHMC(bountyRefund)
	out.RefundedRunsHMC = UnitsToHMC(runsRefund)
	return out, nil
}

type fuzzEscrowDBRow struct {
	campaignID          string
	budgetUnits         uint64
	runsPoolUnits       uint64
	bountyPoolUnits     uint64
	runsPaidUnits       uint64
	bountyPaidUnits     uint64
	crashBonusPaidUnits uint64
	runsDone            int
	budgetRuns          int
	perRunUnits         uint64
	findingWinner       string
	status              string
	refundedBountyUnits uint64
	escrowSplit         string
	// feeAsset is set only when the escrow was priced under Economics v2 (the 10%
	// order fee was taken at open). Empty = v1 pricing (5% taken at bounty payout).
	feeAsset string
	// payerAddress is set for hub tenant prepaid escrows (rc20); empty = primary wallet.
	payerAddress string
	// debitAddress is the accounts address opened against (wallet or DevFee custody).
	debitAddress string
}

// orderFeeTakenAtOpen reports whether this escrow already paid the platform fee at open.
// Decided by the pricing recorded at open — never by the current tip: a v1 order
// settled after the fork keeps v1 terms.
func (r *fuzzEscrowDBRow) orderFeeTakenAtOpen() bool {
	return r != nil && strings.TrimSpace(r.feeAsset) != ""
}

// bountyLeftUnits is the bounty pool still held: pool − paid slice − crash bonus − already refunded.
func (r *fuzzEscrowDBRow) bountyLeftUnits() uint64 {
	used := r.bountyPaidUnits + r.crashBonusPaidUnits + r.refundedBountyUnits
	if r.bountyPoolUnits <= used {
		return 0
	}
	return r.bountyPoolUnits - used
}

func (s *Service) lockFuzzEscrowTx(ctx context.Context, tx *sql.Tx, campaignID string) (*fuzzEscrowDBRow, error) {
	return s.readFuzzEscrow(ctx, tx, campaignID)
}

func (s *Service) readFuzzEscrow(ctx context.Context, q queryRowContext, campaignID string) (*fuzzEscrowDBRow, error) {
	var r fuzzEscrowDBRow
	err := q.QueryRowContext(ctx,
		`SELECT campaign_id, budget_units, runs_pool_units, bounty_pool_units, runs_paid_units, bounty_paid_units,
		        COALESCE(crash_bonus_paid_units,0), runs_done, budget_runs, per_run_units, finding_winner, status,
		        COALESCE(refunded_bounty_units,0), COALESCE(escrow_split,'20_80'), COALESCE(fee_asset,''),
		        COALESCE(payer_address,''), COALESCE(debit_address,'')
		 FROM fuzz_campaign_escrow WHERE campaign_id=?`, campaignID).
		Scan(&r.campaignID, &r.budgetUnits, &r.runsPoolUnits, &r.bountyPoolUnits, &r.runsPaidUnits, &r.bountyPaidUnits,
			&r.crashBonusPaidUnits, &r.runsDone, &r.budgetRuns, &r.perRunUnits, &r.findingWinner, &r.status, &r.refundedBountyUnits, &r.escrowSplit, &r.feeAsset, &r.payerAddress, &r.debitAddress)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrFuzzEscrowNotFound
	}
	if err != nil {
		return nil, err
	}
	r.payerAddress = OrdersPrepaidNormalizeAddr(r.payerAddress)
	return &r, nil
}

func fuzzEscrowPublic(r *fuzzEscrowDBRow) *FuzzEscrowRow {
	if r == nil {
		return nil
	}
	runsPaid := UnitsToHMC(r.runsPaidUnits)
	bountyPaid := UnitsToHMC(r.bountyPaidUnits)
	crashBonus := UnitsToHMC(r.crashBonusPaidUnits)
	runsRemainingU := uint64(0)
	if r.runsPoolUnits > r.runsPaidUnits {
		runsRemainingU = r.runsPoolUnits - r.runsPaidUnits
	}
	lockedBountyU := uint64(0)
	spentBountyU := r.bountyPaidUnits + r.crashBonusPaidUnits
	if r.bountyPoolUnits > spentBountyU && r.status != "closed" {
		// Includes Hunt leftover after a partial high/medium bounty slice.
		lockedBountyU = r.bountyPoolUnits - spentBountyU
	}
	refundableU := runsRemainingU + lockedBountyU
	path := "none"
	switch r.status {
	case "open":
		path = "finalize_or_cancel_refunds_unused_runs_and_locked_bounty"
	case "bounty_paid":
		path = "finalize_or_cancel_refunds_unused_runs_and_leftover_bounty"
	case "closed":
		path = "already_closed"
		// Already returned to prepaid/wallet — do not advertise leftover as still refundable.
		refundableU = 0
		runsRemainingU = 0
	}
	return &FuzzEscrowRow{
		CampaignID:        r.campaignID,
		BudgetHMC:         UnitsToHMC(r.budgetUnits),
		RunsPoolHMC:       UnitsToHMC(r.runsPoolUnits),
		BountyPoolHMC:     UnitsToHMC(r.bountyPoolUnits),
		RunsPaidHMC:       runsPaid,
		BountyPaidHMC:     bountyPaid,
		CrashBonusPaidHMC: crashBonus,
		RunsDone:          r.runsDone,
		BudgetRuns:        r.budgetRuns,
		FindingWinner:     r.findingWinner,
		Status:            r.status,
		RefundedBountyHMC: UnitsToHMC(r.refundedBountyUnits),
		SpentRunsHMC:      runsPaid,
		LockedBountyHMC:   UnitsToHMC(lockedBountyU),
		RunsRemainingHMC:  UnitsToHMC(runsRemainingU),
		RefundableHMC:     UnitsToHMC(refundableU),
		RefundPath:        path,
		PayerAddress:      r.payerAddress,
		FeeAsset:          strings.TrimSpace(r.feeAsset),
	}
}

// GetFuzzEscrow returns public escrow state for a campaign.
func (s *Service) GetFuzzEscrow(ctx context.Context, campaignID string) (*FuzzEscrowRow, error) {
	r, err := s.readFuzzEscrow(ctx, s.db, campaignID)
	if err != nil {
		return nil, err
	}
	return fuzzEscrowPublic(r), nil
}

// ErrFuzzEscrowStarted: the escrow already paid or refunded something, so it cannot be undone as
// if it never opened — callers fall back to CancelFuzzEscrow.
var ErrFuzzEscrowStarted = errors.New("chain: fuzz escrow already has payouts")

// RollbackUnstartedFuzzEscrow undoes an escrow that opened in the same request whose campaign
// create then failed (readback, harness publish, pool sync): the escrow and the whole Economics v2
// fee go back to the payer — the platform leg is taken back and the burn is reversed — and the
// escrow row is removed. CancelFuzzEscrow keeps the fee (a customer cancel); for our own failed
// create the customer must not pay it (audit: v2 fee lost on campaign-create rollback).
func (s *Service) RollbackUnstartedFuzzEscrow(ctx context.Context, campaignID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	campaignID = strings.TrimSpace(campaignID)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var status string
	var runsPaid, bountyPaid, crashPaid, refunded uint64
	err = tx.QueryRowContext(ctx, `SELECT status, runs_paid_units, bounty_paid_units,
	        COALESCE(crash_bonus_paid_units,0), COALESCE(refunded_bounty_units,0)
	   FROM fuzz_campaign_escrow WHERE campaign_id=?`, campaignID).Scan(
		&status, &runsPaid, &bountyPaid, &crashPaid, &refunded)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if status != "open" || runsPaid != 0 || bountyPaid != 0 || crashPaid != 0 || refunded != 0 {
		return ErrFuzzEscrowStarted
	}
	var receipted int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='fuzz_escrow_open_receipts'`).Scan(&receipted); err != nil {
		return err
	}
	if receipted == 1 {
		var accepted int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_escrow_open_receipts WHERE campaign_id=? AND outcome='accepted'`, campaignID).Scan(&accepted); err != nil {
			return err
		}
		if accepted != 0 {
			return ErrFuzzEscrowStarted
		}
	}
	// Above the height the open may already be in a block (both nodes debited). Crediting
	// here would move DevFee, burn, and prepaid between blocks. Leave the pending open so
	// a witness still applies it, and enqueue the undo: open sorts before close, and the
	// credit runs inside that close on every node. A second enqueue is the same tx hash.
	if EconomyInBlockActiveForIndex(s.FeeEraTipHeight(ctx) + 1) {
		row, err := s.lockFuzzEscrowTx(ctx, tx, campaignID)
		if err != nil {
			return err
		}
		runsRefund := uint64(0)
		if row.runsPoolUnits > row.runsPaidUnits {
			runsRefund = row.runsPoolUnits - row.runsPaidUnits
		}
		if err := s.queueFuzzEscrowCloseTx(ctx, tx, campaignID, runsRefund, row.bountyLeftUnits(), true); err != nil {
			return err
		}
		return tx.Commit()
	}
	// Drop a still-pending open so the next block cannot re-apply it after this refund.
	// An open already in a block must not move balances on this node alone.
	if err := s.detachPendingFuzzEscrowOpen(ctx, tx, campaignID); err != nil {
		return err
	}
	if err := s.undoUnstartedFuzzEscrowTx(ctx, tx, campaignID); err != nil {
		return err
	}
	return tx.Commit()
}

// undoUnstartedFuzzEscrowTx reverses an open that never paid: escrow, platform fee, and
// burn go back to the payer and the row is removed. Caller holds the chain lock and the
// transaction. A second call sees no row and does not pay again.
func (s *Service) undoUnstartedFuzzEscrowTx(ctx context.Context, tx *sql.Tx, campaignID string) error {
	var status, feeAsset, payerAddr, debitAddr string
	var budget, runsPaid, bountyPaid, crashPaid, refunded, feeBurn, feePlatform, feeSUP uint64
	err := tx.QueryRowContext(ctx, `SELECT status, budget_units, runs_paid_units, bounty_paid_units,
	        COALESCE(crash_bonus_paid_units,0), COALESCE(refunded_bounty_units,0),
	        COALESCE(fee_asset,''), COALESCE(fee_burn_units,0), COALESCE(fee_platform_units,0), COALESCE(fee_sup_units,0),
	        COALESCE(payer_address,''), COALESCE(debit_address,'')
	   FROM fuzz_campaign_escrow WHERE campaign_id=?`, campaignID).Scan(
		&status, &budget, &runsPaid, &bountyPaid, &crashPaid, &refunded, &feeAsset, &feeBurn, &feePlatform, &feeSUP, &payerAddr, &debitAddr)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrFuzzEscrowNotFound
	}
	if err != nil {
		return err
	}
	if status != "open" || runsPaid != 0 || bountyPaid != 0 || crashPaid != 0 || refunded != 0 {
		return ErrFuzzEscrowStarted
	}
	payerAddr = OrdersPrepaidNormalizeAddr(payerAddr)
	debitAddr = strings.TrimSpace(debitAddr)
	var walletAddr string
	if err := tx.QueryRowContext(ctx, `SELECT address FROM wallet WHERE id=1`).Scan(&walletAddr); err != nil {
		return err
	}
	walletAddr = strings.TrimSpace(walletAddr)
	// SUP was burned from the open's debit address. A witness wallet is not that address.
	if debitAddr == "" {
		debitAddr = walletAddr
	}
	refund := budget
	switch feeAsset {
	case FeeAssetHMC:
		if feePlatform > 0 {
			var dev uint64
			if err := tx.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address=?`, DevFeeAddress).Scan(&dev); err != nil || dev < feePlatform {
				return fmt.Errorf("chain: cannot take back platform fee for %s (dev balance)", campaignID)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE accounts SET balance_units=balance_units-?, updated_at=strftime('%s','now') WHERE address=?`, feePlatform, DevFeeAddress); err != nil {
				return err
			}
			if payerAddr == "" && DevFeeAddress == walletAddr {
				if _, err := tx.ExecContext(ctx, `UPDATE wallet SET balance_units=balance_units-?, balance_hmc=(balance_units-?)/? WHERE id=1`, feePlatform, feePlatform, float64(UnitsPerHMC)); err != nil {
					return err
				}
			}
			refund += feePlatform
		}
		if feeBurn > 0 {
			mintedUnits, burnedUnits, err := s.econTotalsUnits(ctx, tx)
			if err != nil {
				return err
			}
			if burnedUnits < feeBurn {
				return fmt.Errorf("chain: burn counter below campaign burn for %s", campaignID)
			}
			if err := s.upsertMetaUint(ctx, tx, metaTotalBurnedUnits, burnedUnits-feeBurn); err != nil {
				return err
			}
			if err := s.upsertMetaFloat(ctx, tx, metaTotalBurnedHMC, UnitsToHMC(burnedUnits-feeBurn)); err != nil {
				return err
			}
			if err := s.upsertMetaFloat(ctx, tx, metaTotalMintedHMC, UnitsToHMC(mintedUnits)); err != nil {
				return err
			}
			refund += feeBurn
		}
	case FeeAssetSUP:
		if feeSUP > 0 {
			burned, err := s.metaUint(ctx, tx, metaSUPTotalBurnedUnits, 0)
			if err != nil {
				return err
			}
			if burned < feeSUP {
				return fmt.Errorf("chain: SUP burn counter below campaign fee for %s", campaignID)
			}
			if err := s.upsertMetaUint(ctx, tx, metaSUPTotalBurnedUnits, burned-feeSUP); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE accounts SET balance_sup_units=COALESCE(balance_sup_units,0)+?, updated_at=strftime('%s','now') WHERE address=?`, feeSUP, debitAddr); err != nil {
				return err
			}
			// Keep the record (renamed, status reverted) so the same campaign id can pay a fee again.
			// rowid is unique per history row; a wall-clock second is not, so two rollbacks
			// in the same second used to abort the refund and strand the escrow.
			res, err := tx.ExecContext(ctx, `UPDATE sup_tx_history SET status='reverted', tx_hash=tx_hash||':reverted:'||rowid WHERE tx_hash=?`,
				supFeeRefKey(SUPFeeProductHMCOrder, debitAddr, "campaign:"+campaignID))
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n == 0 {
				return fmt.Errorf("chain: sup fee ref missing for %s", campaignID)
			}
		}
	}
	if err := s.creditFuzzEscrowRefund(ctx, tx, campaignID, refund); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM fuzz_campaign_escrow WHERE campaign_id=?`, campaignID); err != nil {
		return err
	}
	return s.checkEconomicInvariants(ctx, tx)
}
