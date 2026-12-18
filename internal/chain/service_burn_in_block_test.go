package chain

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"testing"
)

func signServiceBurn(priv ed25519.PrivateKey, pubHex, cid, asset, from string, amountUnits uint64, memo string) ServiceBurnBody {
	msg := ServiceBurnCanonicalMessage(cid, asset, from, amountUnits, memo)
	sig := ed25519.Sign(priv, msg)
	return ServiceBurnBody{
		Asset: asset, From: from, AmountUnits: amountUnits, Memo: memo,
		PubKeyEd25519: pubHex, SigEd25519: hex.EncodeToString(sig),
	}
}

// TestEconomyInBlockActivePredicate locks the exported app-layer gate the audit-discount guard uses:
// false below the economy activation height, true at/above it.
func TestEconomyInBlockActivePredicate(t *testing.T) {
	ResetEconomyInBlockActivationHeightForTest()
	defer ResetEconomyInBlockActivationHeightForTest()
	svc, ctx, _ := newSUPTestChain(t, "")

	if svc.EconomyInBlockActive(ctx) {
		t.Fatal("want inactive below the height")
	}
	t.Setenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT", "1")
	ResetEconomyInBlockActivationHeightForTest()
	if !svc.EconomyInBlockActive(ctx) {
		t.Fatal("want active at/above the height")
	}
}

// TestSubmitServiceBurnV1RefusedBelowHeight proves the signed in-block submit refuses below the
// economy activation height (where the pool is never drained): nothing is enqueued and the caller is
// pointed at the synchronous out-of-band burn.
func TestSubmitServiceBurnV1RefusedBelowHeight(t *testing.T) {
	ResetTxSetActivationHeightForTest()
	ResetEconomyInBlockActivationHeightForTest()
	defer ResetEconomyInBlockActivationHeightForTest()
	svc, ctx, _ := newSUPTestChain(t, "")

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	addr, err := addressFromPubKeyHex(pubHex)
	if err != nil {
		t.Fatal(err)
	}
	if code, err := svc.MintSUP(ctx, addr, 10_000, "fund-sup"); err != nil {
		t.Fatalf("mint sup: %s %v", code, err)
	}
	// Activation height is NOT set → below the height.
	body := signServiceBurn(priv, pubHex, svc.ChainID(ctx), ServiceBurnAssetSUP, addr, 3000, "svc-sup")
	code, err := svc.SubmitServiceBurnV1(ctx, body)
	if err == nil || code != "economy_in_block_inactive" {
		t.Fatalf("want economy_in_block_inactive refusal, got code=%q err=%v", code, err)
	}
	var pending int
	_ = svc.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM economy_pool WHERE kind=?`, BlockTxServiceBurn).Scan(&pending)
	if pending != 0 {
		t.Fatalf("nothing should be enqueued below height, got %d", pending)
	}
}

// TestServiceBurnOwnerRidesInBlock proves the owner-signed SUP service burn rides in a block above
// the economy activation height: enqueue (no synchronous mutation), then the producer's committed
// set debits the holder's SUP and raises the burned counter when the block is mined.
func TestServiceBurnOwnerRidesInBlock(t *testing.T) {
	ResetTxSetActivationHeightForTest()
	ResetEconomyInBlockActivationHeightForTest()
	svc, ctx, node := newSUPTestChain(t, "")

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	addr, err := addressFromPubKeyHex(pubHex)
	if err != nil {
		t.Fatal(err)
	}
	if code, err := svc.MintSUP(ctx, addr, 10_000, "fund-sup"); err != nil { // synchronous (activation off)
		t.Fatalf("mint sup: %s %v", code, err)
	}
	cid := svc.ChainID(ctx)

	t.Setenv("HACKME_TXSET_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT", "1")
	ResetTxSetActivationHeightForTest()
	ResetEconomyInBlockActivationHeightForTest()
	defer ResetTxSetActivationHeightForTest()
	defer ResetEconomyInBlockActivationHeightForTest()

	body := signServiceBurn(priv, pubHex, cid, ServiceBurnAssetSUP, addr, 3000, "svc-sup")
	if code, err := svc.SubmitServiceBurnV1(ctx, body); err != nil || code != "" {
		t.Fatalf("submit: code=%q err=%v", code, err)
	}
	var pending int
	_ = svc.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM economy_pool WHERE status='pending' AND kind=?`, BlockTxServiceBurn).Scan(&pending)
	if pending != 1 {
		t.Fatalf("service burn pending = %d, want 1", pending)
	}
	// Not burned before inclusion.
	if st, _ := svc.SupAddressState(ctx, addr); st.BalanceSUPUnits != 10_000 {
		t.Fatalf("balance moved before inclusion: %d", st.BalanceSUPUnits)
	}

	m, err := svc.PoHTargetMod(ctx)
	if err != nil {
		t.Fatal(err)
	}
	n, e := firstPoHHit(m)
	if _, err := svc.AppendPoHBlock(ctx, node, n, e, 0, m, ""); err != nil {
		t.Fatalf("mine: %v", err)
	}

	if st, _ := svc.SupAddressState(ctx, addr); st.BalanceSUPUnits != 7000 {
		t.Fatalf("SUP after burn = %d, want 7000", st.BalanceSUPUnits)
	}
	if ec, _ := svc.SUPEconomics(ctx); ec.TotalBurnedSUP != UnitsToSUP(3000) {
		t.Fatalf("total burned SUP = %v, want %v", ec.TotalBurnedSUP, UnitsToSUP(3000))
	}
	_ = svc.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM economy_pool WHERE status='pending'`).Scan(&pending)
	if pending != 0 {
		t.Fatalf("economy_pool still pending = %d", pending)
	}
	if err := svc.ReserveEscrowSUPDiscount(ctx, "burn-replay-camp", addr, 7000); err != nil {
		t.Fatal(err)
	}
	if code, err := svc.SubmitServiceBurnV1(ctx, body); err != nil || code != "" {
		t.Fatalf("applied burn retry: code=%q err=%v", code, err)
	}
}

// TestServiceBurnApplier exercises applyServiceBurnV1 directly for both assets and the reject paths:
// a valid signed burn debits HMS and bumps the burned counter; a tampered signature soft-rejects; a
// replay of a committed burn is an idempotent skip (no double debit); an over-balance burn soft-rejects.
func TestServiceBurnApplier(t *testing.T) {
	ResetEconomyInBlockActivationHeightForTest()
	ctx := context.Background()
	svc, _, _ := newSUPTestChain(t, "")

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	addr, err := addressFromPubKeyHex(pubHex)
	if err != nil {
		t.Fatal(err)
	}
	// Hand-fund HMS directly (MintHMS needs mint-enabled plumbing the applier does not care about).
	if _, err := svc.db.ExecContext(ctx,
		`INSERT INTO accounts (address, balance_units, balance_hms_units, next_nonce, updated_at)
		 VALUES (?, 0, ?, 0, strftime('%s','now'))
		 ON CONFLICT(address) DO UPDATE SET balance_hms_units=excluded.balance_hms_units`,
		addr, uint64(5000)); err != nil {
		t.Fatal(err)
	}
	const blockIndex = uint64(5)
	cid := svc.ChainIDForIndex(ctx, blockIndex)

	hmsBal := func() uint64 {
		st, _ := svc.HmsAddressState(ctx, addr)
		return st.BalanceHMSUnits
	}
	burnedUnits := func() uint64 {
		u, _ := svc.metaUint(ctx, svc.db, metaHMSTotalBurnedUnits, 0)
		return u
	}

	// Tampered signature -> soft reject, no mutation.
	bad := signServiceBurn(priv, pubHex, cid, ServiceBurnAssetHMS, addr, 1000, "svc")
	bad.AmountUnits = 2000 // amount no longer matches the signed message
	dbtx, _ := svc.db.BeginTx(ctx, nil)
	applied, rej, err := svc.applyServiceBurnV1(ctx, dbtx, blockIndex, 1_700_000_000, bad)
	_ = dbtx.Rollback()
	if err != nil || applied || rej != "invalid_signature" {
		t.Fatalf("bad sig: applied=%v rej=%q err=%v", applied, rej, err)
	}

	// Over-balance -> soft reject.
	over := signServiceBurn(priv, pubHex, cid, ServiceBurnAssetHMS, addr, 999_999, "svc")
	dbtx, _ = svc.db.BeginTx(ctx, nil)
	applied, rej, err = svc.applyServiceBurnV1(ctx, dbtx, blockIndex, 1_700_000_000, over)
	_ = dbtx.Rollback()
	if err != nil || applied || rej != "insufficient_balance" {
		t.Fatalf("over-balance: applied=%v rej=%q err=%v", applied, rej, err)
	}

	// Valid HMS burn -> applied, debited, burned counter up.
	burnedBefore := burnedUnits()
	good := signServiceBurn(priv, pubHex, cid, ServiceBurnAssetHMS, addr, 1500, "svc")
	dbtx, _ = svc.db.BeginTx(ctx, nil)
	applied, rej, err = svc.applyServiceBurnV1(ctx, dbtx, blockIndex, 1_700_000_000, good)
	if err != nil || !applied || rej != "" {
		_ = dbtx.Rollback()
		t.Fatalf("valid burn: applied=%v rej=%q err=%v", applied, rej, err)
	}
	if err := dbtx.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := hmsBal(); got != 3500 {
		t.Fatalf("HMS after burn = %d, want 3500", got)
	}
	if got := burnedUnits(); got != burnedBefore+1500 {
		t.Fatalf("burned counter = %d, want %d", got, burnedBefore+1500)
	}

	// Replay the same signed burn -> idempotent skip, no second debit.
	dbtx, _ = svc.db.BeginTx(ctx, nil)
	applied, rej, err = svc.applyServiceBurnV1(ctx, dbtx, blockIndex, 1_700_000_000, good)
	if err != nil {
		_ = dbtx.Rollback()
		t.Fatalf("replay err: %v", err)
	}
	if applied || rej != "idempotent_replay" {
		_ = dbtx.Rollback()
		t.Fatalf("replay: applied=%v rej=%q, want false/idempotent_replay", applied, rej)
	}
	_ = dbtx.Commit()
	if got := hmsBal(); got != 3500 {
		t.Fatalf("HMS after replay = %d, want 3500 (no double debit)", got)
	}
}
