package store

import "database/sql"

// Immutable local work bytes sealed with pending admission. Main-store only.
func migrateEscrowPendingConfigs(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS local_fuzz_escrow_pending_configs (
 operation_id TEXT PRIMARY KEY REFERENCES local_fuzz_escrow_pending_owners(operation_id),
 campaign_id TEXT NOT NULL UNIQUE,
 owner_address TEXT NOT NULL,
 config_hash TEXT NOT NULL,
 config_json TEXT NOT NULL CHECK(length(CAST(config_json AS BLOB)) BETWEEN 2 AND 65536)
 )`)
	return err
}

// Durable accepted projection marker. Reservations may only be released when
// this row commits with the prepaid debit and launch-locked campaign row.
func migrateEscrowProjections(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS local_fuzz_escrow_projections (
 operation_id TEXT PRIMARY KEY REFERENCES local_fuzz_escrow_pending_owners(operation_id),
 campaign_id TEXT NOT NULL UNIQUE,
 body_hash TEXT NOT NULL,
 config_hash TEXT NOT NULL,
 block_index INTEGER NOT NULL CHECK(block_index>0),
 prepaid_debited INTEGER NOT NULL CHECK(prepaid_debited IN (0,1))
 )`)
	return err
}
