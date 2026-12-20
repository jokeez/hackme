package store

import "database/sql"

// Receipts for fuzz_escrow_close_v2 and fuzz_escrow_settle_v2. The tables are
// inert until those kinds are activated. Creating them does not rewrite v1
// close or settle replay.
func migrateFuzzEscrowCloseReceipts(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS fuzz_escrow_close_receipts (
 operation_id TEXT PRIMARY KEY,
 campaign_id TEXT NOT NULL,
 body_hash TEXT NOT NULL,
 outcome TEXT NOT NULL,
 block_index INTEGER NOT NULL CHECK(block_index>0),
 block_time INTEGER NOT NULL
)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS fuzz_escrow_close_receipt_campaign ON fuzz_escrow_close_receipts(campaign_id) WHERE outcome='accepted'`); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS fuzz_escrow_settle_receipts (
 operation_id TEXT PRIMARY KEY,
 event_id TEXT NOT NULL,
 campaign_id TEXT NOT NULL,
 body_hash TEXT NOT NULL,
 outcome TEXT NOT NULL,
 block_index INTEGER NOT NULL CHECK(block_index>0),
 block_time INTEGER NOT NULL
)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS fuzz_escrow_settle_receipt_event ON fuzz_escrow_settle_receipts(event_id) WHERE outcome='accepted'`); err != nil {
		return err
	}
	return tx.Commit()
}
