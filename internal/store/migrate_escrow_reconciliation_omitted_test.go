package store

import (
	"path/filepath"
	"testing"
)

func TestEscrowReconciliationOmittedUpgradePreservesRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "reconcile-omitted.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`DROP TABLE local_fuzz_escrow_reconciliation`,
		`CREATE TABLE local_fuzz_escrow_reconciliation (
 operation_id TEXT PRIMARY KEY REFERENCES local_fuzz_escrow_pending_owners(operation_id),
 body_hash TEXT NOT NULL,
 outcome TEXT NOT NULL,
 block_index INTEGER NOT NULL CHECK(block_index>0),
 state TEXT NOT NULL CHECK(state IN ('rejected','accepted_pending_projection')),
 CHECK((state='accepted_pending_projection' AND outcome='accepted') OR (state='rejected' AND outcome<>'accepted'))
 )`,
		`INSERT INTO local_fuzz_escrow_intents VALUES('campaign','local-hash','{}','pending')`,
		`INSERT INTO local_fuzz_escrow_pending_owners VALUES('op','campaign','owner','hash','{}','unqueued')`,
		`INSERT INTO local_fuzz_escrow_reconciliation VALUES('op','hash','insufficient_balance',4,'rejected')`,
		`PRAGMA user_version=25`,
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
	var state, outcome string
	if err := db.QueryRow(`SELECT state,outcome FROM local_fuzz_escrow_reconciliation WHERE operation_id='op'`).Scan(&state, &outcome); err != nil || state != "rejected" || outcome != "insufficient_balance" {
		t.Fatalf("preserved: %s %s %v", state, outcome, err)
	}
	if _, err := db.Exec(`INSERT INTO local_fuzz_escrow_intents VALUES('campaign-2','local-hash-2','{}','cancelled')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO local_fuzz_escrow_pending_owners VALUES('omit','campaign-2','owner','hash2','{}','unqueued')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO local_fuzz_escrow_reconciliation VALUES('omit','hash2','omitted',9,'omitted')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO local_fuzz_escrow_pending_owners VALUES('omit2','campaign-3','owner','hash3','{}','unqueued')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO local_fuzz_escrow_reconciliation VALUES('omit2','hash3','omitted',9,'rejected')`); err == nil {
		t.Fatal("omitted outcome accepted under rejected state")
	}
	if v, err := readUserVersion(db); err != nil || v != CurrentSchemaVersion {
		t.Fatalf("version %d %v", v, err)
	}
}
