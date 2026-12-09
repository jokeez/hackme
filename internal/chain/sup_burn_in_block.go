package chain

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// In-block SUP burns (issue #2, step 3 increment 9). A SUP burn debits canonical balance_sup_units and
// raises the burned-supply counter, so above the economy activation height it must ride in a block.
//
// Holder-signed fee burns (BurnSUPForFee, the public /api/sup/fee/burn path) are payer-authorized like
// order_create: the body carries the ed25519 proof and the applier re-verifies it against the block's
// chain id, then books the burn (ref-idempotent). The service burns (BurnSUPForService on the hub's
// own primary wallet, BurnSUPWithOwnerProof, BurnHMSForService) are refused above the height rather
// than mutating out-of-band: they have no in-block applier yet, and refusing keeps the #2 invariant —
// above the height no canonical balance changes outside a committed block — total for every path.

// ErrServiceBurnInBlockRequired is returned when a service-burn entry is called at/above the economy
// activation height, where out-of-band canonical mutation is not allowed.
var ErrServiceBurnInBlockRequired = errors.New("chain: service burn must be committed in a block above the economy activation height (not yet wired)")

// SubmitSupBurnFeeV1 admits a holder-signed SUP fee burn and enqueues it (admin path at/above the
// economy activation height). It verifies the signature at submit (against the next block's chain id);
// the applier re-verifies and books the burn.
func (s *Service) SubmitSupBurnFeeV1(ctx context.Context, b SUPFeeBurn) (string, error) {
	from := strings.TrimSpace(b.From)
	if code, err := validateSUPFeeShape(from, b.AmountUnits, b.Product, b.Ref); err != nil {
		return code, err
	}
	if !supFeeProducts[strings.TrimSpace(b.Product)].Public {
		return "product_internal_only", ErrSUPFeeInternal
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
	_, tip, err := s.supAdminMintRetiredQ(ctx, s.db)
	if err != nil {
		return "internal_error", err
	}
	msg := BurnSUPForFeeMessage(s.ChainIDForIndex(ctx, tip+1), from, b.AmountUnits, b.Product, b.Ref)
	if !ed25519.Verify(ed25519.PublicKey(pub), msg, sig) {
		return "invalid_signature", errors.New("signature verify failed")
	}
	bodyJSON, err := json.Marshal(b)
	if err != nil {
		return "internal_error", err
	}
	bt := BlockTx{Kind: BlockTxSupBurnFee, Body: bodyJSON}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO economy_pool (tx_hash, kind, body_json, from_address, received_at, status, reject_code)
		 VALUES (?,?,?,?,?, 'pending', '') ON CONFLICT(tx_hash) DO NOTHING`,
		bt.HashHex(), BlockTxSupBurnFee, string(bodyJSON), from, time.Now().Unix()); err != nil {
		return "internal_error", err
	}
	return "", nil
}

// applySupBurnFeeV1 books a committed holder-signed SUP fee burn deterministically: re-verifies the
// signature against the block's chain id, checks spend rules, then debits + burns via burnSUPForFeeTx
// (ref-idempotent). A bad signature / shape / rule -> soft reject (skip); an already-paid ref ->
// idempotent skip; a transient DB error -> block error.
func (s *Service) applySupBurnFeeV1(ctx context.Context, tx *sql.Tx, blockIndex uint64, blockTime int64, b SUPFeeBurn) (bool, string, error) {
	from := strings.TrimSpace(b.From)
	if code, err := validateSUPFeeShape(from, b.AmountUnits, b.Product, b.Ref); err != nil {
		_ = err
		return false, code, nil
	}
	if !supFeeProducts[strings.TrimSpace(b.Product)].Public {
		return false, "product_internal_only", nil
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
	msg := BurnSUPForFeeMessage(s.ChainIDForIndex(ctx, blockIndex), from, b.AmountUnits, b.Product, b.Ref)
	if !ed25519.Verify(ed25519.PublicKey(pub), msg, sig) {
		return false, "invalid_signature", nil
	}
	if code, _ := checkSpendRulesQ(ctx, tx, blockIndex, from, "", b.PubKeyEd25519); code != "" {
		if code == "internal_error" {
			return false, "", errors.New("chain: spend-rule check failed")
		}
		return false, code, nil
	}
	code, err := s.burnSUPForFeeTx(ctx, tx, from, b.AmountUnits, b.Product, b.Ref)
	switch code {
	case "":
		// booked
	case "fee_ref_already_paid":
		return false, "idempotent_replay", nil
	case "internal_error":
		return false, "", err
	default:
		return false, code, nil
	}
	if err := bindPubKeyQ(ctx, tx, from, b.PubKeyEd25519, blockIndex, PubKeyBindSourceBurn); err != nil {
		return false, "", err
	}
	_ = blockTime
	return true, "", nil
}

// serviceBurnGatedAboveHeight reports whether a service-burn entry must refuse (we are at/above the
// economy activation height, where out-of-band canonical mutation is not allowed).
func (s *Service) serviceBurnGatedAboveHeight(ctx context.Context) bool {
	return EconomyInBlockActiveForIndex(s.FeeEraTipHeight(ctx) + 1)
}

// EconomyInBlockActive reports whether the next block is at/above the economy activation height, so
// out-of-band canonical mutations (the synchronous service burns, audit-discount SUP burn, etc.) are
// retired. Exported for app-layer callers that must refuse an out-of-band flow up front rather than
// let it hard-fail after side effects. Same predicate the synchronous burns gate on.
func (s *Service) EconomyInBlockActive(ctx context.Context) bool {
	return s.serviceBurnGatedAboveHeight(ctx)
}
