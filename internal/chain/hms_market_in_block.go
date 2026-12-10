package chain

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"hackme/internal/hms"
)

// In-block HMS storage-market payment (issue #2, step 3 increment 6b). PayHMSStorageMarket debits the
// canonical primary wallet (storage + platform fee), burns a carved share and raises the market
// escrow counter — all canonical, so it must be committed. It is payer-authorized exactly like
// order_create (the node's own wallet pays), so it follows that template: enqueue a priced body,
// book it deterministically by block time. Two non-deterministic bits of the synchronous version are
// resolved: the random payment id is fixed into the body at submit (carried, committed by the root),
// and the signed payment proof is a receipt produced at submit for the user — not reproduced by the
// applier, which only moves balances.

// HmsMarketPayBody is the priced, committed market payment.
type HmsMarketPayBody struct {
	PaymentID      string `json:"payment_id"`
	QuoteHash      string `json:"quote_hash"`
	PolicyHash     string `json:"policy_hash"`
	StorageUnits   uint64 `json:"storage_units"`
	FeeUnits       uint64 `json:"fee_units"`
	BurnUnits      uint64 `json:"burn_units"`
	TotalUnits     uint64 `json:"total_units"`
	EscrowUnits    uint64 `json:"escrow_units"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
	// PayerAddress is the accounts address the producer debits. Empty bodies from
	// older code keep the local-wallet path only below the economy height.
	PayerAddress string `json:"payer_address,omitempty"`
}

// priceHmsMarketPay verifies the quote + policy and prices the payment into a committed body.
func (s *Service) priceHmsMarketPay(sizeBytes int64, retentionDays int, quoteHash, idempotencyKey string) (HmsMarketPayBody, *HMSMarketPaymentResult, error) {
	q, err := hms.VerifyQuoteHash(sizeBytes, retentionDays, quoteHash)
	if err != nil {
		return HmsMarketPayBody{}, nil, err
	}
	if q.PolicyHash != hms.MarketPricingPolicySnapshot().PolicyHash {
		return HmsMarketPayBody{}, nil, fmt.Errorf("chain: hms market policy hash drift — rebuild node and coordinator")
	}
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	if q.TotalDebitHMC+1e-12 < hms.MarketMinPrepaidHMC {
		return HmsMarketPayBody{}, nil, fmt.Errorf("chain: below min prepaid %.4f HMC", hms.MarketMinPrepaidHMC)
	}
	storageUnits := HMCToUnits(q.StorageSubtotalHMC)
	feeUnits := HMCToUnits(q.PlatformFeeHMC)
	burnUnits := HMCToUnits(q.BurnHMC)
	totalUnits := storageUnits
	if ^uint64(0)-totalUnits < feeUnits {
		return HmsMarketPayBody{}, nil, errors.New("chain: debit overflow")
	}
	totalUnits += feeUnits
	escrowUnits := storageUnits
	if burnUnits <= escrowUnits {
		escrowUnits -= burnUnits
	} else {
		escrowUnits = 0
	}
	// Deterministic payment id when an idempotency key is given; otherwise a random id fixed into the
	// body now (and thus committed by the root, identical on every node that applies this block).
	var paymentID string
	if idempotencyKey != "" {
		sum := sha256.Sum256([]byte("hmsp\n" + q.QuoteHash + "\n" + idempotencyKey))
		paymentID = "hmsp-" + hex.EncodeToString(sum[:])
	} else {
		var idb [16]byte
		_, _ = rand.Read(idb[:])
		paymentID = "hmsp-" + hex.EncodeToString(idb[:])
	}
	body := HmsMarketPayBody{
		PaymentID: paymentID, QuoteHash: q.QuoteHash, PolicyHash: q.PolicyHash,
		StorageUnits: storageUnits, FeeUnits: feeUnits, BurnUnits: burnUnits,
		TotalUnits: totalUnits, EscrowUnits: escrowUnits, IdempotencyKey: idempotencyKey,
	}
	proof, err := hms.SignMarketPaymentProof(paymentID, q.QuoteHash, q.TotalDebitHMC)
	if err != nil {
		return HmsMarketPayBody{}, nil, err
	}
	res := &HMSMarketPaymentResult{
		PaymentID: paymentID, PaymentProof: proof, TotalDebitHMC: q.TotalDebitHMC,
		StorageHMC: q.StorageSubtotalHMC, PlatformFeeHMC: q.PlatformFeeHMC, BurnHMC: q.BurnHMC,
		QuoteHash: q.QuoteHash, PolicyHash: q.PolicyHash, IdempotencyKey: idempotencyKey,
	}
	return body, res, nil
}

// SubmitHmsMarketPayV1 prices + admits a market payment and enqueues it (admin path at/above the
// economy activation height). It writes no balance; the booking happens when the producer includes
// the tx and applyHmsMarketPayV1 runs. The returned result (with its receipt proof) is produced here.
func (s *Service) SubmitHmsMarketPayV1(ctx context.Context, label string, sizeBytes int64, retentionDays int, quoteHash, idempotencyKey string) (*HMSMarketPaymentResult, error) {
	body, res, err := s.priceHmsMarketPay(sizeBytes, retentionDays, quoteHash, idempotencyKey)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var balUnits uint64
	var payer string
	if err := s.db.QueryRowContext(ctx, `SELECT address, balance_units FROM wallet WHERE id = 1`).Scan(&payer, &balUnits); err != nil {
		return nil, err
	}
	body.PayerAddress = strings.TrimSpace(payer)
	if balUnits < body.TotalUnits {
		return nil, ErrInsufficientBalance
	}
	bodyJSON, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	bt := BlockTx{Kind: BlockTxHmsMarketPay, Body: bodyJSON}
	if n, err := encodedBlockTxSize(bt); err != nil {
		return nil, err
	} else if n > maxEncodedBlockTxBytes {
		return nil, ErrCommittedEntryTooLarge
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO economy_pool (tx_hash, kind, body_json, from_address, received_at, status, reject_code)
		 VALUES (?,?,?,'',?, 'pending', '') ON CONFLICT(tx_hash) DO NOTHING`,
		bt.HashHex(), BlockTxHmsMarketPay, string(bodyJSON), time.Now().Unix()); err != nil {
		return nil, err
	}
	return res, nil
}

// applyHmsMarketPayV1 books the carried market payment deterministically: idempotent by
// (quote_hash, idempotency_key) (replay -> skip); balance re-checked (reject if it no longer fits);
// otherwise debit the payer, credit the platform fee, move the burn counter, and raise the market
// escrow counter. Same arithmetic as the synchronous path, so the invariant holds by construction.
func (s *Service) applyHmsMarketPayV1(ctx context.Context, tx *sql.Tx, blockIndex uint64, blockTime int64, b HmsMarketPayBody) (bool, string, error) {
	// Validate the carried arithmetic before any mutation: an imported body never passed
	// priceHmsMarketPay, and a matching tx_set_root proves commitment, not valid pricing. Reject a
	// body whose legs do not add up (e.g. total=0, fee=1 would otherwise credit the fee from nothing).
	if b.TotalUnits == 0 {
		return false, "invalid_amount", nil
	}
	if b.FeeUnits > ^uint64(0)-b.StorageUnits || b.StorageUnits+b.FeeUnits != b.TotalUnits {
		return false, "amount_mismatch", nil
	}
	if b.BurnUnits > b.StorageUnits || b.StorageUnits-b.BurnUnits != b.EscrowUnits {
		return false, "amount_mismatch", nil
	}
	if strings.TrimSpace(b.PaymentID) == "" {
		return false, "invalid_payment_id", nil
	}
	// Settle-once by payment id, always (not only when an idempotency key is present): the payment id
	// is deterministic and unique per payment and is committed in the body, so this stops the same
	// committed body being applied twice across blocks and double-debiting the payer.
	payKey := metaHMSMarketPayByIDPrefix + b.PaymentID
	var payRaw string
	if err := tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, payKey).Scan(&payRaw); err == nil && strings.TrimSpace(payRaw) != "" {
		return false, "idempotent_replay", nil
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, "", err
	}
	metaKey := hmsMarketPayMetaKey(b.QuoteHash, b.IdempotencyKey)
	if strings.TrimSpace(b.IdempotencyKey) != "" {
		var raw string
		if err := tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, metaKey).Scan(&raw); err == nil && strings.TrimSpace(raw) != "" {
			return false, "idempotent_replay", nil
		} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, "", err
		}
	}
	payer := strings.TrimSpace(b.PayerAddress)
	var walletAddr string
	var walletBal uint64
	walletErr := tx.QueryRowContext(ctx, `SELECT address, balance_units FROM wallet WHERE id = 1`).Scan(&walletAddr, &walletBal)
	if walletErr != nil && !errors.Is(walletErr, sql.ErrNoRows) {
		return false, "", walletErr
	}
	if payer == "" {
		if EconomyInBlockActiveForIndex(blockIndex) {
			return false, "missing_payer", nil
		}
		if walletErr != nil {
			return false, "no_wallet", nil
		}
		payer = strings.TrimSpace(walletAddr)
	}
	walletAddr = strings.TrimSpace(walletAddr)
	touchWallet := walletErr == nil && walletAddr == payer
	var accountUnits uint64
	if err := tx.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address = ?`, payer).Scan(&accountUnits); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, "insufficient_balance", nil
		}
		return false, "", err
	}
	if accountUnits < b.TotalUnits || (touchWallet && walletBal < b.TotalUnits) {
		return false, "insufficient_balance", nil
	}
	if touchWallet {
		if _, err := tx.ExecContext(ctx, `UPDATE wallet SET balance_units = balance_units - ?, balance_hmc = (balance_units - ?) / ? WHERE id = 1`,
			b.TotalUnits, b.TotalUnits, float64(UnitsPerHMC)); err != nil {
			return false, "", err
		}
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE accounts SET balance_units = balance_units - ?, updated_at = ? WHERE address = ?`,
		b.TotalUnits, blockTime, payer); err != nil {
		return false, "", err
	}
	if b.FeeUnits > 0 {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO accounts (address, balance_units, next_nonce, updated_at) VALUES (?, ?, 0, ?)
			 ON CONFLICT(address) DO UPDATE SET balance_units=accounts.balance_units + excluded.balance_units, updated_at=excluded.updated_at`,
			DevFeeAddress, b.FeeUnits, blockTime); err != nil {
			return false, "", err
		}
		if DevFeeAddress == walletAddr {
			if _, err := tx.ExecContext(ctx, `UPDATE wallet SET balance_units = balance_units + ?, balance_hmc = (balance_units + ?) / ? WHERE id = 1`,
				b.FeeUnits, b.FeeUnits, float64(UnitsPerHMC)); err != nil {
				return false, "", err
			}
		}
	}
	if b.BurnUnits > 0 {
		mintedUnits, burnedUnits, err := s.econTotalsUnits(ctx, tx)
		if err != nil {
			return false, "", err
		}
		if err := s.upsertMetaUint(ctx, tx, metaTotalBurnedUnits, burnedUnits+b.BurnUnits); err != nil {
			return false, "", err
		}
		if err := s.upsertMetaFloat(ctx, tx, metaTotalBurnedHMC, UnitsToHMC(burnedUnits+b.BurnUnits)); err != nil {
			return false, "", err
		}
		if err := s.upsertMetaFloat(ctx, tx, metaTotalMintedHMC, UnitsToHMC(mintedUnits)); err != nil {
			return false, "", err
		}
	}
	cur, err := s.metaUint(ctx, tx, metaHMSMarketEscrowUnits, 0)
	if err != nil {
		return false, "", err
	}
	if ^uint64(0)-cur < b.EscrowUnits {
		return false, "", errors.New("chain: hms market escrow overflow")
	}
	if err := s.upsertMetaUint(ctx, tx, metaHMSMarketEscrowUnits, cur+b.EscrowUnits); err != nil {
		return false, "", err
	}
	rec := map[string]any{"payment_id": b.PaymentID, "quote_hash": b.QuoteHash, "total_units": b.TotalUnits, "block": blockIndex}
	raw, _ := json.Marshal(rec)
	// Settle-once marker by payment id, always written.
	if err := s.upsertMeta(ctx, tx, metaHMSMarketPayByIDPrefix+b.PaymentID, string(raw)); err != nil {
		return false, "", err
	}
	// Keep the optional (quote_hash, idempotency_key) record for submission-retry idempotency.
	if strings.TrimSpace(b.IdempotencyKey) != "" {
		if err := s.upsertMeta(ctx, tx, metaKey, string(raw)); err != nil {
			return false, "", err
		}
	}
	return true, "", nil
}
