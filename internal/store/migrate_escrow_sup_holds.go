package store

import "database/sql"

// Local SUP discount holds survive v2 projection so a later transfer cannot
// spend the audit discount before the post-inclusion burn is submitted.
func migrateEscrowSUPHolds(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS local_fuzz_escrow_sup_holds (
 campaign_id TEXT PRIMARY KEY,
 address TEXT NOT NULL,
 units INTEGER NOT NULL CHECK(units>0)
 )`)
	return err
}
