package store

import "database/sql"

// migrateLocalFuzzEscrowReservations installs local-only admission metadata.
// It does not reconcile, debit or refund any canonical or prepaid balance.
// Schema version 19 does not activate the future escrow inclusion protocol.
func migrateLocalFuzzEscrowReservations(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS local_fuzz_escrow_intent_lock (id INTEGER PRIMARY KEY CHECK(id=1), value INTEGER NOT NULL)`,
		`INSERT OR IGNORE INTO local_fuzz_escrow_intent_lock VALUES(1,0)`,
		`CREATE TABLE IF NOT EXISTS local_fuzz_escrow_intents (campaign_id TEXT PRIMARY KEY, body_hash TEXT NOT NULL UNIQUE, body_json TEXT NOT NULL, state TEXT NOT NULL CHECK(state IN ('pending','cancelled')))`,
		`CREATE TABLE IF NOT EXISTS local_fuzz_escrow_reservations (campaign_id TEXT NOT NULL REFERENCES local_fuzz_escrow_intents(campaign_id), resource_kind TEXT NOT NULL CHECK(resource_kind IN ('hmc','sup','prepaid')), address TEXT NOT NULL, units INTEGER NOT NULL CHECK(units>0), PRIMARY KEY(campaign_id,resource_kind,address))`,
		`CREATE INDEX IF NOT EXISTS local_fuzz_escrow_reservation_resource ON local_fuzz_escrow_reservations(resource_kind,address)`,
	} {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}
	return tx.Commit()
}
