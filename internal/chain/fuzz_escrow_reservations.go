package chain

// This is an inert migration foundation. No HTTP/admission/block path calls it.
// Do not wire it into production until versioned inclusion receipts, prepaid
// projection, dispatch gating and the cutover reconciliation are implemented.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
)

var (
	errEscrowIntentConflict = errors.New("chain: escrow intent identity conflict")
	errEscrowIntentTerminal = errors.New("chain: escrow intent is terminal")
)

type escrowReservationResource struct {
	kind, address string
	units         uint64
}

// reserveFuzzEscrowIntent stores an immutable, local-only request and reserves
// availability. It deliberately does not enqueue the legacy prebooked-open
// kind: that would expose an incomplete migration to normal block production.
// Authentication and price construction belong to the eventual admission layer.
func (s *Service) reserveFuzzEscrowIntent(ctx context.Context, body FuzzEscrowOpenBody) (string, error) {
	if strings.TrimSpace(body.CampaignID) == "" || body.CampaignID != strings.TrimSpace(body.CampaignID) || body.DebitAddress == "" || body.DebitUnits == 0 || body.BudgetUnits == 0 {
		return "", errFuzzEscrowOpenIncomplete
	}
	if err := fuzzEscrowOpenAmountOK(body); err != nil {
		return "", err
	}
	resources := []escrowReservationResource{{"hmc", body.DebitAddress, body.DebitUnits}}
	if body.FeeSUPUnits > 0 {
		resources = append(resources, escrowReservationResource{"sup", body.DebitAddress, body.FeeSUPUnits})
	}
	if body.PayerAddress != "" {
		if body.PayerAddress != OrdersPrepaidNormalizeAddr(body.PayerAddress) {
			return "", errFuzzEscrowOpenIncomplete
		}
		resources = append(resources, escrowReservationResource{"prepaid", body.PayerAddress, body.DebitUnits})
	}
	for _, r := range resources {
		if r.units > math.MaxInt64 {
			return "", errFuzzEscrowOpenAmount
		}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	hash := (BlockTx{Kind: "local_fuzz_escrow_intent_v1", Body: raw}).HashHex()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err := lockEscrowIntentStore(ctx, tx); err != nil {
		return "", err
	}
	var oldHash, state string
	err = tx.QueryRowContext(ctx, `SELECT body_hash, state FROM local_fuzz_escrow_intents WHERE campaign_id=?`, body.CampaignID).Scan(&oldHash, &state)
	if err == nil {
		if oldHash != hash {
			return "", errEscrowIntentConflict
		}
		if state != "pending" {
			return "", errEscrowIntentTerminal
		}
		return hash, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	var exists int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM fuzz_campaign_escrow WHERE campaign_id=?`, body.CampaignID).Scan(&exists)
	if err == nil {
		return "", errEscrowIntentConflict
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	for _, r := range resources {
		available, err := escrowIntentAvailable(ctx, tx, r)
		if err != nil {
			return "", err
		}
		if available < r.units {
			return "", ErrFuzzInsufficientBalance
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO local_fuzz_escrow_intents(campaign_id,body_hash,body_json,state) VALUES(?,?,?,'pending')`, body.CampaignID, hash, string(raw)); err != nil {
		return "", err
	}
	for _, r := range resources {
		if _, err := tx.ExecContext(ctx, `INSERT INTO local_fuzz_escrow_reservations(campaign_id,resource_kind,address,units) VALUES(?,?,?,?)`, body.CampaignID, r.kind, r.address, r.units); err != nil {
			return "", err
		}
	}
	return hash, tx.Commit()
}

// lockEscrowIntentStore acquires SQLite's write lock BEFORE reading availability.
// A process-local mutex cannot serialize separate services or DB handles.
func lockEscrowIntentStore(ctx context.Context, tx *sql.Tx) error {
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS local_fuzz_escrow_intent_lock (id INTEGER PRIMARY KEY CHECK(id=1), value INTEGER NOT NULL)`,
		`INSERT OR IGNORE INTO local_fuzz_escrow_intent_lock VALUES(1,0)`,
		`UPDATE local_fuzz_escrow_intent_lock SET value=0 WHERE id=1`,
		`CREATE TABLE IF NOT EXISTS local_fuzz_escrow_intents (campaign_id TEXT PRIMARY KEY, body_hash TEXT NOT NULL UNIQUE, body_json TEXT NOT NULL, state TEXT NOT NULL CHECK(state IN ('pending','cancelled')))`,
		`CREATE TABLE IF NOT EXISTS local_fuzz_escrow_reservations (campaign_id TEXT NOT NULL REFERENCES local_fuzz_escrow_intents(campaign_id), resource_kind TEXT NOT NULL CHECK(resource_kind IN ('hmc','sup','prepaid')), address TEXT NOT NULL, units INTEGER NOT NULL CHECK(units>0), PRIMARY KEY(campaign_id,resource_kind,address))`,
		`CREATE INDEX IF NOT EXISTS local_fuzz_escrow_reservation_resource ON local_fuzz_escrow_reservations(resource_kind,address)`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

func escrowIntentAvailable(ctx context.Context, tx *sql.Tx, r escrowReservationResource) (uint64, error) {
	var balance uint64
	query := `SELECT balance_units FROM accounts WHERE address=?`
	switch r.kind {
	case "sup":
		query = `SELECT COALESCE(balance_sup_units,0) FROM accounts WHERE address=?`
	case "prepaid":
		query = `SELECT balance_units FROM orders_prepaid WHERE address=?`
	case "hmc":
	default:
		return 0, fmt.Errorf("unknown reservation resource %q", r.kind)
	}
	err := tx.QueryRowContext(ctx, query, r.address).Scan(&balance)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	// Subtract individually: SQL SUM over hostile/corrupt rows can overflow signed
	// SQLite integers. Any over-reservation fails closed rather than wrapping.
	rows, err := tx.QueryContext(ctx, `SELECT units FROM local_fuzz_escrow_reservations WHERE resource_kind=? AND address=?`, r.kind, r.address)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var units uint64
		if err := rows.Scan(&units); err != nil {
			return 0, err
		}
		if units > balance {
			return 0, ErrFuzzInsufficientBalance
		}
		balance -= units
	}
	return balance, rows.Err()
}

// cancelFuzzEscrowIntent only cancels unqueued local intents. It is NOT the
// eventual public cancel API: once inclusion is wired, cancellation must share
// the block-selection/receipt locking protocol before releasing reservations.
func (s *Service) cancelFuzzEscrowIntent(ctx context.Context, campaignID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockEscrowIntentStore(ctx, tx); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE local_fuzz_escrow_intents SET state='cancelled' WHERE campaign_id=?`, campaignID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM local_fuzz_escrow_reservations WHERE campaign_id=?`, campaignID); err != nil {
		return err
	}
	return tx.Commit()
}
