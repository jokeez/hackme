package store

import "database/sql"

// Local receipt-consumption journal, not canonical state or an activation gate.
func migrateEscrowReconciliation(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS local_fuzz_escrow_reconciliation (
 operation_id TEXT PRIMARY KEY REFERENCES local_fuzz_escrow_pending_owners(operation_id),
 body_hash TEXT NOT NULL,
 outcome TEXT NOT NULL,
 block_index INTEGER NOT NULL CHECK(block_index>0),
 state TEXT NOT NULL CHECK(state IN ('rejected','accepted_pending_projection')),
 CHECK((state='accepted_pending_projection' AND outcome='accepted') OR (state='rejected' AND outcome<>'accepted'))
 )`)
	return err
}
