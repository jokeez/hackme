package chain

import (
	"context"
	"path/filepath"
	"testing"

	"hackme/internal/store"
)

func TestReverseV1PhantomBurnOnceAtHeight(t *testing.T) {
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
	_, burned, err := svc.econTotalsUnits(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.upsertMetaUint(ctx, db, metaTotalBurnedUnits, burned+v1PhantomBurnUnits); err != nil {
		t.Fatal(err)
	}
	if err := svc.upsertMetaFloat(ctx, db, metaTotalBurnedHMC, UnitsToHMC(burned+v1PhantomBurnUnits)); err != nil {
		t.Fatal(err)
	}
	if err := svc.upsertMetaUint(ctx, db, metaV1PhantomBurnBooked, 1); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HACKME_PHANTOM_BURN_REVERSAL_HEIGHT", "50")
	ResetPhantomBurnReversalHeightForTest()
	defer ResetPhantomBurnReversalHeightForTest()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.reverseV1PhantomBurnTx(ctx, tx, 49); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	_, got, err := svc.econTotalsUnits(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if got != burned+v1PhantomBurnUnits {
		t.Fatalf("below height burned = %d, want %d", got, burned+v1PhantomBurnUnits)
	}

	tx, err = db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.reverseV1PhantomBurnTx(ctx, tx, 50); err != nil {
		t.Fatal(err)
	}
	if err := svc.reverseV1PhantomBurnTx(ctx, tx, 51); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	_, got, err = svc.econTotalsUnits(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if got != burned {
		t.Fatalf("after reversal burned = %d, want %d", got, burned)
	}
	flag, err := svc.metaUint(ctx, db, metaV1PhantomBurnReversed, 0)
	if err != nil {
		t.Fatal(err)
	}
	if flag != 1 {
		t.Fatalf("flag = %d, want 1", flag)
	}
	floatBurned, err := svc.metaFloat(ctx, db, metaTotalBurnedHMC, -1)
	if err != nil {
		t.Fatal(err)
	}
	if floatBurned != UnitsToHMC(burned) {
		t.Fatalf("float burned = %v, want %v", floatBurned, UnitsToHMC(burned))
	}
}

func TestReverseV1PhantomBurnRefusesShortCounter(t *testing.T) {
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
	if err := svc.upsertMetaUint(ctx, db, metaV1PhantomBurnBooked, 1); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HACKME_PHANTOM_BURN_REVERSAL_HEIGHT", "1")
	ResetPhantomBurnReversalHeightForTest()
	defer ResetPhantomBurnReversalHeightForTest()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	err = svc.reverseV1PhantomBurnTx(ctx, tx, 1)
	if err == nil {
		t.Fatal("expected refusal when the counter does not contain the phantom")
	}
}

func TestReverseV1PhantomBurnSkipsUnbookedDatabase(t *testing.T) {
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
	_, burned, err := svc.econTotalsUnits(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	// Real burns can exceed the historical constant. That is not the phantom.
	if err := svc.upsertMetaUint(ctx, db, metaTotalBurnedUnits, burned+v1PhantomBurnUnits+100); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HACKME_PHANTOM_BURN_REVERSAL_HEIGHT", "1")
	ResetPhantomBurnReversalHeightForTest()
	defer ResetPhantomBurnReversalHeightForTest()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.reverseV1PhantomBurnTx(ctx, tx, 1); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	_, got, err := svc.econTotalsUnits(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if got != burned+v1PhantomBurnUnits+100 {
		t.Fatalf("unbooked reversal changed burned to %d", got)
	}
	flag, err := svc.metaUint(ctx, db, metaV1PhantomBurnReversed, 0)
	if err != nil {
		t.Fatal(err)
	}
	if flag != 1 {
		t.Fatalf("flag = %d, want 1", flag)
	}
}
