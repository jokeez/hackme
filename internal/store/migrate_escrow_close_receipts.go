package store

import (
	"database/sql"
	"strings"
)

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
 block_time INTEGER NOT NULL,
 refund_units INTEGER NOT NULL DEFAULT 0,
 payer_address TEXT NOT NULL DEFAULT ''
)`); err != nil {
		return err
	}
	// A campaign may close again after a reopen, so an accepted close is not
	// unique per campaign. The operation id stays the receipt identity.
	if _, err := tx.Exec(`DROP INDEX IF EXISTS fuzz_escrow_close_receipt_campaign`); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS fuzz_escrow_close_receipt_campaign_lookup ON fuzz_escrow_close_receipts(campaign_id)`); err != nil {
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
	for _, stmt := range []string{
		`ALTER TABLE fuzz_escrow_close_receipts ADD COLUMN refund_units INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE fuzz_escrow_close_receipts ADD COLUMN payer_address TEXT NOT NULL DEFAULT ''`,
	} {
		if _, err := tx.Exec(stmt); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return err
		}
	}
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS local_fuzz_escrow_close_projections (
 operation_id TEXT PRIMARY KEY,
 campaign_id TEXT NOT NULL,
 payer_address TEXT NOT NULL,
 refund_units INTEGER NOT NULL CHECK(refund_units>=0),
 prepaid_credited INTEGER NOT NULL CHECK(prepaid_credited IN (0,1)),
 block_index INTEGER NOT NULL CHECK(block_index>0)
)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS fuzz_escrow_reopen_receipts (
 operation_id TEXT PRIMARY KEY,
 campaign_id TEXT NOT NULL,
 body_hash TEXT NOT NULL,
 outcome TEXT NOT NULL,
 block_index INTEGER NOT NULL CHECK(block_index>0),
 block_time INTEGER NOT NULL,
 debit_units INTEGER NOT NULL DEFAULT 0,
 payer_address TEXT NOT NULL DEFAULT ''
)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS fuzz_escrow_reopen_receipt_campaign ON fuzz_escrow_reopen_receipts(campaign_id)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS local_fuzz_escrow_reopen_projections (
 operation_id TEXT PRIMARY KEY,
 campaign_id TEXT NOT NULL,
 payer_address TEXT NOT NULL,
 debit_units INTEGER NOT NULL CHECK(debit_units>=0),
 prepaid_debited INTEGER NOT NULL CHECK(prepaid_debited IN (0,1)),
 block_index INTEGER NOT NULL CHECK(block_index>0)
)`); err != nil {
		return err
	}
	return tx.Commit()
}
