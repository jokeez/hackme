package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestEscrowOpenReceiptMigrationUpgradeAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "receipt-upgrade.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`DROP TABLE fuzz_escrow_open_receipts`,
		`PRAGMA user_version=19`,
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
	assertTable(t, db, "fuzz_escrow_open_receipts")
	if _, err := db.Exec(`INSERT INTO fuzz_escrow_open_receipts VALUES('op','campaign','hash','accepted',5,1700000005)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO fuzz_escrow_open_receipts VALUES('other','campaign','other-hash','accepted',6,1700000006)`); err == nil {
		t.Fatal("two accepted operations for same campaign allowed")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var outcome string
	var height int
	if err := db.QueryRow(`SELECT outcome,block_index FROM fuzz_escrow_open_receipts WHERE operation_id='op'`).Scan(&outcome, &height); err != nil || outcome != "accepted" || height != 5 {
		t.Fatalf("receipt changed on reopen: %s %d %v", outcome, height, err)
	}
	if v, err := readUserVersion(db); err != nil || v != CurrentSchemaVersion {
		t.Fatalf("version=%d err=%v", v, err)
	}
}

func TestEscrowOpenReceiptMigrationFuzzOnlyBoundary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fuzz-only.db")
	db, err := OpenFuzz(path)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='fuzz_escrow_open_receipts'`).Scan(&n); err != nil || n != 0 {
		db.Close()
		t.Fatalf("fuzz-only store has canonical receipts: %d %v", n, err)
	}
	if v, err := readUserVersion(db); err != nil || v != CurrentSchemaVersion {
		db.Close()
		t.Fatalf("fuzz-only version=%d err=%v", v, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	// The version number alone does not describe the selected store schema.
	// Main-store open must still install canonical tables at the same version.
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	assertTable(t, db, "fuzz_escrow_open_receipts")
}

func TestEscrowOpenReceiptMigrationFailureIsAtomic(t *testing.T) {
	db, err := sql.Open("sqlite", sqliteDSN(filepath.Join(t.TempDir(), "broken-receipt.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// A conflicting index name forces the second migration statement to fail.
	if _, err := db.Exec(`CREATE TABLE fuzz_escrow_open_receipt_campaign(dummy INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if err := migrateFuzzEscrowOpenReceipts(db); err == nil {
		t.Fatal("migration accepted index-name conflict")
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='fuzz_escrow_open_receipts'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("partial receipt table survived: %d %v", n, err)
	}
}
