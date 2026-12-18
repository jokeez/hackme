package store

import (
	"database/sql"
	"fmt"
)

// Local dispatch outbox for projected escrow opens. Main-store only.
// pending = ready for an external coordinator send; acked = durable external
// acknowledgement recorded. launched_at is set only after the coordinator
// campaign is started; a crash between ACK and start retries the launch.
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
 launched_at INTEGER NOT NULL DEFAULT 0,
 CHECK((status='pending' AND ack_token='' AND acked_at=0) OR (status='acked' AND length(CAST(ack_token AS BLOB)) BETWEEN 1 AND 128 AND acked_at>0)),
 CHECK(launched_at=0 OR (status='acked' AND launched_at>0))
 )`)
	if err != nil {
		return err
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('local_fuzz_escrow_dispatch_outbox') WHERE name='launched_at'`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		if _, err := db.Exec(`ALTER TABLE local_fuzz_escrow_dispatch_outbox ADD COLUMN launched_at INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("store: add dispatch launched_at: %w", err)
		}
	}
	return nil
}
