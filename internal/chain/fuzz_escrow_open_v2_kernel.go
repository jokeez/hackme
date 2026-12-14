package chain

// Inert forward-protocol kernel: no HTTP, pool, coordinator or block dispatcher
// calls this function. Do not register its kind before activation/recovery review.
// Historical v1 booking is deliberately untouched.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strings"
)

const escrowOpenV2Kind = "fuzz_escrow_open_v2"

type escrowOpenV2Body struct {
	OperationID string             `json:"operation_id"`
	Open        FuzzEscrowOpenBody `json:"open"`
}

type escrowOpenV2Result struct {
	Outcome    string
	BodyHash   string
	BlockIndex uint64
	Replay     bool
}

// applyFuzzEscrowOpenV2Kernel runs inside a caller-owned block transaction.
// Success is not committed until that transaction commits. A storage failure is
// a hard error; callers MUST abort the block, never interpret it as a rejection.
// The fingerprint is over the fixed typed body, not an unvalidated raw envelope.
func (s *Service) applyFuzzEscrowOpenV2Kernel(ctx context.Context, tx *sql.Tx, height uint64, blockTime int64, body escrowOpenV2Body) (out escrowOpenV2Result, err error) {
	if height == 0 || height > math.MaxInt64 || blockTime < 0 {
		return out, errors.New("chain: invalid escrow v2 block context")
	}
	if body.OperationID == "" || len(body.OperationID) > 128 || strings.TrimSpace(body.OperationID) != body.OperationID {
		out.Outcome = "malformed_operation_id"
		return out, nil // No stable operation identity exists to receipt.
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return out, err
	}
	out.BodyHash = (BlockTx{Kind: escrowOpenV2Kind, Body: raw}).HashHex()
	out.BlockIndex = height
	if _, err = tx.ExecContext(ctx, `SAVEPOINT escrow_open_v2`); err != nil {
		return out, err
	}
	released := false
	defer func() {
		if !released {
			// Request cancellation must not cancel transaction cleanup. The caller
			// must still abort on errors, including any cleanup error returned here.
			cleanupCtx := context.WithoutCancel(ctx)
			_, rbErr := tx.ExecContext(cleanupCtx, `ROLLBACK TO escrow_open_v2`)
			_, releaseErr := tx.ExecContext(cleanupCtx, `RELEASE escrow_open_v2`)
			err = errors.Join(err, rbErr, releaseErr)
		}
	}()
	var previousHash, previousOutcome string
	var previousHeight uint64
	lookupErr := tx.QueryRowContext(ctx, `SELECT body_hash,outcome,block_index FROM fuzz_escrow_open_receipts WHERE operation_id=?`, body.OperationID).Scan(&previousHash, &previousOutcome, &previousHeight)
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
		out.Outcome, err = s.bookFuzzEscrowOpenV2(ctx, tx, height, blockTime, body)
		if err != nil {
			return out, err
		}
		if out.Outcome != "accepted" {
			// Business rejects must erase every attempted write before their receipt.
			if _, err = tx.ExecContext(ctx, `ROLLBACK TO escrow_open_v2`); err != nil {
				return out, err
			}
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO fuzz_escrow_open_receipts(operation_id,campaign_id,body_hash,outcome,block_index,block_time) VALUES(?,?,?,?,?,?)`, body.OperationID, body.Open.CampaignID, out.BodyHash, out.Outcome, height, blockTime); err != nil {
			return out, err
		}
	}
	_, err = tx.ExecContext(ctx, `RELEASE escrow_open_v2`)
	if err == nil {
		released = true
	}
	return out, err
}

// Only canonical accounts, escrow and counters authorize this booking. No reads
// or writes of orders_prepaid, wallet, local reservations or local wall clock.
func (s *Service) bookFuzzEscrowOpenV2(ctx context.Context, tx *sql.Tx, height uint64, blockTime int64, b escrowOpenV2Body) (string, error) {
	o := b.Open
	if o.CampaignID == "" || len(o.CampaignID) > 256 || strings.TrimSpace(o.CampaignID) != o.CampaignID || o.DebitAddress == "" || len(o.DebitAddress) > 128 || strings.TrimSpace(o.DebitAddress) != o.DebitAddress || o.DebitUnits == 0 || o.BudgetUnits == 0 || o.BudgetRuns < 1 || len(o.PayerAddress) > 128 || (o.PayerAddress != "" && o.PayerAddress != OrdersPrepaidNormalizeAddr(o.PayerAddress)) {
		return "malformed_body", nil
	}
	if o.FeeAsset != "" && o.FeeAsset != FeeAssetHMC && o.FeeAsset != FeeAssetSUP {
		return "invalid_fee_asset", nil
	}
	if o.EscrowSplit != "20_80" && o.EscrowSplit != "40_60" && o.EscrowSplit != "50_50" {
		return "invalid_split", nil
	}
	if err := fuzzEscrowOpenAmountOK(o); err != nil {
		return "amount_mismatch", nil
	}
	for _, n := range []uint64{o.DebitUnits, o.BudgetUnits, o.RunsPoolUnits, o.BountyPoolUnits, o.PerRunUnits, o.FeeBurnUnits, o.FeePlatformUnits, o.FeeSUPUnits} {
		if n > math.MaxInt64 {
			return "amount_out_of_range", nil
		}
	}
	var exists int
	e := tx.QueryRowContext(ctx, `SELECT 1 FROM fuzz_campaign_escrow WHERE campaign_id=?`, o.CampaignID).Scan(&exists)
	if e == nil {
		return "campaign_conflict", nil
	}
	if !errors.Is(e, sql.ErrNoRows) {
		return "", e
	}
	// Accepted receipts remain a tombstone even if a later legacy undo deletes
	// the escrow row. A different operation cannot open that campaign again.
	e = tx.QueryRowContext(ctx, `SELECT 1 FROM fuzz_escrow_open_receipts WHERE campaign_id=? AND outcome='accepted' LIMIT 1`, o.CampaignID).Scan(&exists)
	if e == nil {
		return "campaign_conflict", nil
	}
	if !errors.Is(e, sql.ErrNoRows) {
		return "", e
	}
	var hmc, sup uint64
	e = tx.QueryRowContext(ctx, `SELECT balance_units,COALESCE(balance_sup_units,0) FROM accounts WHERE address=?`, o.DebitAddress).Scan(&hmc, &sup)
	if errors.Is(e, sql.ErrNoRows) || (e == nil && hmc < o.DebitUnits) {
		return "insufficient_balance", nil
	}
	if e != nil {
		return "", e
	}
	if o.FeeAsset == FeeAssetSUP && sup < o.FeeSUPUnits {
		return "insufficient_sup_fee", nil
	}
	var burn uint64
	if o.FeeAsset == FeeAssetHMC {
		var e error
		burn, e = s.metaUint(ctx, tx, metaTotalBurnedUnits, 0)
		if e != nil {
			return "", e
		}
		if o.FeeBurnUnits > math.MaxUint64-burn {
			return "counter_overflow", nil
		}
	}
	if o.FeeAsset == FeeAssetSUP {
		var e error
		burn, e = s.metaUint(ctx, tx, metaSUPTotalBurnedUnits, 0)
		if e != nil {
			return "", e
		}
		if o.FeeSUPUnits > math.MaxUint64-burn {
			return "counter_overflow", nil
		}
	}
	if _, e := tx.ExecContext(ctx, `UPDATE accounts SET balance_units=balance_units-?,updated_at=? WHERE address=?`, o.DebitUnits, blockTime, o.DebitAddress); e != nil {
		return "", e
	}
	if o.FeeAsset == FeeAssetHMC && o.FeePlatformUnits > 0 {
		// Check after the debit: the payer can itself be DevFee custody.
		var balance uint64
		e := tx.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address=?`, DevFeeAddress).Scan(&balance)
		if e != nil && !errors.Is(e, sql.ErrNoRows) {
			return "", e
		}
		if balance > math.MaxInt64 || o.FeePlatformUnits > math.MaxInt64-balance {
			return "platform_balance_overflow", nil
		}
		if _, e := tx.ExecContext(ctx, `INSERT INTO accounts(address,balance_units,next_nonce,updated_at) VALUES(?,?,0,?) ON CONFLICT(address) DO UPDATE SET balance_units=accounts.balance_units+excluded.balance_units,updated_at=excluded.updated_at`, DevFeeAddress, o.FeePlatformUnits, blockTime); e != nil {
			return "", e
		}
	}
	if o.FeeAsset == FeeAssetHMC && o.FeeBurnUnits > 0 {
		if e := s.upsertMetaUint(ctx, tx, metaTotalBurnedUnits, burn+o.FeeBurnUnits); e != nil {
			return "", e
		}
		if e := s.upsertMetaFloat(ctx, tx, metaTotalBurnedHMC, UnitsToHMC(burn+o.FeeBurnUnits)); e != nil {
			return "", e
		}
	}
	if o.FeeAsset == FeeAssetSUP && o.FeeSUPUnits > 0 {
		if _, e := tx.ExecContext(ctx, `UPDATE accounts SET balance_sup_units=balance_sup_units-? WHERE address=?`, o.FeeSUPUnits, o.DebitAddress); e != nil {
			return "", e
		}
		if e := s.upsertMetaUint(ctx, tx, metaSUPTotalBurnedUnits, burn+o.FeeSUPUnits); e != nil {
			return "", e
		}
		// No wall-clock-based fee helper: history must reproduce from block context.
		if _, e := tx.ExecContext(ctx, `INSERT INTO sup_tx_history(tx_hash,tx_json,from_address,to_address,nonce,fee_units,amount_units,status,block_index,block_hash,applied_at,reject_code) VALUES(?,?,?,'',0,0,?,'included',?,'',?,'')`, "escrow-v2-sup:"+b.OperationID, `{"kind":"fuzz_escrow_open_v2"}`, o.DebitAddress, o.FeeSUPUnits, height, blockTime); e != nil {
			return "", e
		}
	}
	_, e = tx.ExecContext(ctx, `INSERT INTO fuzz_campaign_escrow
 (campaign_id,budget_units,runs_pool_units,bounty_pool_units,runs_paid_units,bounty_paid_units,runs_done,budget_runs,per_run_units,finding_winner,status,created_at,escrow_split,fee_asset,fee_burn_units,fee_platform_units,fee_sup_units,payer_address,debit_address)
 VALUES(?,?,?,?,0,0,0,?,?,'','open',?,?,?,?,?,?,?,?)`, o.CampaignID, o.BudgetUnits, o.RunsPoolUnits, o.BountyPoolUnits, o.BudgetRuns, o.PerRunUnits, blockTime, o.EscrowSplit, o.FeeAsset, o.FeeBurnUnits, o.FeePlatformUnits, o.FeeSUPUnits, o.PayerAddress, o.DebitAddress)
	if e != nil {
		return "", e
	}
	return "accepted", nil
}
