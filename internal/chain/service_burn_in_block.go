package chain

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// In-block owner-signed service burns (issue #2, step 3, activation blocker 4).
//
// A service burn debits a holder's canonical balance_sup_units / balance_hms_units and raises the
// burned-supply counter, so above the economy activation height it must ride in a block. Per the
// author's decision (require a signature; drop the unsigned path above the height), the only way to
// burn SUP/HMS for a service above the height is this owner-signed, in-block path: the body carries
// an ed25519 proof over a chain-id- and asset-bound message, the applier re-verifies it against the
// block's chain id, then debits (idempotent by signature). The legacy out-of-band entry points
// (BurnSUPForService unsigned, BurnSUPWithOwnerProof's old no-chain-id scheme, BurnHMSForService
// unsigned) keep refusing above the height with ErrServiceBurnInBlockRequired.

const (
	// BlockTxServiceBurn is the committed owner-signed service-burn kind (SUP or HMS by Asset).
	BlockTxServiceBurn = "service_burn_v1"

	ServiceBurnAssetSUP = "SUP"
	ServiceBurnAssetHMS = "HMS"

	maxServiceBurnMemoLen = 256
)

// ServiceBurnBody is a committed owner-signed service burn of SUP or HMS.
type ServiceBurnBody struct {
	Asset         string `json:"asset"` // ServiceBurnAssetSUP | ServiceBurnAssetHMS
	From          string `json:"from"`
	AmountUnits   uint64 `json:"amount_units"`
	Memo          string `json:"memo,omitempty"`
	PubKeyEd25519 string `json:"pubkey_ed25519"`
	SigEd25519    string `json:"sig_ed25519"`
}

// ServiceBurnCanonicalMessage is the ed25519 payload for an in-block service burn. It binds the
// chain id (no cross-chain replay), the asset (a SUP signature cannot be replayed as an HMS burn),
// the holder, the amount and the memo.
func ServiceBurnCanonicalMessage(chainID, asset, from string, amountUnits uint64, memo string) []byte {
	return []byte(fmt.Sprintf("service_burn_v1|%s|%s|%s|%d|%s",
		strings.TrimSpace(chainID), normalizeServiceBurnAsset(asset), strings.TrimSpace(from), amountUnits, strings.TrimSpace(memo)))
}

func normalizeServiceBurnAsset(asset string) string {
	return strings.ToUpper(strings.TrimSpace(asset))
}

// validateServiceBurnShape checks the asset, address, amount and memo bounds (not the signature).
func validateServiceBurnShape(b ServiceBurnBody) (string, error) {
	switch normalizeServiceBurnAsset(b.Asset) {
	case ServiceBurnAssetSUP, ServiceBurnAssetHMS:
	default:
		return "invalid_asset", errors.New("asset must be SUP or HMS")
	}
	if b.AmountUnits == 0 {
		return "invalid_amount", errors.New("amount_units must be > 0")
	}
	if !strings.HasPrefix(strings.TrimSpace(b.From), "HMC-") {
		return "invalid_address", errors.New("invalid address")
	}
	if len(b.Memo) > maxServiceBurnMemoLen {
		return "memo_too_long", errors.New("memo too long")
	}
	return "", nil
}

// serviceBurnIdemTxHash keys the burn by its signature so a seen signature cannot be replayed.
func serviceBurnIdemTxHash(sig []byte) string {
	sum := sha256.Sum256(sig)
	return "burn-sig-" + hex.EncodeToString(sum[:16])
}

// VerifyServiceBurnV1 checks an owner-signed service burn without enqueueing it.
// Escrow v2 admission uses this so a bad discount signature fails before funds
// are reserved, while the burn itself waits until the open is included.
func (s *Service) VerifyServiceBurnV1(ctx context.Context, b ServiceBurnBody) (string, error) {
	if !s.serviceBurnGatedAboveHeight(ctx) {
		return "economy_in_block_inactive", errors.New("chain: signed in-block service burn requires the economy activation height; use the synchronous burn below it")
	}
	from := strings.TrimSpace(b.From)
	if code, err := validateServiceBurnShape(b); err != nil {
		return code, err
	}
	pub, err := hex.DecodeString(strings.TrimSpace(b.PubKeyEd25519))
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return "invalid_signature", errors.New("invalid pubkey")
	}
	sig, err := hex.DecodeString(strings.TrimSpace(b.SigEd25519))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return "invalid_signature", errors.New("invalid signature")
	}
	if !pubKeyOwnsAddress(b.PubKeyEd25519, from) {
		return "address_pubkey_mismatch", errors.New("from does not match pubkey")
	}
	chainID := s.ChainIDForIndex(ctx, s.FeeEraTipHeight(ctx)+1)
	msg := ServiceBurnCanonicalMessage(chainID, b.Asset, from, b.AmountUnits, b.Memo)
	if !ed25519.Verify(ed25519.PublicKey(pub), msg, sig) {
		return "invalid_signature", errors.New("signature verify failed")
	}
	return "", nil
}

// SubmitServiceBurnV1 admits an owner-signed service burn and enqueues it for block inclusion. The
// signature is verified at submit against the next block's chain id; the applier re-verifies.
func (s *Service) SubmitServiceBurnV1(ctx context.Context, b ServiceBurnBody) (string, error) {
	if code, err := s.VerifyServiceBurnV1(ctx, b); err != nil || code != "" {
		return code, err
	}
	from := strings.TrimSpace(b.From)
	b.Asset = normalizeServiceBurnAsset(b.Asset)
	b.From = from
	bodyJSON, err := json.Marshal(b)
	if err != nil {
		return "internal_error", err
	}
	bt := BlockTx{Kind: BlockTxServiceBurn, Body: bodyJSON}
	if n, err := encodedBlockTxSize(bt); err != nil {
		return "internal_error", err
	} else if n > maxEncodedBlockTxBytes {
		return "entry_too_large", ErrCommittedEntryTooLarge
	}
	if sig, err := hex.DecodeString(strings.TrimSpace(b.SigEd25519)); err == nil {
		idem := serviceBurnIdemTxHash(sig)
		history := "sup_tx_history"
		if b.Asset == ServiceBurnAssetHMS {
			history = "hms_tx_history"
		}
		var seen string
		switch err := s.db.QueryRowContext(ctx, `SELECT tx_hash FROM `+history+` WHERE tx_hash=?`, idem).Scan(&seen); {
		case err == nil:
			return "", nil
		case !errors.Is(err, sql.ErrNoRows):
			return "internal_error", err
		}
	}
	if b.Asset == ServiceBurnAssetSUP {
		var bal uint64
		if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(balance_sup_units,0) FROM accounts WHERE address=?`, from).Scan(&bal); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "internal_error", err
		}
		blocked, err := s.escrowReservationBlocksSpend(ctx, "sup", from, bal, b.AmountUnits)
		if err != nil {
			return "internal_error", err
		}
		if blocked {
			return "insufficient_balance", errors.New("insufficient SUP balance")
		}
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO economy_pool (tx_hash, kind, body_json, from_address, received_at, status, reject_code)
		 VALUES (?,?,?,?,?, 'pending', '') ON CONFLICT(tx_hash) DO NOTHING`,
		bt.HashHex(), BlockTxServiceBurn, string(bodyJSON), from, time.Now().Unix()); err != nil {
		return "internal_error", err
	}
	return "", nil
}

// applyServiceBurnV1 books a committed owner-signed service burn deterministically: re-verifies the
// signature against the block's chain id, checks spend rules, then debits the asset and raises the
// burned counter within the block tx (idempotent by signature). A bad signature / shape / rule ->
// soft reject (skip); an already-applied signature -> idempotent skip; a transient DB error -> block
// error.
func (s *Service) applyServiceBurnV1(ctx context.Context, tx *sql.Tx, blockIndex uint64, blockTime int64, b ServiceBurnBody) (bool, string, error) {
	from := strings.TrimSpace(b.From)
	if code, err := validateServiceBurnShape(b); err != nil {
		_ = err
		return false, code, nil
	}
	pub, err := hex.DecodeString(strings.TrimSpace(b.PubKeyEd25519))
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return false, "invalid_signature", nil
	}
	sig, err := hex.DecodeString(strings.TrimSpace(b.SigEd25519))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false, "invalid_signature", nil
	}
	if !pubKeyOwnsAddress(b.PubKeyEd25519, from) {
		return false, "address_pubkey_mismatch", nil
	}
	msg := ServiceBurnCanonicalMessage(s.ChainIDForIndex(ctx, blockIndex), b.Asset, from, b.AmountUnits, b.Memo)
	if !ed25519.Verify(ed25519.PublicKey(pub), msg, sig) {
		return false, "invalid_signature", nil
	}
	if code, _ := checkSpendRulesQ(ctx, tx, blockIndex, from, "", b.PubKeyEd25519); code != "" {
		if code == "internal_error" {
			return false, "", errors.New("chain: spend-rule check failed")
		}
		return false, code, nil
	}
	asset := normalizeServiceBurnAsset(b.Asset)
	idem := serviceBurnIdemTxHash(sig)
	applied, code, err := s.burnAssetWithinTx(ctx, tx, asset, from, b.AmountUnits, b.Memo, idem)
	if err != nil {
		return false, "", err
	}
	if !applied {
		if code == "burn_replay" {
			return false, "idempotent_replay", nil
		}
		return false, code, nil
	}
	if err := bindPubKeyQ(ctx, tx, from, b.PubKeyEd25519, blockIndex, PubKeyBindSourceBurn); err != nil {
		return false, "", err
	}
	_ = blockTime
	return true, "", nil
}

// burnAssetWithinTx debits SUP or HMS from `from` and raises the asset's burned-supply counter
// inside the given block tx, keyed idempotently by idemTxHash in the asset's history table. It never
// opens its own transaction (unlike burnSUPTx / BurnHMSForService), so it is safe to call from a
// committed-set applier. Returns applied=false with a reject code for a soft failure.
func (s *Service) burnAssetWithinTx(ctx context.Context, tx *sql.Tx, asset, from string, amountUnits uint64, memo, idemTxHash string) (bool, string, error) {
	var (
		balCol     string
		historyTbl string
		op         string
		burnedMeta string
		bumpBurned func(cur uint64) error
		curBurned  uint64
	)
	switch asset {
	case ServiceBurnAssetSUP:
		balCol, historyTbl, op, burnedMeta = "balance_sup_units", "sup_tx_history", "burn_sup", metaSUPTotalBurnedUnits
	case ServiceBurnAssetHMS:
		balCol, historyTbl, op, burnedMeta = "balance_hms_units", "hms_tx_history", "burn_hms", metaHMSTotalBurnedUnits
	default:
		return false, "invalid_asset", nil
	}

	// Replay guard: a signature already applied must not debit again.
	var seen string
	switch err := tx.QueryRowContext(ctx, `SELECT tx_hash FROM `+historyTbl+` WHERE tx_hash=?`, idemTxHash).Scan(&seen); {
	case err == nil:
		return false, "burn_replay", nil
	case errors.Is(err, sql.ErrNoRows):
		// not seen; proceed
	default:
		return false, "", err
	}

	var bal uint64
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(`+balCol+`,0) FROM accounts WHERE address=?`, from).Scan(&bal)
	if errors.Is(err, sql.ErrNoRows) || bal < amountUnits {
		return false, "insufficient_balance", nil
	}
	if err != nil {
		return false, "", err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE accounts SET `+balCol+`=?, updated_at=strftime('%s','now') WHERE address=?`,
		bal-amountUnits, from); err != nil {
		return false, "", err
	}
	curBurned, err = s.metaUint(ctx, tx, burnedMeta, 0)
	if err != nil {
		return false, "", err
	}
	bumpBurned = func(cur uint64) error { return s.upsertMetaUint(ctx, tx, burnedMeta, cur+amountUnits) }
	if err := bumpBurned(curBurned); err != nil {
		return false, "", err
	}
	burnRow := map[string]any{"op": op, "from": from, "amount_units": amountUnits, "memo": strings.TrimSpace(memo), "ts": time.Now().Unix()}
	raw, _ := json.Marshal(burnRow)
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO `+historyTbl+` (tx_hash, tx_json, from_address, to_address, nonce, fee_units, amount_units, status, block_index, block_hash, applied_at, reject_code)
		 VALUES (?, ?, ?, '', 0, 0, ?, 'included', 0, 'burn', ?, '')`,
		idemTxHash, string(raw), from, amountUnits, time.Now().Unix()); err != nil {
		return false, "", err
	}
	return true, "", nil
}
