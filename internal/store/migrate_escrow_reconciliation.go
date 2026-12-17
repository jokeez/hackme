package store

import (
	"database/sql"
	"strings"
)

const escrowReconciliationDDL = `CREATE TABLE local_fuzz_escrow_reconciliation (
 operation_id TEXT PRIMARY KEY REFERENCES local_fuzz_escrow_pending_owners(operation_id),
 body_hash TEXT NOT NULL,
 outcome TEXT NOT NULL,
 block_index INTEGER NOT NULL CHECK(block_index>0),
 state TEXT NOT NULL CHECK(state IN ('rejected','accepted_pending_projection','omitted')),
 CHECK(
  (state='accepted_pending_projection' AND outcome='accepted') OR
  (state='rejected' AND outcome<>'accepted' AND outcome<>'omitted') OR
  (state='omitted' AND outcome='omitted')
 )
)`

// Local receipt-consumption journal, not canonical state or an activation gate.
// state=omitted is an explicit producer/import certification that a selected
// body was committed-absent at block_index; missing receipts alone never omit.
func migrateEscrowReconciliation(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS local_fuzz_escrow_reconciliation (
 operation_id TEXT PRIMARY KEY REFERENCES local_fuzz_escrow_pending_owners(operation_id),
 body_hash TEXT NOT NULL,
 outcome TEXT NOT NULL,
 block_index INTEGER NOT NULL CHECK(block_index>0),
 state TEXT NOT NULL CHECK(state IN ('rejected','accepted_pending_projection','omitted')),
 CHECK(
  (state='accepted_pending_projection' AND outcome='accepted') OR
  (state='rejected' AND outcome<>'accepted' AND outcome<>'omitted') OR
  (state='omitted' AND outcome='omitted')
 )
 )`)
	return err
}

// Widen an already-installed reconciliation journal to accept omitted rows.
// Fresh installs use migrateEscrowReconciliation; this only rewrites older CHECK.
func migrateEscrowReconciliationOmitted(db *sql.DB) error {
	var ddl string
	err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='local_fuzz_escrow_reconciliation'`).Scan(&ddl)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	if strings.Contains(ddl, "'omitted'") {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`ALTER TABLE local_fuzz_escrow_reconciliation RENAME TO local_fuzz_escrow_reconciliation_old`); err != nil {
		return err
	}
	if _, err := tx.Exec(escrowReconciliationDDL); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO local_fuzz_escrow_reconciliation(operation_id,body_hash,outcome,block_index,state)
 SELECT operation_id,body_hash,outcome,block_index,state FROM local_fuzz_escrow_reconciliation_old`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DROP TABLE local_fuzz_escrow_reconciliation_old`); err != nil {
		return err
	}
	return tx.Commit()
}
