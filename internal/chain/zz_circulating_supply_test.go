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

	// Campaign escrow is the second pool the chain holds. Funding a campaign
	// debits accounts but never touches the order counter, so a figure that
	// omits it reports the funded amount as coin that vanished. One closed row
	// too: its remainder has already been refunded into an account, so counting
	// it here would publish the same coin twice.
	const openCampaignUnits = 1800000000
	if _, err := db.ExecContext(ctx,
		`INSERT INTO fuzz_campaign_escrow
		 (campaign_id, budget_units, runs_pool_units, bounty_pool_units, runs_paid_units,
		  bounty_paid_units, runs_done, budget_runs, per_run_units, status, created_at)
		 VALUES ('camp-open', ?, ?, ?, 0, 0, 0, 10, ?, 'open', 1),
		        ('camp-closed', 500000000, 100000000, 400000000, 0, 0, 0, 10, 10000000, 'closed', 1)`,
		openCampaignUnits, openCampaignUnits/2, openCampaignUnits/2, openCampaignUnits/10); err != nil {
		t.Fatal(err)
	}
	// Keep the books balanced: the open campaign's units were debited from the
	// account when it was funded.
	if _, err := db.ExecContext(ctx,
		`UPDATE accounts SET balance_units = balance_units - ? WHERE address = ?`,
		openCampaignUnits, "HMC-aaaaaaaaaaaaaaaa"); err != nil {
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
	wantCirc := UnitsToHMC(heldUnits + escrowUnits + openCampaignUnits)
	if math.Abs(ec.Circulating-wantCirc) > 1e-9 {
		t.Fatalf("circulating = %.8f, want balances+order escrow+open campaign escrow = %.8f", ec.Circulating, wantCirc)
	}
	// The closed row must not be in it. Without this the figure double-counts a
	// refunded campaign, which is the opposite error and just as wrong.
	if math.Abs(ec.Circulating-UnitsToHMC(heldUnits+escrowUnits+openCampaignUnits+500000000)) < 1e-9 {
		t.Fatal("circulating counts a closed campaign's escrow: that coin is already back in an account")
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

// The HMS market escrow is the third pool the chain holds against paid storage.
// It is written by hms_market_payment.go but was not counted in circulating, so a
// nonzero pool would read as supply drift. This pins it into the figure.
func TestCirculatingIncludesHMSMarketEscrow(t *testing.T) {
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
	before, err := svc.circulatingUnits(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	const hms = 6148985163
	if err := svc.upsertMetaUint(ctx, db, metaHMSMarketEscrowUnits, hms); err != nil {
		t.Fatal(err)
	}
	after, err := svc.circulatingUnits(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if after != before+hms {
		t.Fatalf("circulating must include hms market escrow: before=%d after=%d (want +%d)", before, after, hms)
	}
}
