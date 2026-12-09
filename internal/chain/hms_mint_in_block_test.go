package chain

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"
)

func TestHmsMintRidesInBlock(t *testing.T) {
	// Setup mints the starter HMS synchronously (activation off), then turn activation on.
	ResetTxSetActivationHeightForTest()
	ResetEconomyInBlockActivationHeightForTest()
	ctx := context.Background()
	svc, _, _ := hmsSettleWallet(t)

	t.Setenv("HACKME_TXSET_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT", "1")
	ResetTxSetActivationHeightForTest()
	ResetEconomyInBlockActivationHeightForTest()
	defer ResetTxSetActivationHeightForTest()
	defer ResetEconomyInBlockActivationHeightForTest()

	pubX, _, _ := ed25519.GenerateKey(rand.Reader)
	addrX, _ := addressFromPubKeyHex(hex.EncodeToString(pubX))

	// Admin path at/above the height only enqueues a candidate.
	if code, err := svc.MintHMS(ctx, addrX, HMSToUnits(2), "mint-x"); err != nil || code != "" {
		t.Fatalf("MintHMS enqueue: code=%q err=%v", code, err)
	}
	var pending int
	_ = svc.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM economy_pool WHERE kind=? AND status='pending'`, BlockTxHmsMint).Scan(&pending)
	if pending != 1 {
		t.Fatalf("economy_pool mint pending = %d, want 1", pending)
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
		t.Fatalf("block tx set = %d, want 1 (the mint)", len(b.TxSet))
	}
	var bt BlockTx
	_ = json.Unmarshal(b.TxSet[0], &bt)
	if bt.Kind != BlockTxHmsMint {
		t.Fatalf("committed entry kind = %q, want %q", bt.Kind, BlockTxHmsMint)
	}
	var balX uint64
	_ = svc.db.QueryRowContext(ctx, `SELECT COALESCE(balance_hms_units,0) FROM accounts WHERE address=?`, addrX).Scan(&balX)
	if balX != HMSToUnits(2) {
		t.Fatalf("minted HMS balance = %d, want %d", balX, HMSToUnits(2))
	}
	var poolN int
	_ = svc.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM economy_pool WHERE status='pending'`).Scan(&poolN)
	if poolN != 0 {
		t.Fatalf("economy_pool still has %d pending after inclusion", poolN)
	}
}

func TestHmsMintCapAndIdempotency(t *testing.T) {
	ResetEconomyInBlockActivationHeightForTest()
	ctx := context.Background()
	svc, _, _ := hmsSettleWallet(t) // 5 HMS already minted, cap 21M

	pubX, _, _ := ed25519.GenerateKey(rand.Reader)
	addrX, _ := addressFromPubKeyHex(hex.EncodeToString(pubX))

	// Cap breach -> hard block error.
	dbtx, _ := svc.db.BeginTx(ctx, nil)
	_, _, err := svc.applyHmsMintV1(ctx, dbtx, 5, 1_700_000_000, HmsMintBody{To: addrX, AmountUnits: HMSToUnits(21_000_000), Memo: "over"})
	_ = dbtx.Rollback()
	if !errors.Is(err, ErrHmsMintCapExceeded) {
		t.Fatalf("cap breach: want ErrHmsMintCapExceeded, got %v", err)
	}

	// First apply books; identical body replays as a no-op skip.
	body := HmsMintBody{To: addrX, AmountUnits: HMSToUnits(1), Memo: "dup"}
	dbtx2, _ := svc.db.BeginTx(ctx, nil)
	applied, _, err := svc.applyHmsMintV1(ctx, dbtx2, 5, 1_700_000_000, body)
	if err != nil || !applied {
		_ = dbtx2.Rollback()
		t.Fatalf("first mint: applied=%v err=%v", applied, err)
	}
	if err := dbtx2.Commit(); err != nil {
		t.Fatal(err)
	}
	dbtx3, _ := svc.db.BeginTx(ctx, nil)
	applied2, rej, err := svc.applyHmsMintV1(ctx, dbtx3, 6, 1_700_000_100, body)
	_ = dbtx3.Rollback()
	if err != nil || applied2 || rej != "idempotent_replay" {
		t.Fatalf("replay: applied=%v rej=%q err=%v, want false/idempotent_replay/nil", applied2, rej, err)
	}
}

// TestProducerExcludesOverCapMint proves the producer-side guard: a pending mint candidate that
// would breach the supply cap is dropped from the economy tier and marked rejected in the pool, so
// block production advances instead of hard-failing on it every round (the import path still hard-
// rejects such a block). A fitting candidate in the same tier is kept.
func TestProducerExcludesOverCapMint(t *testing.T) {
	ResetTxSetActivationHeightForTest()
	ResetEconomyInBlockActivationHeightForTest()
	ctx := context.Background()
	svc, _, _ := hmsSettleWallet(t) // 5 HMS minted, cap 21M

	t.Setenv("HACKME_TXSET_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT", "1")
	ResetTxSetActivationHeightForTest()
	ResetEconomyInBlockActivationHeightForTest()
	defer ResetTxSetActivationHeightForTest()
	defer ResetEconomyInBlockActivationHeightForTest()

	// Tighten the cap to minted+3 HMS: a 2-HMS mint fits but a 5-HMS mint breaches, in either tier
	// order (minted+2<=cap keep; minted+5 or (minted+2)+5 >cap reject).
	mintedU, err := svc.hmsTotalMintedUnits(ctx, svc.db)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.upsertMetaUint(ctx, svc.db, metaHMSMaxSupplyUnits, mintedU+HMSToUnits(3)); err != nil {
		t.Fatal(err)
	}
	pubF, _, _ := ed25519.GenerateKey(rand.Reader)
	addrFit, _ := addressFromPubKeyHex(hex.EncodeToString(pubF))
	pubO, _, _ := ed25519.GenerateKey(rand.Reader)
	addrOver, _ := addressFromPubKeyHex(hex.EncodeToString(pubO))

	// Insert both directly (bypassing the submit-time cap refusal) to simulate a candidate that was
	// valid at submit but became over-cap before its block.
	insert := func(to string, amt uint64, memo string) string {
		body := HmsMintBody{To: to, AmountUnits: amt, Memo: memo}
		bj, _ := json.Marshal(body)
		bt := BlockTx{Kind: BlockTxHmsMint, Body: bj}
		h := bt.HashHex()
		if _, err := svc.db.ExecContext(ctx,
			`INSERT INTO economy_pool (tx_hash, kind, body_json, from_address, received_at, status, reject_code)
			 VALUES (?,?,?,'',?, 'pending', '')`, h, BlockTxHmsMint, string(bj), 1_700_000_000); err != nil {
			t.Fatal(err)
		}
		return h
	}
	_ = insert(addrFit, HMSToUnits(2), "fit")
	hOver := insert(addrOver, HMSToUnits(5), "over")

	tier, err := svc.economyTier(ctx)
	if err != nil {
		t.Fatalf("economyTier: %v", err)
	}
	if len(tier) != 1 || tier[0].Kind != BlockTxHmsMint {
		t.Fatalf("tier = %d entries, want 1 HMS mint (the fitting one)", len(tier))
	}
	var fitBody HmsMintBody
	_ = json.Unmarshal(tier[0].Body, &fitBody)
	if fitBody.To != addrFit {
		t.Fatalf("kept mint to=%q, want the fitting one %q", fitBody.To, addrFit)
	}
	var st, rc string
	_ = svc.db.QueryRowContext(ctx, `SELECT status, reject_code FROM economy_pool WHERE tx_hash=?`, hOver).Scan(&st, &rc)
	if st != "rejected" || rc != "cap_exceeded" {
		t.Fatalf("over-cap pool row = (%q,%q), want (rejected, cap_exceeded)", st, rc)
	}

	// Block production advances (no hard cap error) and commits only the fitting mint.
	m, err := svc.PoHTargetMod(ctx)
	if err != nil {
		t.Fatal(err)
	}
	n, e := firstPoHHit(m)
	b, err := svc.AppendPoHBlock(ctx, "HMC-node", n, e, 0, m, "")
	if err != nil {
		t.Fatalf("mine with over-cap candidate present: %v", err)
	}
	if len(b.TxSet) != 1 {
		t.Fatalf("committed set = %d, want 1 (only the fitting mint)", len(b.TxSet))
	}
}
