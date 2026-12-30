package chain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"hackme/api/escrowv2"
	"hackme/internal/fuzzescrow"
)

// EscrowOpenV2RequiredForNextBlock reports whether a new open must use the v2
// pending path. Legacy OpenFuzzEscrow stays available only below that height.
func (s *Service) EscrowOpenV2RequiredForNextBlock(ctx context.Context) bool {
	if s == nil || !EscrowOpenV2ActivationConfigured() {
		return false
	}
	tip, _, err := s.Tip(ctx)
	if err != nil {
		// A configured height with an unreadable tip must not fall back to legacy prebook.
		return true
	}
	next := tip + 1
	return EscrowOpenV2ActiveForIndex(next) && EconomyInBlockActiveForIndex(next)
}

// WalletAddress returns the primary wallet address used as a self-funded debit.
func (s *Service) WalletAddress(ctx context.Context) (string, error) {
	var addr string
	err := s.db.QueryRowContext(ctx, `SELECT address FROM wallet WHERE id=1`).Scan(&addr)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrFuzzWalletMissing
	}
	return strings.TrimSpace(addr), err
}

// BuildEscrowOpenV2FromPrice prices a Dig/Hunt customer budget into a canonical
// v2 open. Tenant opens debit DevFee custody and name the prepaid payer.
// Self-funded opens debit the covering long account when that account alone
// can pay, otherwise the primary wallet, and leave payer empty.
func (s *Service) BuildEscrowOpenV2FromPrice(ctx context.Context, campaignID, payerAddr string, budgetHMC float64, budgetRuns int, escrowSplit, feeAsset string) (escrowv2.Body, string, error) {
	var body escrowv2.Body
	asset, err := NormalizeFeeAsset(feeAsset)
	if err != nil {
		return body, "", err
	}
	if err := s.checkFeeAssetAllowed(asset); err != nil {
		return body, "", err
	}
	campaignID = strings.TrimSpace(campaignID)
	payerAddr = OrdersPrepaidNormalizeAddr(payerAddr)
	minBudget := fuzzescrow.MinCampaignBudgetHMC
	switch escrowSplit {
	case fuzzescrow.EscrowSplit5050:
		minBudget = fuzzescrow.HuntMinLiteBudgetHMC
	case fuzzescrow.EscrowSplit4060:
		minBudget = fuzzescrow.MinDeepCampaignBudgetHMC
	}
	if budgetHMC < minBudget {
		return body, "", fmt.Errorf("fuzz escrow: budget below minimum %.2f HMC", minBudget)
	}
	if budgetHMC > fuzzescrow.MaxCampaignBudgetHMC {
		return body, "", fmt.Errorf("fuzz escrow: budget above maximum %.0f HMC", fuzzescrow.MaxCampaignBudgetHMC)
	}
	total := HMCToUnits(budgetHMC)
	if total == 0 {
		return body, "", errors.New("fuzz escrow: budget rounds to zero units")
	}
	tipH := s.FeeEraTipHeight(ctx)
	var fee OrderFeeV2
	if EconomicsV2ActiveForIndex(tipH + 1) {
		fee, total = OrderFeeV2FromPrice(tipH, total, asset)
	} else if asset != FeeAssetHMC {
		return body, "", errors.New("chain: fee_asset SUP requires Economics v2")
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
		return body, "", err
	}
	debitAddr := ""
	if payerAddr != "" {
		if asset != FeeAssetHMC {
			return body, "", errors.New("chain: tenant prepaid escrow requires HMC fee_asset")
		}
		debitAddr = DevFeeAddress
	} else {
		debitAddr, err = s.selectSelfFundedEscrowDebit(ctx, split.TotalUnits+fee.HMCUnits())
		if err != nil {
			return body, "", err
		}
	}
	body = escrowv2.Body{
		OperationID: campaignID,
		Open: escrowv2.Open{
			CampaignID:       campaignID,
			PayerAddress:     payerAddr,
			DebitAddress:     debitAddr,
			DebitUnits:       split.TotalUnits + fee.HMCUnits(),
			BudgetUnits:      split.TotalUnits,
			RunsPoolUnits:    split.RunsPoolUnits,
			BountyPoolUnits:  split.BountyPoolUnits,
			BudgetRuns:       uint64(budgetRuns),
			PerRunUnits:      split.PerRunUnits,
			EscrowSplit:      escrowSplit,
			FeeAsset:         asset,
			FeeBurnUnits:     fee.BurnUnits,
			FeePlatformUnits: fee.PlatformUnits,
			FeeSUPUnits:      fee.SUPUnits,
		},
	}
	if err := body.ValidateTerms(); err != nil {
		return body, "", err
	}
	if err := s.CheckEscrowOpenV2FeePolicy(ctx, body); err != nil {
		return body, "", err
	}
	owner := debitAddr
	if payerAddr != "" {
		owner = payerAddr
	}
	return body, owner, nil
}

// CheckEscrowOpenV2FeePolicy requires the body to match the live Economics v2
// order-fee schedule. HTTP admit must not book a client-chosen zero fee.
func (s *Service) CheckEscrowOpenV2FeePolicy(ctx context.Context, body escrowv2.Body) error {
	if s == nil {
		return errors.New("chain: escrow v2 fee policy unavailable")
	}
	tipH := s.FeeEraTipHeight(ctx)
	if !EconomicsV2ActiveForIndex(tipH + 1) {
		if body.Open.FeeBurnUnits != 0 || body.Open.FeePlatformUnits != 0 || body.Open.FeeSUPUnits != 0 || body.Open.DebitUnits != body.Open.BudgetUnits {
			return errors.New("chain: escrow v2 fee terms do not match the pre-v2 schedule")
		}
		return nil
	}
	asset, err := NormalizeFeeAsset(body.Open.FeeAsset)
	if err != nil {
		return err
	}
	if err := s.checkFeeAssetAllowed(asset); err != nil {
		return err
	}
	priceUnits := body.Open.BudgetUnits + body.Open.FeeBurnUnits + body.Open.FeePlatformUnits
	if asset == FeeAssetHMC && body.Open.DebitUnits != priceUnits {
		return errors.New("chain: escrow v2 debit does not match priced customer budget")
	}
	if asset == FeeAssetSUP && body.Open.DebitUnits != body.Open.BudgetUnits {
		return errors.New("chain: escrow v2 SUP debit does not match escrow budget")
	}
	fee, rem := OrderFeeV2FromPrice(tipH, priceUnits, asset)
	if rem != body.Open.BudgetUnits || fee.BurnUnits != body.Open.FeeBurnUnits || fee.PlatformUnits != body.Open.FeePlatformUnits || fee.SUPUnits != body.Open.FeeSUPUnits {
		return errors.New("chain: escrow v2 fee terms do not match the current order-fee schedule")
	}
	return nil
}

// EscrowPendingByCampaignV2 finds the local pending owner and operation for a campaign.
func (s *Service) EscrowPendingByCampaignV2(ctx context.Context, campaignID string) (owner, operationID, state string, err error) {
	campaignID = strings.TrimSpace(campaignID)
	if campaignID == "" {
		return "", "", "", sql.ErrNoRows
	}
	ready, err := s.escrowLocalTablesReady(ctx)
	if err != nil {
		return "", "", "", err
	}
	if !ready {
		return "", "", "", sql.ErrNoRows
	}
	var admission string
	err = s.db.QueryRowContext(ctx, `SELECT owner_address, operation_id, state FROM local_fuzz_escrow_pending_owners WHERE campaign_id=?`, campaignID).Scan(&owner, &operationID, &admission)
	if err != nil {
		return "", "", "", err
	}
	st, err := s.EscrowPendingStatusV2(ctx, owner, operationID)
	if err != nil {
		return "", "", "", err
	}
	return owner, operationID, st.State, nil
}

// CancelEscrowPendingByCampaignV2 releases an unqueued or queued reservation.
// Selected and included operations stay locked.
func (s *Service) CancelEscrowPendingByCampaignV2(ctx context.Context, campaignID string) error {
	owner, operationID, state, err := s.EscrowPendingByCampaignV2(ctx, campaignID)
	if err != nil {
		return err
	}
	switch state {
	case "unqueued", "queued":
		return s.CancelEscrowPendingV2(ctx, owner, operationID)
	default:
		return fmt.Errorf("chain: pending escrow %s is %s", operationID, state)
	}
}
