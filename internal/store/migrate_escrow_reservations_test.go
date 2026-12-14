package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestLocalEscrowReservationMigrationUpgradeAndRestart(t *testing.T) {
	for _, fuzzOnly := range []bool{false, true} {
		name := "main"
		open := Open
		if fuzzOnly {
			name, open = "fuzz", OpenFuzz
		}
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "upgrade.db")
			db, err := open(path)
			if err != nil {
				t.Fatal(err)
			}
			// Model the previous schema: no local reservation tables. Keep an
			// unrelated durable row to ensure migration does not reset storage.
			for _, q := range []string{
				`INSERT INTO meta(key,value) VALUES('reservation-migration-sentinel','unchanged')`,
				`DROP TABLE local_fuzz_escrow_reservations`,
				`DROP TABLE local_fuzz_escrow_intents`,
				`DROP TABLE local_fuzz_escrow_intent_lock`,
				`PRAGMA user_version=18`,
			} {
				if _, err := db.Exec(q); err != nil {
					db.Close()
					t.Fatal(err)
				}
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			db, err = open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			for _, table := range []string{"local_fuzz_escrow_intents", "local_fuzz_escrow_reservations", "local_fuzz_escrow_intent_lock"} {
				assertTable(t, db, table)
			}
			if v, err := readUserVersion(db); err != nil || v != CurrentSchemaVersion {
				t.Fatalf("version=%d err=%v", v, err)
			}
			for _, q := range []string{
				`INSERT INTO local_fuzz_escrow_intents VALUES('pending','hash-p','{}','pending')`,
				`INSERT INTO local_fuzz_escrow_intents VALUES('cancelled','hash-c','{}','cancelled')`,
				`INSERT INTO local_fuzz_escrow_reservations VALUES('pending','hmc','address',7)`,
			} {
				if _, err := db.Exec(q); err != nil {
					t.Fatal(err)
				}
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			db, err = open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var state, marker string
			var units int
			if err := db.QueryRow(`SELECT state FROM local_fuzz_escrow_intents WHERE campaign_id='cancelled'`).Scan(&state); err != nil || state != "cancelled" {
				t.Fatalf("tombstone lost: %q %v", state, err)
			}
			if err := db.QueryRow(`SELECT units FROM local_fuzz_escrow_reservations WHERE campaign_id='pending'`).Scan(&units); err != nil || units != 7 {
				t.Fatalf("reservation lost: %d %v", units, err)
			}
			if err := db.QueryRow(`SELECT value FROM meta WHERE key='reservation-migration-sentinel'`).Scan(&marker); err != nil || marker != "unchanged" {
				t.Fatalf("unrelated data changed: %q %v", marker, err)
			}
		})
	}
}

func TestLocalEscrowReservationMigrationRollsBackOnFailure(t *testing.T) {
	db, err := sql.Open("sqlite", sqliteDSN(filepath.Join(t.TempDir(), "broken.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// The malformed pre-existing table makes index creation fail after the
	// preceding DDL statements. None of those statements may remain committed.
	if _, err := db.Exec(`CREATE TABLE local_fuzz_escrow_reservations(broken TEXT)`); err != nil {
		t.Fatal(err)
	}
	if err := migrateLocalFuzzEscrowReservations(db); err == nil {
		t.Fatal("malformed schema accepted")
	}
	for _, name := range []string{"local_fuzz_escrow_intents", "local_fuzz_escrow_intent_lock"} {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name=?`, name).Scan(&n); err != nil || n != 0 {
			t.Fatalf("partial migration left %s: %d %v", name, n, err)
		}
	}
}
