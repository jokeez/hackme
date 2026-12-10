package chain

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"hackme/internal/block"
)

// TestApplyCommittedBlockTxsMixed commits a block carrying BOTH an HMC transfer and an order_create
// under one tx_set_root, with the activation height forced on, and checks the typed apply path
// dispatches each kind: the transfer moves balances, the order is booked at block time, the single
// committed root covers the mixed set, and the economic invariant holds.
func TestApplyCommittedBlockTxsMixed(t *testing.T) {
	// Economy tier is only valid at/above the economy activation height; this block is index 5.
	t.Setenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT", "1")
	ResetTxSetActivationHeightForTest()
	ResetEconomyInBlockActivationHeightForTest()
	defer ResetEconomyInBlockActivationHeightForTest()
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

	// Build the HMC transfer (tier 1). Apply judges the timestamp against the
	// block, so the transfer has to sit inside that block's window.
	const blockTime = int64(1_700_000_000)
	transfer := TransferTx{
		TxType: "transfer_v1", From: addrS, To: addrR, AmountUnits: 500_000,
		FeeUnits: DefaultTransferMinFee, Nonce: 0, TimestampUnix: blockTime,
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

// TestAppendPoHBlockDrainsEconomyPool proves the producer drains the economy pool into the block:
// with both activations forced on, an enqueued order_create rides in the mined block's committed set,
// is booked at block time, and its pool entry is cleared.
func TestAppendPoHBlockDrainsEconomyPool(t *testing.T) {
	t.Setenv("HACKME_TXSET_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT", "1")
	ResetTxSetActivationHeightForTest()
	ResetEconomyInBlockActivationHeightForTest()
	defer ResetTxSetActivationHeightForTest()
	defer ResetEconomyInBlockActivationHeightForTest()
	ctx := context.Background()
	svc, _ := setupOrderService(t, 100_000_000_000)

	hash, err := svc.SubmitOrderCreateV1(ctx, []byte(`{"id":"ord-ride","reward_hmc":5,"target_solves":2,"difficulty_score":1,"ttl_sec":7200}`))
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	m, err := svc.PoHTargetMod(ctx)
	if err != nil {
		t.Fatal(err)
	}
	n, e := firstPoHHit(m)
	b, err := svc.AppendPoHBlock(ctx, "HMC-node", n, e, 0, m, "")
	if err != nil {
		t.Fatalf("mine: %v", err)
	}
	if len(b.TxSet) != 1 {
		t.Fatalf("block tx set = %d entries, want 1 (the order)", len(b.TxSet))
	}
	var bt BlockTx
	if err := json.Unmarshal(b.TxSet[0], &bt); err != nil {
		t.Fatal(err)
	}
	if bt.Kind != BlockTxOrderCreate {
		t.Fatalf("committed entry kind = %q, want %q", bt.Kind, BlockTxOrderCreate)
	}

	var status string
	var createdAt int64
	if err := svc.db.QueryRowContext(ctx, `SELECT status, created_at FROM tasks WHERE id='ord-ride'`).Scan(&status, &createdAt); err != nil {
		t.Fatalf("order not booked: %v", err)
	}
	if status != TaskStatusOpen || createdAt != b.Timestamp {
		t.Fatalf("order row: status=%q created=%d want open/%d", status, createdAt, b.Timestamp)
	}
	var poolN int
	_ = svc.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM economy_pool WHERE tx_hash=? AND status='pending'`, hash).Scan(&poolN)
	if poolN != 0 {
		t.Fatalf("economy_pool still has the pending entry after inclusion (n=%d)", poolN)
	}
}

// TestAppendPoHBlockCarriesHmsTransfer proves tier 2: with the tx-set activation forced on, a
// submitted HMS transfer rides in the mined block's committed set (kind hms_transfer_v1), settles
// HMS balances through the committed path (not the gated local pool drain), and clears the pool.
func TestAppendPoHBlockCarriesHmsTransfer(t *testing.T) {
	t.Setenv("HACKME_TXSET_ACTIVATION_HEIGHT", "1")
	ResetTxSetActivationHeightForTest()
	defer ResetTxSetActivationHeightForTest()
	ctx := context.Background()
	svc, addr, priv := hmsSettleWallet(t)

	pubR, _, _ := ed25519.GenerateKey(rand.Reader)
	addrR, _ := addressFromPubKeyHex(hex.EncodeToString(pubR))
	tx := hmsSettleTx(t, svc, addr, addrR, HMSToUnits(1), 0, priv)
	if txHash, _, err := svc.SubmitHmsTransferTx(ctx, tx); err != nil || txHash == "" {
		t.Fatalf("submit hms: hash=%q err=%v", txHash, err)
	}

	m, err := svc.PoHTargetMod(ctx)
	if err != nil {
		t.Fatal(err)
	}
	n, e := firstPoHHit(m)
	b, err := svc.AppendPoHBlock(ctx, "HMC-node", n, e, 0, m, "")
	if err != nil {
		t.Fatalf("mine: %v", err)
	}
	if len(b.TxSet) != 1 {
		t.Fatalf("block tx set = %d entries, want 1 (the HMS transfer)", len(b.TxSet))
	}
	var bt BlockTx
	_ = json.Unmarshal(b.TxSet[0], &bt)
	if bt.Kind != BlockTxHmsTransfer {
		t.Fatalf("committed entry kind = %q, want %q", bt.Kind, BlockTxHmsTransfer)
	}
	var balR uint64
	_ = svc.db.QueryRowContext(ctx, `SELECT COALESCE(balance_hms_units,0) FROM accounts WHERE address=?`, addrR).Scan(&balR)
	if balR != HMSToUnits(1) {
		t.Fatalf("hms receiver = %d, want %d", balR, HMSToUnits(1))
	}
	var poolN int
	_ = svc.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM hms_tx_pool WHERE status='pending'`).Scan(&poolN)
	if poolN != 0 {
		t.Fatalf("hms pool still has %d pending after inclusion", poolN)
	}
}

// TestCommittedSetRootBindsSignature confirms the committed-set merkle leaf binds the FULL signed
// envelope: changing only the signature (same signing payload) changes the root. The block hash
// commits only tx_set_root, so this is what stops an in-flight signature swap from keeping the root
// while a follower skips a transfer the producer settled.
func TestCommittedSetRootBindsSignature(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	addr, _ := addressFromPubKeyHex(hex.EncodeToString(pub))
	tx := TransferTx{TxType: "transfer_v1", From: addr, To: addr, AmountUnits: 1, FeeUnits: 1, Nonce: 0, TimestampUnix: 1, PubKeyEd25519: hex.EncodeToString(pub)}
	tx = signTransfer(t, tx, priv)
	h, _ := tx.HashHex()
	tier, _ := committedTransferTier([]pendingTransfer{{hash: h, tx: tx}})
	root1, err := committedSetRoot(tier)
	if err != nil {
		t.Fatal(err)
	}
	// Same payload, mangled signature -> same tx.HashHex (payload) but a different committed root.
	bad := tx
	bad.SigEd25519 = "00" + tx.SigEd25519[2:]
	tierBad, _ := committedTransferTier([]pendingTransfer{{hash: h, tx: bad}})
	root2, err := committedSetRoot(tierBad)
	if err != nil {
		t.Fatal(err)
	}
	if root1 == root2 {
		t.Fatal("committed root did not change when the signature changed — signature not bound")
	}
}

// TestCommittedSetRootRejectsDuplicate confirms a set with a duplicated entry is rejected (CVE-2012-2459
// shape: the shared tree would otherwise accept an appended duplicate of the last leaf with the same root).
func TestCommittedSetRootRejectsDuplicate(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	addr, _ := addressFromPubKeyHex(hex.EncodeToString(pub))
	tx := TransferTx{TxType: "transfer_v1", From: addr, To: addr, AmountUnits: 1, FeeUnits: 1, Nonce: 0, TimestampUnix: 1, PubKeyEd25519: hex.EncodeToString(pub)}
	tx = signTransfer(t, tx, priv)
	h, _ := tx.HashHex()
	tier, _ := committedTransferTier([]pendingTransfer{{hash: h, tx: tx}, {hash: h, tx: tx}})
	if _, err := committedSetRoot(tier); err == nil {
		t.Fatal("duplicate committed entry accepted, want rejection")
	}
}

// TestTruncateCommittedSetToBudget proves the producer bounds a block's committed set under the
// byte budget (keeping it fetchable under the 8 MiB p2p limit): small leading entries are all kept,
// and large trailing entries spill once the budget is reached, with the kept prefix within budget.
func TestTruncateCommittedSetToBudget(t *testing.T) {
	pad := make([]byte, 900*1024) // ~0.9 MiB each
	for i := range pad {
		pad[i] = 'x'
	}
	big, _ := json.Marshal(map[string]string{"m": string(pad)})

	var set []BlockTx
	// Two tiny transfer entries first (must always survive truncation).
	set = append(set, BlockTx{Kind: BlockTxTransfer, Body: json.RawMessage(`{"a":1}`)})
	set = append(set, BlockTx{Kind: BlockTxTransfer, Body: json.RawMessage(`{"a":2}`)})
	// Ten ~0.9 MiB order bodies (~9 MiB total) — well over the 6 MiB budget.
	for i := 0; i < 10; i++ {
		set = append(set, BlockTx{Kind: BlockTxOrderCreate, Body: json.RawMessage(big)})
	}

	kept, err := truncateCommittedSetToBudget(set)
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) >= len(set) {
		t.Fatalf("expected truncation, kept %d of %d", len(kept), len(set))
	}
	if kept[0].Kind != BlockTxTransfer || kept[1].Kind != BlockTxTransfer {
		t.Fatal("leading transfer entries must be kept (prioritized over the economy tier)")
	}
	// The kept prefix must re-encode within budget.
	total := 2
	for _, bt := range kept {
		raw, _ := json.Marshal(bt)
		total += len(raw) + 1
	}
	if total > maxCommittedSetBytes {
		t.Fatalf("kept prefix %d bytes exceeds budget %d", total, maxCommittedSetBytes)
	}
}

// TestLoadPendingEconomyTxsByteBound verifies the producer bounds the bytes it pulls out of
// economy_pool per block build AND loads in canonical tx_hash order. With a backlog far larger than
// maxEconomyLoadBytes it loads only a prefix up to the byte budget (the pre-fix 512-row cap could
// materialize ~512 MiB under s.mu), and the prefix is the lowest-HashHex entries in ascending order
// (== orderBlockTxs / commit order), independent of insertion order.
func TestLoadPendingEconomyTxsByteBound(t *testing.T) {
	ctx := context.Background()
	svc, _ := setupOrderService(t, 1_000_000)

	const (
		nRows    = 40
		bodySize = 512 << 10 // 0.5 MiB each => ~20 MiB backlog, well past the 8 MiB cap
	)
	pad := strings.Repeat("a", bodySize)
	// Distinct bodies keyed by their REAL HashHex (as production does), inserted in reverse index
	// order so DB insertion order is not the hash order the loader must return.
	for i := nRows - 1; i >= 0; i-- {
		body := fmt.Sprintf(`{"n":%d,"pad":"%s"}`, i, pad)
		bt := BlockTx{Kind: BlockTxOrderCreate, Body: json.RawMessage(body)}
		if _, err := svc.db.ExecContext(ctx,
			`INSERT INTO economy_pool (tx_hash, kind, body_json, from_address, received_at, status, reject_code)
			 VALUES (?, ?, ?, '', 0, 'pending', '')`,
			bt.HashHex(), BlockTxOrderCreate, body); err != nil {
			t.Fatal(err)
		}
	}

	got, err := svc.loadPendingEconomyTxs(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) >= nRows {
		t.Fatalf("load not bounded: got %d entries, backlog was %d", len(got), nRows)
	}
	var loaded int
	for _, bt := range got {
		loaded += len(bt.Body)
	}
	// It must load up to (and just past) the budget, not stop short of a full block's worth.
	if loaded < maxEconomyLoadBytes {
		t.Fatalf("loaded %d bytes, expected to reach the %d budget", loaded, maxEconomyLoadBytes)
	}
	// And it must not overshoot by more than one extra entry past the crossing one.
	if loaded > maxEconomyLoadBytes+2*(bodySize+32) {
		t.Fatalf("loaded %d bytes overshoots budget %d too far", loaded, maxEconomyLoadBytes)
	}
	// The loaded prefix must be in strictly ascending HashHex order (canonical commit order),
	// regardless of insertion order — this is what makes the bounded prefix equal the kept prefix.
	for i := 1; i < len(got); i++ {
		if got[i-1].HashHex() >= got[i].HashHex() {
			t.Fatalf("entries not in ascending hash order at %d: %s >= %s", i, got[i-1].HashHex(), got[i].HashHex())
		}
	}
}
