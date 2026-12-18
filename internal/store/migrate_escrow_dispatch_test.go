package store

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestEscrowDispatchOutboxMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dispatch-upgrade.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`DROP TABLE local_fuzz_escrow_dispatch_outbox`,
		`INSERT INTO local_fuzz_escrow_intents VALUES('campaign','terms-hash','{}','pending')`,
		`INSERT INTO local_fuzz_escrow_pending_owners VALUES('op','campaign','owner','body-hash','{}','unqueued')`,
		`PRAGMA user_version=24`,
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
	assertTable(t, db, "local_fuzz_escrow_dispatch_outbox")
	if v, err := readUserVersion(db); err != nil || v != CurrentSchemaVersion {
		t.Fatalf("version=%d err=%v", v, err)
	}
	for _, q := range []string{
		`INSERT INTO local_fuzz_escrow_dispatch_outbox(operation_id,campaign_id,dispatch_key,body_hash,config_hash,status,ack_token,created_at,acked_at) VALUES('op','campaign','key','body','cfg','pending','',0,0)`,
		`INSERT INTO local_fuzz_escrow_dispatch_outbox(operation_id,campaign_id,dispatch_key,body_hash,config_hash,status,ack_token,created_at,acked_at) VALUES('op','campaign','key','body','cfg','acked','tok',1,0)`,
		`INSERT INTO local_fuzz_escrow_dispatch_outbox(operation_id,campaign_id,dispatch_key,body_hash,config_hash,status,ack_token,created_at,acked_at) VALUES('op','campaign','key','body','cfg','acked','` + strings.Repeat("x", 129) + `',1,5)`,
		`INSERT INTO local_fuzz_escrow_dispatch_outbox(operation_id,campaign_id,dispatch_key,body_hash,config_hash,status,ack_token,created_at,acked_at,launched_at) VALUES('op','campaign','key','body','cfg','pending','',5,0,9)`,
	} {
		if _, err := db.Exec(q); err == nil {
			t.Fatalf("constraint accepted: %.90s", q)
		}
	}
	if _, err := db.Exec(`INSERT INTO local_fuzz_escrow_dispatch_outbox(operation_id,campaign_id,dispatch_key,body_hash,config_hash,status,ack_token,created_at,acked_at) VALUES('op','campaign','key','body','cfg','pending','',5,0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE local_fuzz_escrow_dispatch_outbox SET status='acked',ack_token='tok',acked_at=9 WHERE operation_id='op'`); err != nil {
		t.Fatal(err)
	}
}

func TestEscrowDispatchOutboxFuzzOnlyBoundary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fuzz-dispatch.db")
	db, err := OpenFuzz(path)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name='local_fuzz_escrow_dispatch_outbox'`).Scan(&n); err != nil || n != 0 {
		db.Close()
		t.Fatalf("fuzz-only dispatch: %d %v", n, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	assertTable(t, db, "local_fuzz_escrow_dispatch_outbox")
}
