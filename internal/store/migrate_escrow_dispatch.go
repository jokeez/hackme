package store

import "database/sql"

// Local dispatch outbox for projected escrow opens. Main-store only.
// pending = ready for an external coordinator send; acked = durable external
// acknowledgement recorded. No HTTP or coordinator caller is wired yet.
func migrateEscrowDispatchOutbox(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS local_fuzz_escrow_dispatch_outbox (
 operation_id TEXT PRIMARY KEY REFERENCES local_fuzz_escrow_pending_owners(operation_id),
 campaign_id TEXT NOT NULL UNIQUE,
 dispatch_key TEXT NOT NULL UNIQUE,
 body_hash TEXT NOT NULL,
 config_hash TEXT NOT NULL,
 status TEXT NOT NULL CHECK(status IN ('pending','acked')),
 ack_token TEXT NOT NULL DEFAULT '',
 created_at INTEGER NOT NULL CHECK(created_at>0),
 acked_at INTEGER NOT NULL DEFAULT 0,
 CHECK((status='pending' AND ack_token='' AND acked_at=0) OR (status='acked' AND length(CAST(ack_token AS BLOB)) BETWEEN 1 AND 128 AND acked_at>0))
 )`)
	return err
}
