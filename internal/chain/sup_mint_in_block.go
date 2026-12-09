package chain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// In-block SUP mint (issue #2, step 3 increment 7). SUP balances are canonical and SUP transfers are
// now committed, so issuance must be committed too. Same authority model as the HMS mint (user
// decision, option A): the block producer puts the mint in the committed set and every follower
// applies it checking only consensus rules — the supply cap (including the Economics-v2 21k cap), the
// admin-mint-retirement gate, the recipient, and body idempotency. No separate issuer key.

// ErrSupMintCapExceeded marks a committed SUP mint past the cap: a hard block error (follower rejects).
var ErrSupMintCapExceeded = errors.New("sup_mint_cap_exceeded")

// SupMintBody is the committed SUP mint record.
type SupMintBody struct {
	To          string `json:"to"`
	AmountUnits uint64 `json:"amount_units"`
	Memo        string `json:"memo"`
}

// supMintCapUnits returns the effective SUP cap, applying the Economics-v2 hard cap when active.
func (s *Service) supMintCapUnits(ctx context.Context, q queryRowExecContext) (uint64, error) {
	maxU, err := s.supMaxSupplyUnits(ctx, q)
	if err != nil {
		return 0, err
	}
	if EconomicsV2ActivationHeight() >= 1 {
		if v2Cap := SUPToUnits(V2SUPMaxSupply); v2Cap < maxU {
			maxU = v2Cap
		}
	}
	return maxU, nil
}

// SubmitSupMintV1 enqueues a SUP mint candidate (admin path at/above the economy activation height).
func (s *Service) SubmitSupMintV1(ctx context.Context, to string, amountUnits uint64, memo string) (string, error) {
	to = strings.TrimSpace(to)
	memo = strings.TrimSpace(memo)
	if amountUnits == 0 || !FitsSQLiteBindUint64(amountUnits) {
		return "", errors.New("sup mint: amount_units out of range")
	}
	if memo == "" {
		return "", errors.New("sup mint: memo required for idempotency")
	}
	if !strings.HasPrefix(to, "HMC-") {
		return "", errors.New("sup mint: invalid to address")
	}
	ec, _ := s.SUPEconomics(ctx)
	if ec.AdminMintRetired {
		return "", ErrSUPMintRetired
	}
	if !ec.MintEnabled && !supMintEnabledFromEnv() {
		return "", errors.New("sup mint: not enabled")
	}
	// Admission cap check (best-effort; applier + producer re-filter authoritatively): refuse a
	// clearly over-cap mint rather than leaving it to hard-fail block production on every attempt.
	if maxU, err := s.supMintCapUnits(ctx, s.db); err != nil {
		return "", err
	} else if mintedU, err := s.supTotalMintedUnits(ctx, s.db); err != nil {
		return "", err
	} else if mintedU+amountUnits > maxU {
		return "", ErrSupMintCapExceeded
	}
	body := SupMintBody{To: to, AmountUnits: amountUnits, Memo: memo}
	bodyJSON, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	bt := BlockTx{Kind: BlockTxSupMint, Body: bodyJSON}
	if n, err := encodedBlockTxSize(bt); err != nil {
		return "", err
	} else if n > maxEncodedBlockTxBytes {
		return "", ErrCommittedEntryTooLarge
	}
	hash := bt.HashHex()
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO economy_pool (tx_hash, kind, body_json, from_address, received_at, status, reject_code)
		 VALUES (?,?,?,'',?, 'pending', '') ON CONFLICT(tx_hash) DO NOTHING`,
		hash, BlockTxSupMint, string(bodyJSON), time.Now().Unix()); err != nil {
		return "", err
	}
	return hash, nil
}

// applySupMintV1 books a committed SUP mint deterministically. Retired admin mint or an invalid body
// -> soft reject (skip); replay -> skip; cap breach -> ErrSupMintCapExceeded (block invalid);
// otherwise credit balance_sup_units, raise the minted counter, record history keyed by the body.
func (s *Service) applySupMintV1(ctx context.Context, tx *sql.Tx, blockIndex uint64, blockTime int64, body SupMintBody) (bool, string, error) {
	to := strings.TrimSpace(body.To)
	if body.AmountUnits == 0 || !FitsSQLiteBindUint64(body.AmountUnits) {
		return false, "invalid_amount", nil
	}
	if strings.TrimSpace(body.Memo) == "" {
		return false, "memo_required", nil
	}
	if !strings.HasPrefix(to, "HMC-") {
		return false, "invalid_address", nil
	}
	if retired, _, err := s.supAdminMintRetiredQ(ctx, tx); err != nil {
		return false, "", err
	} else if retired {
		return false, "sup_mint_retired", nil
	}
	idemKey := mintIdempotencyMetaKey(metaSUPMintIdemPrefix, to, body.AmountUnits, body.Memo)
	txHash := "sup-" + idemKey
	var existing string
	if err := tx.QueryRowContext(ctx, `SELECT tx_hash FROM sup_tx_history WHERE tx_hash=?`, txHash).Scan(&existing); err == nil {
		return false, "idempotent_replay", nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return false, "", err
	}
	maxU, err := s.supMintCapUnits(ctx, tx)
	if err != nil {
		return false, "", err
	}
	mintedU, err := s.supTotalMintedUnits(ctx, tx)
	if err != nil {
		return false, "", err
	}
	if mintedU+body.AmountUnits > maxU {
		return false, "", ErrSupMintCapExceeded
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO accounts (address, balance_units, balance_sup_units, next_nonce, sup_next_nonce, updated_at)
		 VALUES (?, 0, ?, 0, 0, ?)
		 ON CONFLICT(address) DO UPDATE SET balance_sup_units=accounts.balance_sup_units+excluded.balance_sup_units, updated_at=excluded.updated_at`,
		to, body.AmountUnits, blockTime); err != nil {
		return false, "", err
	}
	if err := s.upsertMetaUint(ctx, tx, metaSUPTotalMintedUnits, mintedU+body.AmountUnits); err != nil {
		return false, "", err
	}
	mintRow := map[string]any{"op": "mint_sup", "to": to, "amount_units": body.AmountUnits, "memo": body.Memo, "ts": blockTime}
	raw, _ := json.Marshal(mintRow)
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO sup_tx_history (tx_hash, tx_json, from_address, to_address, nonce, fee_units, amount_units, status, block_index, block_hash, applied_at, reject_code)
		 VALUES (?, ?, '', ?, 0, 0, ?, 'included', ?, 'mint', ?, '')`,
		txHash, string(raw), to, body.AmountUnits, blockIndex, blockTime); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return false, "idempotent_replay", nil
		}
		return false, "", err
	}
	if err := s.upsertMeta(ctx, tx, idemKey, string(raw)); err != nil {
		return false, "", err
	}
	return true, "", nil
}
