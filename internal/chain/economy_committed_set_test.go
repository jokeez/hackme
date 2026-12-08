package chain

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"

	"hackme/internal/block"
)

// TestApplyCommittedBlockTxsMixed commits a block carrying BOTH an HMC transfer and an order_create
// under one tx_set_root, with the activation height forced on, and checks the typed apply path
// dispatches each kind: the transfer moves balances, the order is booked at block time, the single
// committed root covers the mixed set, and the economic invariant holds.
func TestApplyCommittedBlockTxsMixed(t *testing.T) {
	ResetTxSetActivationHeightForTest()
	ResetEconomyInBlockActivationHeightForTest()
	ctx := context.Background()
	svc, _ := setupOrderService(t, 200_000_000_000) // primary wallet funded for the order

	// Fund a separate transfer sender (+ keep minted consistent).
	pubS, privS, _ := ed25519.GenerateKey(rand.Reader)
	pubR, _, _ := ed25519.GenerateKey(rand.Reader)
	addrS, _ := addressFromPubKeyHex(hex.EncodeToString(pubS))
	addrR, _ := addressFromPubKeyHex(hex.EncodeToString(pubR))
	const fundS = uint64(2_000_000)
	if _, err := svc.db.ExecContext(ctx, `INSERT INTO accounts (address, balance_units, next_nonce, updated_at) VALUES (?, ?, 0, strftime('%s','now'))`, addrS, fundS); err != nil {
		t.Fatal(err)
	}
	minted, _, _ := svc.econTotalsUnits(ctx, svc.db)
	_ = svc.upsertMetaUint(ctx, svc.db, metaTotalMintedUnits, minted+fundS)
	_ = svc.upsertMetaFloat(ctx, svc.db, metaTotalMintedHMC, UnitsToHMC(minted+fundS))

	// Build the HMC transfer (tier 1).
	transfer := TransferTx{
		TxType: "transfer_v1", From: addrS, To: addrR, AmountUnits: 500_000,
		FeeUnits: DefaultTransferMinFee, Nonce: 0, TimestampUnix: time.Now().Unix(),
		PubKeyEd25519: hex.EncodeToString(pubS),
	}
	transfer = signTransfer(t, transfer, privS)
	th, _ := transfer.HashHex()
	tier1, err := committedTransferTier([]pendingTransfer{{hash: th, tx: transfer}})
	if err != nil {
		t.Fatal(err)
	}

	// Build the order_create economy tx.
	body, err := svc.priceOrderCreateV1(ctx, []byte(`{"id":"ord-mix","reward_hmc":5,"target_solves":2,"difficulty_score":1,"ttl_sec":7200}`))
	if err != nil {
		t.Fatal(err)
	}
	bodyJSON, _ := json.Marshal(body)
	set := append(tier1, BlockTx{Kind: BlockTxOrderCreate, Body: bodyJSON})

	encoded, err := encodeCommittedSet(set)
	if err != nil {
		t.Fatal(err)
	}
	root, err := committedSetRoot(set)
	if err != nil {
		t.Fatal(err)
	}
	const blockTime = int64(1_700_000_000)
	b := &block.Block{Index: 5, Hash: "hash-mix", Timestamp: blockTime, TxSet: encoded, TxSetRoot: root}

	dbtx, _ := svc.db.BeginTx(ctx, nil)
	if err := svc.applyCommittedBlockTxs(ctx, dbtx, b); err != nil {
		_ = dbtx.Rollback()
		t.Fatalf("apply mixed committed set: %v", err)
	}
	if err := svc.checkEconomicInvariants(ctx, dbtx); err != nil {
		_ = dbtx.Rollback()
		t.Fatalf("invariants after mixed apply: %v", err)
	}
	if err := dbtx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Transfer leg applied.
	var balR uint64
	_ = svc.db.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address=?`, addrR).Scan(&balR)
	if balR != 500_000 {
		t.Fatalf("transfer receiver = %d, want 500000", balR)
	}
	// Order leg booked at block time.
	var status string
	var createdAt int64
	if err := svc.db.QueryRowContext(ctx, `SELECT status, created_at FROM tasks WHERE id='ord-mix'`).Scan(&status, &createdAt); err != nil {
		t.Fatalf("order not booked: %v", err)
	}
	if status != TaskStatusOpen || createdAt != blockTime {
		t.Fatalf("order row: status=%q created=%d want open/%d", status, createdAt, blockTime)
	}

	// Root mismatch still rejects the whole mixed block.
	bad := &block.Block{Index: 6, Hash: "hash-bad", Timestamp: blockTime, TxSet: encoded, TxSetRoot: "deadbeef"}
	dbtx2, _ := svc.db.BeginTx(ctx, nil)
	err = svc.applyCommittedBlockTxs(ctx, dbtx2, bad)
	_ = dbtx2.Rollback()
	if err == nil {
		t.Fatal("tampered root on mixed set must be rejected")
	}
}

// TestCommittedSetRootTransferContinuity confirms the typed committed-set root equals the step-2
// transfer-set root for a transfer-only set (merkle leaf stays each tx's identity hash), so the
// format change does not alter the header hash of a transfer-only block.
func TestCommittedSetRootTransferContinuity(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	addr, _ := addressFromPubKeyHex(hex.EncodeToString(pub))
	tx := TransferTx{TxType: "transfer_v1", From: addr, To: addr, AmountUnits: 1, FeeUnits: 1, Nonce: 0, TimestampUnix: 1, PubKeyEd25519: hex.EncodeToString(pub)}
	tx = signTransfer(t, tx, priv)
	h, _ := tx.HashHex()
	ordered := []pendingTransfer{{hash: h, tx: tx}}
	tier, _ := committedTransferTier(ordered)
	typedRoot, _ := committedSetRoot(tier)
	if typedRoot != txSetMerkleRoot(ordered) {
		t.Fatalf("typed root %q != step-2 transfer root %q", typedRoot, txSetMerkleRoot(ordered))
	}
}
