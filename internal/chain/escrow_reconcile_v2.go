package chain

// Receipt reconciliation for local v2 cursors. Recovery and dispatch call this.
import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"hackme/api/escrowv2"
)

// Only known, receipted business outcomes can authorize release. New outcomes
// require review here; unknown/corrupt data is not a rejection.
func escrowV2RejectedOutcome(outcome string) bool {
	switch outcome {
	case "invalid_terms", "invalid_custody", "campaign_conflict", "insufficient_balance", "insufficient_sup_fee", "counter_overflow", "platform_balance_overflow":
		return true
	}
	return false
}

// reconcileEscrowPendingV2 consumes one committed matching receipt atomically.
// Missing receipts NEVER reset selection. Accepted operations keep reservations
// until the separately implemented prepaid/campaign projection can consume them.
// A per-operation journal is the idempotency cursor; no global scan cursor can
// skip an owner record created after its receipt.
func (s *Service) reconcileEscrowPendingV2(ctx context.Context, operationID string) (string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err := lockEscrowIntentStore(ctx, tx); err != nil {
		return "", err
	}
	var campaign, raw, hash, admission, owner string
	if err := tx.QueryRowContext(ctx, `SELECT campaign_id,body_json,body_hash,state,owner_address FROM local_fuzz_escrow_pending_owners WHERE operation_id=?`, operationID).Scan(&campaign, &raw, &hash, &admission, &owner); err != nil {
		return "", err
	}
	body, err := escrowv2.DecodeCanonical([]byte(raw))
	if err != nil {
		return "", err
	}
	fingerprint, err := body.Fingerprint()
	if err != nil {
		return "", err
	}
	expectedOwner := body.Open.DebitAddress
	if body.Open.PayerAddress != "" {
		expectedOwner = body.Open.PayerAddress
	}
	if fingerprint != hash || body.OperationID != operationID || body.Open.CampaignID != campaign || owner != expectedOwner {
		return "", errEscrowIntentConflict
	}
	var receiptHash, receiptCampaign, outcome string
	var height int64
	err = tx.QueryRowContext(ctx, `SELECT campaign_id,body_hash,outcome,block_index FROM fuzz_escrow_open_receipts WHERE operation_id=?`, operationID).Scan(&receiptCampaign, &receiptHash, &outcome, &height)
	if errors.Is(err, sql.ErrNoRows) {
		state, err := escrowPendingDeliveryState(ctx, tx, operationID, admission)
		if err != nil {
			return "", err
		}
		return state, tx.Commit()
	}
	if err != nil {
		return "", err
	}
	if receiptHash != hash || receiptCampaign != campaign || height <= 0 {
		return "", errEscrowIntentConflict
	}
	state := "rejected"
	if outcome == "accepted" {
		state = "accepted_pending_projection"
	} else if !escrowV2RejectedOutcome(outcome) {
		return "", errEscrowIntentConflict
	}
	var oldHash, oldOutcome, oldState string
	var oldHeight int64
	err = tx.QueryRowContext(ctx, `SELECT body_hash,outcome,block_index,state FROM local_fuzz_escrow_reconciliation WHERE operation_id=?`, operationID).Scan(&oldHash, &oldOutcome, &oldHeight, &oldState)
	if err == nil {
		if oldHash != hash || oldOutcome != outcome || oldHeight != height || oldState != state {
			return "", errEscrowIntentConflict
		}
		if state == "accepted_pending_projection" {
			if err := verifyEscrowPendingResources(ctx, tx, body); err != nil {
				return "", err
			}
		} else if err := verifyEscrowRejectedRelease(ctx, tx, operationID, campaign); err != nil {
			return "", err
		}
		return state, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	// Cancellation racing with an unexpected inclusion must be reconciled by an
	// operator, not silently interpreted as ordinary receipt projection.
	if admission != "unqueued" {
		return "", errEscrowIntentTerminal
	}
	if err := verifyEscrowPendingResources(ctx, tx, body); err != nil {
		return "", err
	}
	if state == "rejected" {
		// A different accepted operation for this campaign retains its tombstone.
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM fuzz_campaign_escrow WHERE campaign_id=?)+(SELECT COUNT(*) FROM fuzz_escrow_open_receipts WHERE campaign_id=? AND outcome='accepted')`, campaign, campaign).Scan(&n); err != nil {
			return "", err
		}
		if n != 0 {
			return "", errEscrowIntentConflict
		}
		for _, step := range []struct{ query, key string }{
			{`DELETE FROM local_fuzz_escrow_pending_delivery WHERE operation_id=?`, operationID},
			{`UPDATE local_fuzz_escrow_intents SET state='cancelled' WHERE campaign_id=?`, campaign},
			{`DELETE FROM local_fuzz_escrow_reservations WHERE campaign_id=?`, campaign},
		} {
			if _, err := tx.ExecContext(ctx, step.query, step.key); err != nil {
				return "", err
			}
		}
		if err := s.deleteEscrowSUPHoldTx(ctx, tx, campaign); err != nil {
			return "", err
		}
		if err := verifyEscrowRejectedRelease(ctx, tx, operationID, campaign); err != nil {
			return "", err
		}
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO local_fuzz_escrow_reconciliation(operation_id,body_hash,outcome,block_index,state) VALUES(?,?,?,?,?)`, operationID, hash, outcome, height, state)
	if err != nil {
		return "", err
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return "", err
	}
	if inserted != 1 {
		return "", errEscrowIntentConflict
	}
	return state, tx.Commit()
}

// Verify identities and every reserved resource, not current canonical funding:
// an included competing spend is allowed to exhaust funding after admission.
// Must run under the intent writer lock, before first journal insertion.
func verifyEscrowPendingResources(ctx context.Context, tx *sql.Tx, body escrowv2.Body) error {
	if err := body.ValidateTerms(); err != nil {
		return err
	}
	if escrowV2TermsCode(body.Open) != "" {
		return errEscrowIntentConflict
	}
	raw, err := json.Marshal(body.Open)
	if err != nil {
		return err
	}
	hash := (BlockTx{Kind: "local_fuzz_escrow_intent_v1", Body: raw}).HashHex()
	var storedHash, storedBody, state string
	if err := tx.QueryRowContext(ctx, `SELECT body_hash,body_json,state FROM local_fuzz_escrow_intents WHERE campaign_id=?`, body.Open.CampaignID).Scan(&storedHash, &storedBody, &state); err != nil {
		return err
	}
	if storedHash != hash || storedBody != string(raw) || state != "pending" {
		return errEscrowIntentConflict
	}
	expected := map[[2]string]uint64{{"hmc", body.Open.DebitAddress}: body.Open.DebitUnits}
	if body.Open.FeeSUPUnits > 0 {
		expected[[2]string{"sup", body.Open.DebitAddress}] = body.Open.FeeSUPUnits
	}
	if body.Open.PayerAddress != "" {
		expected[[2]string{"prepaid", body.Open.PayerAddress}] = body.Open.DebitUnits
	}
	rows, err := tx.QueryContext(ctx, `SELECT resource_kind,address,units FROM local_fuzz_escrow_reservations WHERE campaign_id=?`, body.Open.CampaignID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, address string
		var units uint64
		if err := rows.Scan(&kind, &address, &units); err != nil {
			return err
		}
		key := [2]string{kind, address}
		want, ok := expected[key]
		if !ok || units != want {
			return errEscrowIntentConflict
		}
		delete(expected, key)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(expected) != 0 {
		return errEscrowIntentConflict
	}
	return nil
}

func verifyEscrowRejectedRelease(ctx context.Context, tx *sql.Tx, operationID, campaign string) error {
	var state string
	if err := tx.QueryRowContext(ctx, `SELECT state FROM local_fuzz_escrow_intents WHERE campaign_id=?`, campaign).Scan(&state); err != nil {
		return err
	}
	if state != "cancelled" {
		return errEscrowIntentConflict
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM local_fuzz_escrow_reservations WHERE campaign_id=?)+(SELECT COUNT(*) FROM local_fuzz_escrow_pending_delivery WHERE operation_id=?)+(SELECT COUNT(*) FROM local_fuzz_escrow_projections WHERE operation_id=?)`, campaign, operationID, operationID).Scan(&n); err != nil {
		return err
	}
	if n != 0 {
		return errEscrowIntentConflict
	}
	return nil
}
