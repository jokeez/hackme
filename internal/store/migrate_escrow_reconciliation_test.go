package store

import (
	"path/filepath"
	"testing"
)

func TestEscrowReconciliationUpgradeAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "reconcile.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`DROP TABLE local_fuzz_escrow_reconciliation`,
		`PRAGMA user_version=22`,
		`INSERT INTO local_fuzz_escrow_intents VALUES('campaign','local-hash','{}','pending')`,
		`INSERT INTO local_fuzz_escrow_pending_owners VALUES('op','campaign','owner','hash','{}','unqueued')`,
		`INSERT INTO local_fuzz_escrow_reservations VALUES('campaign','hmc','owner',7)`,
	} {
		if _, err := db.Exec(q); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	assertTable(t, db, "local_fuzz_escrow_reconciliation")
	if _, err := db.Exec(`INSERT INTO local_fuzz_escrow_reconciliation VALUES('op','hash','accepted',5,'accepted_pending_projection')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var state string
	if err := db.QueryRow(`SELECT state FROM local_fuzz_escrow_reconciliation WHERE operation_id='op'`).Scan(&state); err != nil || state != "accepted_pending_projection" {
		t.Fatalf("journal: %s %v", state, err)
	}
	var units int
	if err := db.QueryRow(`SELECT units FROM local_fuzz_escrow_reservations WHERE campaign_id='campaign'`).Scan(&units); err != nil || units != 7 {
		t.Fatalf("resource: %d %v", units, err)
	}
	if v, err := readUserVersion(db); err != nil || v != CurrentSchemaVersion {
		t.Fatalf("version %d %v", v, err)
	}
}

func TestEscrowReconciliationFuzzOnlyBoundary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fuzz.db")
	db, err := OpenFuzz(path)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name='local_fuzz_escrow_reconciliation'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("fuzz journal %d %v", n, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	assertTable(t, db, "local_fuzz_escrow_reconciliation")
}
