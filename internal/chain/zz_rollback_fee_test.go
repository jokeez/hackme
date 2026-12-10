package chain

import (
	"errors"
	"testing"

	"hackme/internal/fuzzescrow"
)

// A create that fails after the escrow opened must cost the customer nothing (escrow + v2 fee).
func TestRollbackUnstartedFuzzEscrowRefundsV2Fee(t *testing.T) {
	c := newFeeTestChain(t, "1", 200, HMCToUnits(20))
	supBurned := func() uint64 { v, _ := c.svc.metaUint(c.ctx, c.db, metaSUPTotalBurnedUnits, 0); return v }
	h0, s0, d0, b0 := c.balances(t)
	sb0 := supBurned()
	if _, err := c.svc.OpenFuzzEscrowWithFee(c.ctx, "rb-hmc", 100, 100, fuzzescrow.EscrowSplit2080, "HMC"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.svc.OpenFuzzEscrowWithFee(c.ctx, "rb-sup", 100, 100, fuzzescrow.EscrowSplit5050, "SUP"); err != nil {
		t.Fatal(err)
	}
	h1, _, d1, b1 := c.balances(t)
	if h1 >= h0 || d1 <= d0 || b1 <= b0 {
		t.Fatalf("open did not charge: wallet %d->%d dev %d->%d burned %d->%d", h0, h1, d0, d1, b0, b1)
	}
	for _, id := range []string{"rb-hmc", "rb-sup"} {
		if err := c.svc.RollbackUnstartedFuzzEscrow(c.ctx, id); err != nil {
			t.Fatalf("rollback %s: %v", id, err)
		}
	}
	h2, s2, d2, b2 := c.balances(t)
	if h2 != h0 || s2 != s0 || d2 != d0 || b2 != b0 || supBurned() != sb0 {
		t.Fatalf("not fully undone: HMC %d->%d SUP %d->%d dev %d->%d burned %d->%d supBurned %d->%d",
			h0, h2, s0, s2, d0, d2, b0, b2, sb0, supBurned())
	}
	var n int
	_ = c.db.QueryRow(`SELECT COUNT(*) FROM fuzz_campaign_escrow WHERE campaign_id IN ('rb-hmc','rb-sup')`).Scan(&n)
	if n != 0 {
		t.Fatalf("escrow rows left: %d", n)
	}
	// The same id can be created again (SUP fee ref no longer blocks it), including
	// two rollbacks in the same second. The revert key used to be a timestamp.
	for i := 0; i < 3; i++ {
		if _, err := c.svc.OpenFuzzEscrowWithFee(c.ctx, "rb-sup", 100, 100, fuzzescrow.EscrowSplit5050, "SUP"); err != nil {
			t.Fatalf("re-create %d: %v", i, err)
		}
		if err := c.svc.RollbackUnstartedFuzzEscrow(c.ctx, "rb-sup"); err != nil {
			t.Fatalf("re-rollback %d: %v", i, err)
		}
	}
}

func TestRollbackAboveHeightRestoresV2FeeInsideBlock(t *testing.T) {
	activateEconomyForTest(t)
	c := newFeeTestChain(t, "1", 200, HMCToUnits(20))
	supBurned := func() uint64 { v, _ := c.svc.metaUint(c.ctx, c.db, metaSUPTotalBurnedUnits, 0); return v }
	h0, s0, d0, b0 := c.balances(t)
	sb0 := supBurned()
	if _, err := c.svc.OpenFuzzEscrowWithFee(c.ctx, "rb-hmc", 100, 100, fuzzescrow.EscrowSplit2080, "HMC"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.svc.OpenFuzzEscrowWithFee(c.ctx, "rb-sup", 100, 100, fuzzescrow.EscrowSplit5050, "SUP"); err != nil {
		t.Fatal(err)
	}
	h1, s1, d1, b1 := c.balances(t)
	sb1 := supBurned()
	for _, id := range []string{"rb-hmc", "rb-sup"} {
		if err := c.svc.RollbackUnstartedFuzzEscrow(c.ctx, id); err != nil {
			t.Fatalf("rollback %s: %v", id, err)
		}
	}
	h2, s2, d2, b2 := c.balances(t)
	if h2 != h1 || s2 != s1 || d2 != d1 || b2 != b1 || supBurned() != sb1 {
		t.Fatalf("rollback moved balances before the block: HMC %d->%d SUP %d->%d dev %d->%d burned %d->%d supBurned %d->%d",
			h1, h2, s1, s2, d1, d2, b1, b2, sb1, supBurned())
	}
	txs := pendingEconomyTxs(t, c.db)
	applyBlockTxs(t, c.svc, c.db, txs)
	h3, s3, d3, b3 := c.balances(t)
	if h3 != h0 || s3 != s0 || d3 != d0 || b3 != b0 || supBurned() != sb0 {
		t.Fatalf("block undo incomplete: HMC %d->%d SUP %d->%d dev %d->%d burned %d->%d supBurned %d->%d",
			h0, h3, s0, s3, d0, d3, b0, b3, sb0, supBurned())
	}
	var closes []BlockTx
	for _, bt := range txs {
		if bt.Kind == BlockTxFuzzEscrowClose {
			closes = append(closes, bt)
		}
	}
	applyBlockTxs(t, c.svc, c.db, closes)
	h4, s4, d4, b4 := c.balances(t)
	if h4 != h0 || s4 != s0 || d4 != d0 || b4 != b0 || supBurned() != sb0 {
		t.Fatalf("replay paid again: HMC %d SUP %d dev %d burned %d supBurned %d", h4, s4, d4, b4, supBurned())
	}
}

// Once anything was paid the escrow cannot be undone as if unopened.
func TestRollbackRefusedAfterPayout(t *testing.T) {
	c := newFeeTestChain(t, "1", 200, HMCToUnits(20))
	if _, err := c.svc.OpenFuzzEscrowWithFee(c.ctx, "rb-paid", 100, 100, fuzzescrow.EscrowSplit2080, "HMC"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.svc.PayFuzzRun(c.ctx, "rb-paid", "HMC-1111111111111111"); err != nil {
		t.Fatal(err)
	}
	if err := c.svc.RollbackUnstartedFuzzEscrow(c.ctx, "rb-paid"); !errors.Is(err, ErrFuzzEscrowStarted) {
		t.Fatalf("want ErrFuzzEscrowStarted, got %v", err)
	}
}
