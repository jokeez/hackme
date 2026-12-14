package store

import "database/sql"

// Local-only ownership persists before any campaign row or coordinator command.
func migrateEscrowPendingOwners(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS local_fuzz_escrow_pending_owners (
 operation_id TEXT PRIMARY KEY,
 campaign_id TEXT NOT NULL UNIQUE REFERENCES local_fuzz_escrow_intents(campaign_id),
 owner_address TEXT NOT NULL,
 body_hash TEXT NOT NULL UNIQUE,
 body_json TEXT NOT NULL,
 state TEXT NOT NULL CHECK(state IN ('unqueued','cancelled'))
 )`)
	return err
}
