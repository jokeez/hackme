package store

import "database/sql"

// This schema is inert until a separately reviewed forward-versioned applier is
// wired into committed-block dispatch. It does not reconcile historical v1 opens.
func migrateFuzzEscrowOpenReceipts(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.Exec(`CREATE TABLE IF NOT EXISTS fuzz_escrow_open_receipts (
 operation_id TEXT PRIMARY KEY,
 campaign_id TEXT NOT NULL,
 body_hash TEXT NOT NULL,
 outcome TEXT NOT NULL,
 block_index INTEGER NOT NULL CHECK(block_index>0),
 block_time INTEGER NOT NULL
)`)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS fuzz_escrow_open_receipt_campaign ON fuzz_escrow_open_receipts(campaign_id) WHERE outcome='accepted'`); err != nil {
		return err
	}
	return tx.Commit()
}
