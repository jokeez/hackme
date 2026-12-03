package chain

import (
	"context"
	"math"
	"path/filepath"
	"testing"

	"hackme/internal/store"
)

// Circulating must be what accounts hold plus the order escrow, never
// minted-burned. The pre-v2 order path books burns that debit no balance
// (order_tasks.go), so minted-burned under-reports the coin that exists; on
// mainnet it did so by 61.48985163 HMC. This pins the definition so the figure
// cannot quietly go back to the counters.
func TestEconomicsCirculatingCountsBalancesNotCounters(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "chain.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := New(db)
	if _, _, err := svc.InitGenesis(ctx, "HMC-testnode"); err != nil {
		t.Fatal(err)
	}

	// Make the books balance first: one account holding every minted unit minus
	// what sits in escrow. A synthetic fixture with unbacked balances would make
	// the delta assertion below meaningless.
	mintedUnits, burnedUnits, err := svc.econTotalsUnits(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	const escrowUnits = 475000000
	if mintedUnits <= escrowUnits+burnedUnits {
		t.Fatalf("genesis minted too little to run this fixture: %d", mintedUnits)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM accounts`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO accounts (address, balance_units, next_nonce, updated_at)
		 VALUES (?, ?, 0, strftime('%s','now'))`,
		"HMC-aaaaaaaaaaaaaaaa", mintedUnits-burnedUnits-escrowUnits); err != nil {
		t.Fatal(err)
	}
	if err := svc.upsertMetaUint(ctx, db, metaOrderEscrowUnits, escrowUnits); err != nil {
		t.Fatal(err)
	}

	// A counter-only burn: the counter moves, no balance does. This is exactly
	// what the v1 order path did and what made the published figure wrong.
	const phantom = 6148985163 // the real mainnet delta, to the unit
	if err := svc.upsertMetaUint(ctx, db, metaTotalBurnedUnits, burnedUnits+phantom); err != nil {
		t.Fatal(err)
	}

	ec, err := svc.Economics(ctx)
	if err != nil {
		t.Fatal(err)
	}

	var heldUnits uint64
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(SUM(balance_units),0) FROM accounts`).Scan(&heldUnits); err != nil {
		t.Fatal(err)
	}
	wantCirc := UnitsToHMC(heldUnits + escrowUnits)
	if math.Abs(ec.Circulating-wantCirc) > 1e-9 {
		t.Fatalf("circulating = %.8f, want balances+escrow = %.8f", ec.Circulating, wantCirc)
	}

	counterFigure := UnitsToHMC(mintedUnits) - UnitsToHMC(burnedUnits+phantom)
	if math.Abs(ec.Circulating-counterFigure) < 1e-9 {
		t.Fatalf("circulating still equals minted-burned (%.8f): the counter-only burn is being published again", counterFigure)
	}
	if math.Abs(ec.CounterDelta-UnitsToHMC(phantom)) > 1e-9 {
		t.Fatalf("supply_counter_delta_hmc = %.8f, want %.8f", ec.CounterDelta, UnitsToHMC(phantom))
	}
	if math.Abs((ec.Circulating-ec.CounterDelta)-counterFigure) > 1e-9 {
		t.Fatalf("delta does not reconcile: %.8f - %.8f != %.8f", ec.Circulating, ec.CounterDelta, counterFigure)
	}

	// The raw counters must still be published untouched.
	if math.Abs(ec.TotalMinted-UnitsToHMC(mintedUnits)) > 1e-9 {
		t.Fatalf("total_minted_hmc was altered: %.8f", ec.TotalMinted)
	}
	if math.Abs(ec.TotalBurned-UnitsToHMC(burnedUnits+phantom)) > 1e-9 {
		t.Fatalf("total_burned_hmc was altered: %.8f", ec.TotalBurned)
	}
}
