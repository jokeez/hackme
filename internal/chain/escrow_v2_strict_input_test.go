package chain

import (
	"context"
	"database/sql"
	"testing"
)

func TestEscrowV2CounterFailsClosed(t *testing.T) {
	svc, db := openChainDB(t, "strict-counter.db", "HMC-1111111111111111")
	_ = svc
	ctx := context.Background()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	const key = "escrow_v2_counter_test"
	if got, err := escrowV2Counter(ctx, tx, key); err != nil || got != 0 {
		t.Fatalf("absent=%d %v", got, err)
	}
	for _, value := range []any{"", "corrupt", "-1", "18446744073709551616"} {
		if _, err := tx.Exec(`INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value); err != nil {
			t.Fatal(err)
		}
		if _, err := escrowV2Counter(ctx, tx, key); err == nil {
			t.Fatalf("bad counter accepted: %v", value)
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := escrowV2Counter(cancelled, tx, key); err == nil {
		t.Fatal("cancelled query hidden")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, err := escrowV2Counter(ctx, tx, key); err != sql.ErrTxDone {
		t.Fatalf("transaction error hidden: %v", err)
	}
}

func TestEscrowV2KernelInvalidUTF8IsHardError(t *testing.T) {
	const addr = "HMC-1111111111111111"
	svc, db := openChainDB(t, "utf8-body.db", addr)
	setAccountUnits(t, db, addr, 20*UnitsPerHMC)
	before := escrowV2CanonicalSnapshot(t, svc)
	for _, field := range []string{"operation", "campaign", "payer", "debit", "split", "asset"} {
		b := escrowOpenV2Body{OperationID: "utf8", Open: escrowV2TermsFromLegacy(reservationTestBody("utf8", addr))}
		invalid := string([]byte{255})
		switch field {
		case "operation":
			b.OperationID = invalid
		case "campaign":
			b.Open.CampaignID = invalid
		case "payer":
			b.Open.PayerAddress = invalid
		case "debit":
			b.Open.DebitAddress = invalid
		case "split":
			b.Open.EscrowSplit = invalid
		case "asset":
			b.Open.FeeAsset = invalid
		}
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		_, applyErr := svc.applyFuzzEscrowOpenV2Kernel(context.Background(), tx, 5, 1700000005, b)
		if applyErr == nil {
			tx.Rollback()
			t.Fatalf("invalid UTF8 %s accepted", field)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	if escrowV2CanonicalSnapshot(t, svc) != before {
		t.Fatal("invalid UTF8 changed canonical state")
	}
}
