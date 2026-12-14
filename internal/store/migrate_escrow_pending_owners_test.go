package store

import (
	"path/filepath"
	"testing"
)

func TestEscrowPendingOwnerMigrationUpgradeAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pending-upgrade.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`DROP TABLE local_fuzz_escrow_pending_owners`,
		`INSERT INTO local_fuzz_escrow_intents VALUES('campaign','terms-hash','{}','pending')`,
		`INSERT INTO local_fuzz_escrow_reservations VALUES('campaign','hmc','owner',7)`,
		`PRAGMA user_version=20`,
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
	assertTable(t, db, "local_fuzz_escrow_pending_owners")
	if v, err := readUserVersion(db); err != nil || v != CurrentSchemaVersion {
		t.Fatalf("version=%d err=%v", v, err)
	}
	if _, err := db.Exec(`INSERT INTO local_fuzz_escrow_pending_owners VALUES('op','campaign','owner','body-hash','{}','unqueued')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO local_fuzz_escrow_intents VALUES('different','other-terms','{}','pending')`); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO local_fuzz_escrow_pending_owners VALUES('other','campaign','owner','other-hash','{}','unqueued')`,
		`INSERT INTO local_fuzz_escrow_pending_owners VALUES('op','different','owner','other-hash','{}','unqueued')`,
		`INSERT INTO local_fuzz_escrow_pending_owners VALUES('other','different','owner','body-hash','{}','unqueued')`,
		`UPDATE local_fuzz_escrow_pending_owners SET state='selected'`,
	} {
		if _, err := db.Exec(q); err == nil {
			t.Fatalf("constraint accepted: %s", q)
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
	var owner, state string
	if err := db.QueryRow(`SELECT owner_address,state FROM local_fuzz_escrow_pending_owners WHERE operation_id='op'`).Scan(&owner, &state); err != nil || owner != "owner" || state != "unqueued" {
		t.Fatalf("owner changed on restart: %q %q %v", owner, state, err)
	}
	var units int
	if err := db.QueryRow(`SELECT units FROM local_fuzz_escrow_reservations WHERE campaign_id='campaign'`).Scan(&units); err != nil || units != 7 {
		t.Fatalf("reservation changed: %d %v", units, err)
	}
}

func TestEscrowPendingOwnerMigrationFuzzOnlyBoundary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fuzz-pending.db")
	db, err := OpenFuzz(path)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name='local_fuzz_escrow_pending_owners'`).Scan(&n); err != nil || n != 0 {
		db.Close()
		t.Fatalf("fuzz-only ownership table: %d %v", n, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	assertTable(t, db, "local_fuzz_escrow_pending_owners")
}
