package store

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestEscrowPendingDeliveryMigrationUpgradeAndConstraints(t *testing.T) {
	path := filepath.Join(t.TempDir(), "delivery-upgrade.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`DROP TABLE local_fuzz_escrow_pending_delivery`,
		`INSERT INTO local_fuzz_escrow_intents VALUES('campaign','terms-hash','{}','pending')`,
		`INSERT INTO local_fuzz_escrow_pending_owners VALUES('op','campaign','owner','body-hash','{}','unqueued')`,
		`PRAGMA user_version=21`,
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
	assertTable(t, db, "local_fuzz_escrow_pending_delivery")
	if v, err := readUserVersion(db); err != nil || v != CurrentSchemaVersion {
		t.Fatalf("version=%d err=%v", v, err)
	}
	var state string
	if err := db.QueryRow(`SELECT state FROM local_fuzz_escrow_pending_owners WHERE operation_id='op'`).Scan(&state); err != nil || state != "unqueued" {
		t.Fatalf("upgrade changed admission: %q %v", state, err)
	}
	for _, q := range []string{
		`INSERT INTO local_fuzz_escrow_pending_delivery VALUES('op','selected','')`,
		`INSERT INTO local_fuzz_escrow_pending_delivery VALUES('op','queued','key')`,
		`INSERT INTO local_fuzz_escrow_pending_delivery VALUES('op','included','')`,
		`INSERT INTO local_fuzz_escrow_pending_delivery VALUES('op','selected','` + strings.Repeat("k", 129) + `')`,
		`INSERT INTO local_fuzz_escrow_pending_delivery VALUES('op','selected','` + strings.Repeat("é", 65) + `')`,
	} {
		if _, err := db.Exec(q); err == nil {
			t.Fatalf("constraint accepted: %.80s", q)
		}
	}
	if _, err := db.Exec(`INSERT INTO local_fuzz_escrow_pending_delivery VALUES('op','queued','')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE local_fuzz_escrow_pending_delivery SET state='selected',selection_key=? WHERE operation_id='op'`, "\x00abc"); err != nil {
		t.Fatalf("a key with a NUL byte is still 4 bytes: %v", err)
	}
	if _, err := db.Exec(`UPDATE local_fuzz_escrow_pending_delivery SET selection_key='block-1' WHERE operation_id='op'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO local_fuzz_escrow_pending_delivery VALUES('op','queued','')`); err == nil {
		t.Fatal("second delivery row for one operation")
	}
}

func TestEscrowPendingDeliveryFuzzOnlyBoundary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fuzz-delivery.db")
	db, err := OpenFuzz(path)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name='local_fuzz_escrow_pending_delivery'`).Scan(&n); err != nil || n != 0 {
		db.Close()
		t.Fatalf("fuzz-only delivery table: %d %v", n, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	assertTable(t, db, "local_fuzz_escrow_pending_delivery")
}
