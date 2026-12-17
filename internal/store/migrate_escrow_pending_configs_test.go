package store

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestEscrowPendingConfigAndProjectionMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "proj-upgrade.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`DROP TABLE local_fuzz_escrow_projections`,
		`DROP TABLE local_fuzz_escrow_pending_configs`,
		`INSERT INTO local_fuzz_escrow_intents VALUES('campaign','terms-hash','{}','pending')`,
		`INSERT INTO local_fuzz_escrow_pending_owners VALUES('op','campaign','owner','body-hash','{}','unqueued')`,
		`PRAGMA user_version=23`,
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
	assertTable(t, db, "local_fuzz_escrow_pending_configs")
	assertTable(t, db, "local_fuzz_escrow_projections")
	if v, err := readUserVersion(db); err != nil || v != CurrentSchemaVersion {
		t.Fatalf("version=%d err=%v", v, err)
	}
	for _, q := range []string{
		`INSERT INTO local_fuzz_escrow_pending_configs VALUES('op','campaign','owner','hash','x')`,
		`INSERT INTO local_fuzz_escrow_projections VALUES('op','campaign','body','cfg',0,0)`,
		`INSERT INTO local_fuzz_escrow_projections VALUES('op','campaign','body','cfg',5,2)`,
	} {
		if _, err := db.Exec(q); err == nil {
			t.Fatalf("constraint accepted: %.80s", q)
		}
	}
	if _, err := db.Exec(`INSERT INTO local_fuzz_escrow_pending_configs VALUES('op','campaign','owner','hash','{}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO local_fuzz_escrow_projections VALUES('op','campaign','body','cfg',5,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO local_fuzz_escrow_projections VALUES('op','other','body','cfg',6,0)`); err == nil {
		t.Fatal("duplicate operation projection")
	}
	huge := `{"x":"` + strings.Repeat("y", 70000) + `"}`
	if _, err := db.Exec(`INSERT INTO local_fuzz_escrow_pending_configs VALUES('op2','c2','owner','hash',?)`, huge); err == nil {
		t.Fatal("oversized config accepted")
	}
}

func TestEscrowPendingConfigFuzzOnlyBoundary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fuzz-proj.db")
	db, err := OpenFuzz(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"local_fuzz_escrow_pending_configs", "local_fuzz_escrow_projections"} {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name=?`, name).Scan(&n); err != nil || n != 0 {
			db.Close()
			t.Fatalf("fuzz-only %s: %d %v", name, n, err)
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
	assertTable(t, db, "local_fuzz_escrow_pending_configs")
	assertTable(t, db, "local_fuzz_escrow_projections")
}
