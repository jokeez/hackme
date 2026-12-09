package chain

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"testing"
)

func TestSupBurnFeeRidesInBlock(t *testing.T) {
	ResetTxSetActivationHeightForTest()
	ResetEconomyInBlockActivationHeightForTest()
	withPublicTestProduct(t)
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
	if code, err := svc.MintSUP(ctx, addr, 10_000, "fund"); err != nil { // synchronous (activation off)
		t.Fatalf("fund: %s %v", code, err)
	}
	cid := svc.ChainID(ctx)

	t.Setenv("HACKME_TXSET_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT", "1")
	ResetTxSetActivationHeightForTest()
	ResetEconomyInBlockActivationHeightForTest()
	defer ResetTxSetActivationHeightForTest()
	defer ResetEconomyInBlockActivationHeightForTest()

	b := signFee(svc, priv, pubHex, cid, addr, 3000, testPublicSUPProduct, "order-1")
	if code, err := svc.BurnSUPForFee(ctx, b); err != nil || code != "" {
		t.Fatalf("burn enqueue: code=%q err=%v", code, err)
	}
	var pending int
	_ = svc.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM economy_pool WHERE status='pending' AND kind=?`, BlockTxSupBurnFee).Scan(&pending)
	if pending != 1 {
		t.Fatalf("burn pending = %d, want 1", pending)
	}
	// Not burned yet.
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
		t.Fatalf("SUP balance after burn = %d, want 7000", st.BalanceSUPUnits)
	}
	if ec, _ := svc.SUPEconomics(ctx); ec.TotalBurnedSUP != UnitsToSUP(3000) {
		t.Fatalf("total burned = %v, want %v", ec.TotalBurnedSUP, UnitsToSUP(3000))
	}
	_ = svc.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM economy_pool WHERE status='pending'`).Scan(&pending)
	if pending != 0 {
		t.Fatalf("economy_pool still pending = %d", pending)
	}
}

func TestServiceBurnsRefuseAboveHeight(t *testing.T) {
	ResetEconomyInBlockActivationHeightForTest()
	svc, ctx, _ := newSUPTestChain(t, "")

	t.Setenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT", "1")
	ResetEconomyInBlockActivationHeightForTest()
	defer ResetEconomyInBlockActivationHeightForTest()

	if code, err := svc.BurnSUPForService(ctx, "", 100, "svc"); err != ErrServiceBurnInBlockRequired || code != "sup_burn_in_block_required" {
		t.Fatalf("service SUP burn: code=%q err=%v", code, err)
	}
	if code, err := svc.BurnHMSForService(ctx, "HMC-testnode", 100, "svc"); err != ErrServiceBurnInBlockRequired || code != "hms_burn_in_block_required" {
		t.Fatalf("service HMS burn: code=%q err=%v", code, err)
	}
}
