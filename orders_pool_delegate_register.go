package main

import (
	"context"
	"database/sql"
	"errors"
)

// registerPoolDelegate atomically admits a delegate and preserves its first
// owner for its entire lifetime, including revocation. The count predicate and
// UPSERT share one SQLite write snapshot, not an application-level precheck.
func registerPoolDelegate(ctx context.Context, db *sql.DB, pub, owner, note string, capHMC float64, now int64) (string, error) {
	res, err := db.ExecContext(ctx, `
		INSERT INTO orders_pool_delegates (pubkey_hex, owner_addr, note, max_hmc_per_day, created_at, revoked_at, last_used_at)
		SELECT ?, ?, ?, ?, ?, 0, 0
		WHERE (SELECT COUNT(*) FROM orders_pool_delegates
		       WHERE owner_addr = ? AND revoked_at = 0 AND pubkey_hex <> ?) < ?
		ON CONFLICT(pubkey_hex) DO UPDATE SET
		  note = excluded.note,
		  max_hmc_per_day = excluded.max_hmc_per_day,
		  revoked_at = 0
		WHERE orders_pool_delegates.owner_addr = excluded.owner_addr`,
		pub, owner, note, capHMC, now, owner, pub, delegateMaxPerOwner)
	if err != nil {
		return "", err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return "", err
	}
	if n == 1 {
		return "", nil
	}
	// This lookup only chooses the response for an already-rejected write. It
	// cannot authorize a later mutation or reintroduce the admission race.
	var existingOwner string
	err = db.QueryRowContext(ctx, `SELECT owner_addr FROM orders_pool_delegates WHERE pubkey_hex = ?`, pub).Scan(&existingOwner)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if err == nil && existingOwner != owner {
		return "delegate_key_taken", nil
	}
	return "too_many_delegates", nil
}
