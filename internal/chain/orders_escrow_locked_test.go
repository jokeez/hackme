package chain

import (
	"context"
	"path/filepath"
	"testing"

	"hackme/internal/store"
)

func TestOrdersEscrowLockedUnitsIncludesOpenHunt(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "escrow-locked.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := New(db)
	addr := "HMC-1234567890123456"
	if _, _, err := svc.InitGenesis(ctx, addr); err != nil {
		t.Fatal(err)
	}
	preFundEscrow(t, ctx, db, addr, 40.0)

	before, err := svc.OrdersEscrowLockedUnits(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenHuntEscrow(ctx, "lock-hunt-1", 20.0, 100); err != nil {
		t.Fatal(err)
	}
	after, err := svc.OrdersEscrowLockedUnits(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after <= before {
		t.Fatalf("locked units did not rise: before=%d after=%d", before, after)
	}
	hmc, units, err := svc.OrdersEscrowLockedHMC(ctx)
	if err != nil || units != after || hmc <= 0 {
		t.Fatalf("hmc=%v units=%d err=%v", hmc, units, err)
	}
}

func TestOrdersEscrowLockedUnitsForPayerIgnoresOtherTenants(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "escrow-locked-payer.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := New(db)
	addr := "HMC-1234567890123456"
	if _, _, err := svc.InitGenesis(ctx, addr); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO fuzz_campaign_escrow
		(campaign_id, budget_units, runs_pool_units, bounty_pool_units, budget_runs, per_run_units, status, created_at, payer_address)
		VALUES ('payer-a', 100, 20, 80, 10, 2, 'open', 1, 'HMC-aaaaaaaaaaaaaaaa'),
		       ('payer-b', 100, 20, 80, 10, 2, 'open', 1, 'HMC-bbbbbbbbbbbbbbbb')`); err != nil {
		t.Fatal(err)
	}
	got, err := svc.OrdersEscrowLockedUnitsForPayer(ctx, "HMC-aaaaaaaaaaaaaaaa")
	if err != nil {
		t.Fatal(err)
	}
	if got != 100 {
		t.Fatalf("payer locked=%d want 100", got)
	}
	other, err := svc.OrdersEscrowLockedUnitsForPayer(ctx, "HMC-cccccccccccccccc")
	if err != nil {
		t.Fatal(err)
	}
	if other != 0 {
		t.Fatalf("unknown payer locked=%d want 0", other)
	}
}
