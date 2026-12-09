package chain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// In-block HMS mint (issue #2, step 3 increment 6). HMS balances are canonical and HMS transfers are
// committed in the block, so issuance must be committed too — otherwise a resync from blocks would
// see HMS move but never see it created. Authority is the block producer (user decision, option A):
// the producer puts a mint record in the committed set, exactly as the block carries its HMC reward,
// and every follower applies it checking only consensus rules — the 21M cap, the recipient address,
// and idempotency derived from the mint body (never wall-clock). No separate issuer key, no admin
// token in the rule. Above the activation height the admin path no longer mints itself; it only
// enqueues a candidate (SubmitHmsMintV1). A mint that would breach the cap makes the block invalid.

// ErrHmsMintCapExceeded marks a committed mint that would push HMS supply past the cap. It is a
// hard block error (not a soft skip): a follower rejects any block containing such a mint.
var ErrHmsMintCapExceeded = errors.New("hms_mint_cap_exceeded")

// HmsMintBody is the committed mint record: issue AmountUnits HMS to To, Memo giving idempotency.
type HmsMintBody struct {
	To          string `json:"to"`
	AmountUnits uint64 `json:"amount_units"`
	Memo        string `json:"memo"`
}

// SubmitHmsMintV1 enqueues a mint candidate into the economy pool (admin path at/above the economy
// activation height). It admission-checks the inputs and that mint is enabled, but writes no HMS
// balance; the mint is booked when the producer includes it in a block and applyHmsMintV1 runs.
func (s *Service) SubmitHmsMintV1(ctx context.Context, to string, amountUnits uint64, memo string) (string, error) {
	to = strings.TrimSpace(to)
	memo = strings.TrimSpace(memo)
	if amountUnits == 0 || !FitsSQLiteBindUint64(amountUnits) {
		return "", errors.New("hms mint: amount_units out of range")
	}
	if memo == "" {
		return "", errors.New("hms mint: memo required for idempotency")
	}
	if !IsValidAddress(to) {
		return "", errors.New("hms mint: invalid to address")
	}
	ec, _ := s.HMSEconomics(ctx)
	if !ec.MintEnabled && !hmsMintEnabledFromEnv() {
		return "", errors.New("hms mint: not enabled")
	}
	// Admission cap check: refuse a clearly over-cap mint instead of letting it sit in the pool and
	// hard-fail block production on every attempt. The applier re-checks the cap authoritatively
	// against the supply at apply time, and the producer re-filters over-cap candidates (supply can
	// move between submit and apply), so this is a best-effort fast refusal.
	if maxU, err := s.hmsMaxSupplyUnits(ctx, s.db); err != nil {
		return "", err
	} else if mintedU, err := s.hmsTotalMintedUnits(ctx, s.db); err != nil {
		return "", err
	} else if mintedU+amountUnits > maxU {
		return "", ErrHmsMintCapExceeded
	}
	body := HmsMintBody{To: to, AmountUnits: amountUnits, Memo: memo}
	bodyJSON, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	bt := BlockTx{Kind: BlockTxHmsMint, Body: bodyJSON}
	if n, err := encodedBlockTxSize(bt); err != nil {
		return "", err
	} else if n > maxEncodedBlockTxBytes {
		return "", ErrCommittedEntryTooLarge
	}
	hash := bt.HashHex()
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO economy_pool (tx_hash, kind, body_json, from_address, received_at, status, reject_code)
		 VALUES (?,?,?,'',?, 'pending', '') ON CONFLICT(tx_hash) DO NOTHING`,
		hash, BlockTxHmsMint, string(bodyJSON), time.Now().Unix()); err != nil {
		return "", err
	}
	return hash, nil
}

// applyHmsMintV1 books a committed mint deterministically. Idempotent by mint body (replay -> skip);
// cap breach -> ErrHmsMintCapExceeded (block invalid); otherwise credit the recipient's HMS balance,
// raise the minted counter the cap is measured against, and record history keyed by the body.
func (s *Service) applyHmsMintV1(ctx context.Context, tx *sql.Tx, blockIndex uint64, blockTime int64, body HmsMintBody) (bool, string, error) {
	to := strings.TrimSpace(body.To)
	if body.AmountUnits == 0 || !FitsSQLiteBindUint64(body.AmountUnits) {
		return false, "invalid_amount", nil
	}
	if strings.TrimSpace(body.Memo) == "" {
		return false, "memo_required", nil
	}
	if !IsValidAddress(to) {
		return false, "invalid_address", nil
	}
	idemKey := mintIdempotencyMetaKey(metaHMSMintIdemPrefix, to, body.AmountUnits, body.Memo)
	txHash := "hms-" + idemKey
	var existing string
	if err := tx.QueryRowContext(ctx, `SELECT tx_hash FROM hms_tx_history WHERE tx_hash=?`, txHash).Scan(&existing); err == nil {
		return false, "idempotent_replay", nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return false, "", err
	}
	maxU, err := s.hmsMaxSupplyUnits(ctx, tx)
	if err != nil {
		return false, "", err
	}
	mintedU, err := s.hmsTotalMintedUnits(ctx, tx)
	if err != nil {
		return false, "", err
	}
	if mintedU+body.AmountUnits > maxU {
		// Hard block error per the mint rule: a follower rejects the whole block.
		return false, "", ErrHmsMintCapExceeded
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO accounts (address, balance_units, balance_hms_units, next_nonce, hms_next_nonce, updated_at)
		 VALUES (?, 0, ?, 0, 0, ?)
		 ON CONFLICT(address) DO UPDATE SET balance_hms_units=accounts.balance_hms_units+excluded.balance_hms_units, updated_at=excluded.updated_at`,
		to, body.AmountUnits, blockTime); err != nil {
		return false, "", err
	}
	if err := s.upsertMetaUint(ctx, tx, metaHMSTotalMintedUnits, mintedU+body.AmountUnits); err != nil {
		return false, "", err
	}
	mintRow := map[string]any{"op": "mint_hms", "to": to, "amount_units": body.AmountUnits, "memo": body.Memo, "ts": blockTime}
	raw, _ := json.Marshal(mintRow)
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO hms_tx_history (tx_hash, tx_json, from_address, to_address, nonce, fee_units, amount_units, status, block_index, block_hash, applied_at, reject_code)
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
