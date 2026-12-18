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
	terms := escrowV2TermsFromLegacy(body)
	legacyZeroFee := body.FeeAsset == "" && body.FeeBurnUnits == 0 && body.FeePlatformUnits == 0 && body.FeeSUPUnits == 0
	validationTerms := terms
	if legacyZeroFee {
		validationTerms.FeeAsset = FeeAssetHMC
	}
	if code := escrowV2TermsCode(validationTerms); code != "" {
		return "", fmt.Errorf("chain: invalid escrow intent: %s", code)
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
	raw, err := json.Marshal(terms)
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
	if err := rejectOwnerBoundEscrowIntent(ctx, tx, body.CampaignID); err != nil {
		return "", err
	}
	var oldHash, state, oldJSON string
	err = tx.QueryRowContext(ctx, `SELECT body_hash, state, body_json FROM local_fuzz_escrow_intents WHERE campaign_id=?`, body.CampaignID).Scan(&oldHash, &state, &oldJSON)
	if err == nil {
		if state != "pending" {
			return "", errEscrowIntentTerminal
		}
		if oldHash != hash {
			// Upgrade only a verified old typed body with identical economic terms.
			// Keep every resource reservation intact under the same write lock.
			var legacy FuzzEscrowOpenBody
			if json.Unmarshal([]byte(oldJSON), &legacy) != nil {
				return "", errEscrowIntentConflict
			}
			legacyRaw, marshalErr := json.Marshal(legacy)
			legacyTerms := escrowV2TermsFromLegacy(legacy)
			if marshalErr != nil || string(legacyRaw) != oldJSON ||
				(BlockTx{Kind: "local_fuzz_escrow_intent_v1", Body: legacyRaw}).HashHex() != oldHash ||
				legacyTerms != terms {
				return "", errEscrowIntentConflict
			}
			if _, err := tx.ExecContext(ctx, `UPDATE local_fuzz_escrow_intents SET body_hash=?,body_json=? WHERE campaign_id=?`, hash, string(raw), body.CampaignID); err != nil {
				return "", err
			}
		}
		return hash, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if legacyZeroFee {
		return "", fmt.Errorf("chain: invalid escrow intent: fee asset required")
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
	res, err := tx.ExecContext(ctx, `UPDATE local_fuzz_escrow_intent_lock SET value=0 WHERE id=1`)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("chain: escrow reservation lock row missing")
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

// reservedEscrowUnits is the local v2 hold for one resource. Missing reservation
// tables mean nothing is held. Consensus transfer apply must not call this:
// local reservations are not a block-validity input.
func (s *Service) reservedEscrowUnits(ctx context.Context, kind, address string) (uint64, error) {
	address = strings.TrimSpace(address)
	if s == nil || address == "" {
		return 0, nil
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='local_fuzz_escrow_reservations'`).Scan(&n); err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT units FROM local_fuzz_escrow_reservations WHERE resource_kind=? AND address=?`, kind, address)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var reserved uint64
	for rows.Next() {
		var units uint64
		if err := rows.Scan(&units); err != nil {
			return 0, err
		}
		if reserved+units < reserved {
			return 0, ErrFuzzInsufficientBalance
		}
		reserved += units
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if kind == "sup" {
		held, err := s.reservedEscrowSUPHoldUnits(ctx, address)
		if err != nil {
			return 0, err
		}
		if reserved+held < reserved {
			return 0, ErrFuzzInsufficientBalance
		}
		reserved += held
	}
	return reserved, nil
}

func (s *Service) reservedEscrowSUPHoldUnits(ctx context.Context, address string) (uint64, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='local_fuzz_escrow_sup_holds'`).Scan(&n); err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT units FROM local_fuzz_escrow_sup_holds WHERE address=?`, address)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var reserved uint64
	for rows.Next() {
		var units uint64
		if err := rows.Scan(&units); err != nil {
			return 0, err
		}
		if reserved+units < reserved {
			return 0, ErrFuzzInsufficientBalance
		}
		reserved += units
	}
	return reserved, rows.Err()
}

// ReserveEscrowSUPDiscount holds a signed audit discount until the post-inclusion
// burn is submitted. The hold is local-only and is not a consensus apply input.
func (s *Service) ReserveEscrowSUPDiscount(ctx context.Context, campaignID, address string, units uint64) error {
	campaignID = strings.TrimSpace(campaignID)
	address = strings.TrimSpace(address)
	if campaignID == "" || address == "" || units == 0 {
		return nil
	}
	var bal uint64
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(balance_sup_units,0) FROM accounts WHERE address=?`, address).Scan(&bal); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	blocked, err := s.escrowReservationBlocksSpend(ctx, "sup", address, bal, units)
	if err != nil {
		return err
	}
	if blocked {
		return ErrFuzzInsufficientBalance
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO local_fuzz_escrow_sup_holds(campaign_id,address,units) VALUES(?,?,?)
 ON CONFLICT(campaign_id) DO UPDATE SET address=excluded.address, units=excluded.units`, campaignID, address, units)
	return err
}

func (s *Service) ReleaseEscrowSUPDiscount(ctx context.Context, campaignID string) error {
	campaignID = strings.TrimSpace(campaignID)
	if campaignID == "" {
		return nil
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='local_fuzz_escrow_sup_holds'`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM local_fuzz_escrow_sup_holds WHERE campaign_id=?`, campaignID)
	return err
}

func (s *Service) deleteEscrowSUPHoldTx(ctx context.Context, tx *sql.Tx, campaignID string) error {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='local_fuzz_escrow_sup_holds'`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM local_fuzz_escrow_sup_holds WHERE campaign_id=?`, campaignID)
	return err
}

func (s *Service) escrowReservationBlocksSpend(ctx context.Context, kind, address string, balance, spend uint64) (bool, error) {
	reserved, err := s.reservedEscrowUnits(ctx, kind, address)
	if err != nil {
		return true, err
	}
	if reserved == 0 {
		return false, nil
	}
	if reserved > balance || balance-reserved < spend {
		return true, nil
	}
	return false, nil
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
	if err := rejectOwnerBoundEscrowIntent(ctx, tx, campaignID); err != nil {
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
	if err := s.deleteEscrowSUPHoldTx(ctx, tx, campaignID); err != nil {
		return err
	}
	return tx.Commit()
}

// Called under the intent write lock. Ownerless helpers may never adopt or
// cancel owner-bound operations. Fuzz-only stores intentionally lack this table.
func rejectOwnerBoundEscrowIntent(ctx context.Context, tx *sql.Tx, campaignID string) error {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='local_fuzz_escrow_pending_owners'`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return nil
	}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM local_fuzz_escrow_pending_owners WHERE campaign_id=?`, campaignID).Scan(&n); err != nil {
		return err
	}
	if n != 0 {
		return errEscrowIntentConflict
	}
	return nil
}
