package chain

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// FuzzEscrowOpenBody is the committed campaign-open. The hub books it immediately so the
// campaign can start, and puts the same body in the next block. A witness that does not
// have the row yet applies the debit and the insert. A node that already booked it skips.
type FuzzEscrowOpenBody struct {
	CampaignID       string `json:"campaign_id"`
	PayerAddress     string `json:"payer_address"`
	DebitAddress     string `json:"debit_address"`
	DebitUnits       uint64 `json:"debit_units"`
	DebitWallet      bool   `json:"debit_wallet"`
	BudgetUnits      uint64 `json:"budget_units"`
	RunsPoolUnits    uint64 `json:"runs_pool_units"`
	BountyPoolUnits  uint64 `json:"bounty_pool_units"`
	BudgetRuns       int    `json:"budget_runs"`
	PerRunUnits      uint64 `json:"per_run_units"`
	EscrowSplit      string `json:"escrow_split"`
	FeeAsset         string `json:"fee_asset"`
	FeeBurnUnits     uint64 `json:"fee_burn_units"`
	FeePlatformUnits uint64 `json:"fee_platform_units"`
	FeeSUPUnits      uint64 `json:"fee_sup_units"`
	CreatedAt        int64  `json:"created_at"`
}

// errFuzzEscrowOpenAmount is a soft reject: the committed body does not fund the
// escrow it books. It must not fail the block.
var errFuzzEscrowOpenAmount = errors.New("chain: fuzz escrow open amount mismatch")

// errFuzzEscrowOpenFeeAsset is a soft reject for a fee asset the opener never prices.
var errFuzzEscrowOpenFeeAsset = errors.New("chain: fuzz escrow open fee asset")

// errFuzzEscrowOpenIncomplete is a soft reject: a committed open missing the
// fields the applier needs must not fail the block.
var errFuzzEscrowOpenIncomplete = errors.New("chain: fuzz escrow open body is incomplete")

// applyFuzzEscrowOpenV1 is the block applier. requirePrepaid is false: a witness has no
// tenant prepaid ledger, and the HMC itself moves on DebitAddress.
func (s *Service) applyFuzzEscrowOpenV1(ctx context.Context, tx *sql.Tx, body FuzzEscrowOpenBody) (bool, string, error) {
	already, err := s.applyFuzzEscrowOpenTx(ctx, tx, body, false)
	if err != nil {
		switch {
		case errors.Is(err, ErrFuzzInsufficientBalance), errors.Is(err, ErrFuzzWalletMissing):
			return false, "insufficient_balance", nil
		case errors.Is(err, errFuzzEscrowOpenAmount):
			return false, "amount_mismatch", nil
		case errors.Is(err, errFuzzEscrowOpenFeeAsset):
			return false, "invalid_fee_asset", nil
		case errors.Is(err, errFuzzEscrowOpenIncomplete):
			return false, "malformed_body", nil
		case errors.Is(err, ErrSUPFeeInsufficent):
			return false, "insufficient_sup_fee", nil
		}
		return false, "", err
	}
	if already {
		return false, "idempotent_replay", nil
	}
	return true, "", nil
}

// fuzzEscrowOpenAmountOK reports whether a committed open funds exactly the escrow
// it inserts. The tx-set root proves the body was committed, not that its numbers
// add up. A legitimately priced open always passes.
func fuzzEscrowOpenAmountOK(body FuzzEscrowOpenBody) error {
	if body.RunsPoolUnits > ^uint64(0)-body.BountyPoolUnits || body.RunsPoolUnits+body.BountyPoolUnits != body.BudgetUnits {
		return errFuzzEscrowOpenAmount
	}
	if body.BudgetRuns < 1 {
		return errFuzzEscrowOpenAmount
	}
	// Tenant prepaid is backed by DevFee custody. A payer paired with any other
	// debit spends that account and later refunds the named payer.
	if OrdersPrepaidNormalizeAddr(body.PayerAddress) != "" && strings.TrimSpace(body.DebitAddress) != DevFeeAddress {
		return errFuzzEscrowOpenAmount
	}
	runs := uint64(body.BudgetRuns)
	if body.PerRunUnits != 0 && runs > ^uint64(0)/body.PerRunUnits {
		return errFuzzEscrowOpenAmount
	}
	if body.PerRunUnits*runs != body.RunsPoolUnits {
		return errFuzzEscrowOpenAmount
	}
	asset := strings.ToUpper(strings.TrimSpace(body.FeeAsset))
	var hmcFee uint64
	switch asset {
	case "":
		if body.FeeBurnUnits != 0 || body.FeePlatformUnits != 0 || body.FeeSUPUnits != 0 {
			return errFuzzEscrowOpenAmount
		}
	case FeeAssetHMC:
		if body.FeeSUPUnits != 0 || body.FeeBurnUnits > ^uint64(0)-body.FeePlatformUnits {
			return errFuzzEscrowOpenAmount
		}
		hmcFee = body.FeeBurnUnits + body.FeePlatformUnits
	case FeeAssetSUP:
		if body.FeeBurnUnits > ^uint64(0)-body.FeePlatformUnits {
			return errFuzzEscrowOpenAmount
		}
		legs := body.FeeBurnUnits + body.FeePlatformUnits
		if SUPFeeRateToHMCFee == 0 || legs > ^uint64(0)/SUPFeeRateToHMCFee || legs*SUPFeeRateToHMCFee != body.FeeSUPUnits {
			return errFuzzEscrowOpenAmount
		}
	default:
		return errFuzzEscrowOpenFeeAsset
	}
	if hmcFee > ^uint64(0)-body.BudgetUnits || body.BudgetUnits+hmcFee != body.DebitUnits {
		return errFuzzEscrowOpenAmount
	}
	return nil
}

// applyFuzzEscrowOpenTx books one open. already=true means the row was committed before
// this call (the hub's own block replaying its enqueue) and nothing was debited again.
// requirePrepaid makes a missing tenant prepaid balance a hard failure; the block path
// skips that hub-local ledger and still debits DebitAddress.
func (s *Service) applyFuzzEscrowOpenTx(ctx context.Context, tx *sql.Tx, body FuzzEscrowOpenBody, requirePrepaid bool) (bool, error) {
	if body.CampaignID == "" || body.DebitAddress == "" || body.DebitUnits == 0 || body.BudgetUnits == 0 || body.BudgetRuns < 1 {
		return false, errFuzzEscrowOpenIncomplete
	}
	// Same gate on the hub's immediate book and on a witness replay. An open that
	// is already applied still has to satisfy it, so a bad body cannot hide behind
	// a pre-existing row.
	if err := fuzzEscrowOpenAmountOK(body); err != nil {
		return false, err
	}
	var exists int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM fuzz_campaign_escrow WHERE campaign_id=?`, body.CampaignID).Scan(&exists)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	// A SUP fee is burned after the HMC debit. Short SUP must reject before any
	// balance move, or the error fails the whole block (same as order create).
	if strings.EqualFold(strings.TrimSpace(body.FeeAsset), FeeAssetSUP) && body.FeeSUPUnits > 0 {
		var supBal uint64
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(balance_sup_units,0) FROM accounts WHERE address=?`, body.DebitAddress).Scan(&supBal)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && supBal < body.FeeSUPUnits) {
			return false, ErrSUPFeeInsufficent
		}
		if err != nil {
			return false, err
		}
	}
	if body.PayerAddress != "" {
		// Local prepaid ledger key only. Long HMC-+64 and short HMC-+16 stay
		// distinct on-chain accounts; this collapse is the hub prepaid row.
		prepaidKey := OrdersPrepaidNormalizeAddr(body.PayerAddress)
		if requirePrepaid {
			var balance uint64
			err := tx.QueryRowContext(ctx, `SELECT COALESCE(balance_units,0) FROM orders_prepaid WHERE address=?`, prepaidKey).Scan(&balance)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return false, err
			}
			reserved, err := s.reservedOrdersPrepaidUnitsTx(ctx, tx, prepaidKey)
			if err != nil {
				return false, err
			}
			if reserved > balance || balance-reserved < body.DebitUnits {
				return false, ErrFuzzInsufficientBalance
			}
		}
		res, err := tx.ExecContext(ctx,
			`UPDATE orders_prepaid SET balance_units = balance_units - ?, updated_at = ?
			 WHERE address = ? AND balance_units >= ?`,
			body.DebitUnits, body.CreatedAt, prepaidKey, body.DebitUnits)
		if err != nil {
			return false, err
		}
		n, _ := res.RowsAffected()
		if n != 1 && requirePrepaid {
			return false, ErrFuzzInsufficientBalance
		}
	}
	var accountUnits uint64
	err = tx.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address = ?`, body.DebitAddress).Scan(&accountUnits)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && accountUnits < body.DebitUnits) {
		return false, ErrFuzzInsufficientBalance
	}
	if err != nil {
		return false, err
	}
	if body.DebitWallet {
		var walletAddr string
		var balUnits uint64
		werr := tx.QueryRowContext(ctx, `SELECT address, balance_units FROM wallet WHERE id=1`).Scan(&walletAddr, &balUnits)
		if werr != nil && !errors.Is(werr, sql.ErrNoRows) {
			return false, werr
		}
		// Debit accounts[DebitAddress] below on every node. The primary wallet is only
		// the hub's mirror of that address; a witness wallet must not block the debit.
		if werr == nil && strings.TrimSpace(walletAddr) == body.DebitAddress {
			if balUnits < body.DebitUnits {
				return false, ErrFuzzInsufficientBalance
			}
			if _, err := tx.ExecContext(ctx,
				`UPDATE wallet SET balance_units = balance_units - ?, balance_hmc = (balance_units - ?) / ? WHERE id=1`,
				body.DebitUnits, body.DebitUnits, float64(UnitsPerHMC)); err != nil {
				return false, err
			}
		}
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE accounts SET balance_units = balance_units - ?, updated_at = ? WHERE address = ?`,
		body.DebitUnits, body.CreatedAt, body.DebitAddress); err != nil {
		return false, err
	}
	if body.FeeAsset != "" {
		fee := OrderFeeV2{
			Asset:         body.FeeAsset,
			BurnUnits:     body.FeeBurnUnits,
			PlatformUnits: body.FeePlatformUnits,
			SUPUnits:      body.FeeSUPUnits,
		}
		if _, err := s.applyOrderFeeV2Tx(ctx, tx, body.DebitAddress, fee, "campaign:"+body.CampaignID); err != nil {
			return false, err
		}
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO fuzz_campaign_escrow
		 (campaign_id, budget_units, runs_pool_units, bounty_pool_units, runs_paid_units, bounty_paid_units,
		  runs_done, budget_runs, per_run_units, finding_winner, status, created_at, escrow_split,
		  fee_asset, fee_burn_units, fee_platform_units, fee_sup_units, payer_address, debit_address)
		 VALUES (?, ?, ?, ?, 0, 0, 0, ?, ?, '', 'open', ?, ?, ?, ?, ?, ?, ?, ?)`,
		body.CampaignID, body.BudgetUnits, body.RunsPoolUnits, body.BountyPoolUnits,
		body.BudgetRuns, body.PerRunUnits, body.CreatedAt, body.EscrowSplit,
		body.FeeAsset, body.FeeBurnUnits, body.FeePlatformUnits, body.FeeSUPUnits, body.PayerAddress, body.DebitAddress); err != nil {
		return false, err
	}
	return false, nil
}
