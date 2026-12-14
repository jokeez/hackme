package store

import "database/sql"

// Separate from economy_pool: the live selector must not see an unregistered
// kind. Ownership remains durable; delivery state has no timeout/lease release.
func migrateEscrowPendingDelivery(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS local_fuzz_escrow_pending_delivery (
 operation_id TEXT PRIMARY KEY REFERENCES local_fuzz_escrow_pending_owners(operation_id),
 state TEXT NOT NULL CHECK(state IN ('queued','selected')),
 selection_key TEXT NOT NULL DEFAULT '',
 CHECK((state='queued' AND selection_key='') OR (state='selected' AND length(CAST(selection_key AS BLOB)) BETWEEN 1 AND 128))
 )`)
	return err
}
