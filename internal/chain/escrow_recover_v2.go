package chain

// Inert local recovery rehearsal. No HTTP, startup, producer or coordinator
// callers. Restores local projection/outbox cursors from canonical receipts
// without requeueing, refunding, ACK'ing dispatch, or treating a missing
// receipt as omission.
import (
	"context"
	"database/sql"
	"errors"

	"hackme/api/escrowv2"
)

// recoverEscrowLocalV2 advances every unqueued owner cursor that can move from
// a matching canonical receipt: reconcile → project → enqueue. It never
// releases a selected body, never invents an omission, never ACKs dispatch,
// and never requeues or refunds. Safe after VACUUM INTO restore + receipt
// resync; partial per-operation commits are intentional and idempotent.
func (s *Service) recoverEscrowLocalV2(ctx context.Context) (map[string]string, error) {
	ops, err := s.listEscrowRecoverCandidatesV2(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(ops))
	var first error
	for _, op := range ops {
		state, err := s.advanceEscrowLocalV2(ctx, op)
		if err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		if state != "" {
			out[op] = state
		}
	}
	return out, first
}

func (s *Service) listEscrowRecoverCandidatesV2(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT operation_id FROM local_fuzz_escrow_pending_owners WHERE state='unqueued' ORDER BY operation_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ops []string
	for rows.Next() {
		var op string
		if err := rows.Scan(&op); err != nil {
			return nil, err
		}
		ops = append(ops, op)
	}
	return ops, rows.Err()
}

func (s *Service) advanceEscrowLocalV2(ctx context.Context, operationID string) (string, error) {
	current, err := s.currentEscrowLocalStateV2(ctx, operationID)
	if err != nil {
		return "", err
	}
	switch current {
	case "projected":
		return s.enqueueEscrowDispatchV2(ctx, operationID)
	case "dispatch_pending", "dispatched", "rejected", "omitted":
		return current, nil
	}
	state, err := s.reconcileEscrowPendingV2(ctx, operationID)
	if err != nil {
		return "", err
	}
	switch state {
	case "accepted_pending_projection":
		state, err = s.projectEscrowAcceptedV2(ctx, operationID)
		if err != nil {
			return "", err
		}
		if state != "projected" {
			return state, nil
		}
		fallthrough
	case "projected":
		return s.enqueueEscrowDispatchV2(ctx, operationID)
	case "dispatch_pending", "dispatched", "rejected", "omitted", "selected", "queued", "unqueued":
		return state, nil
	default:
		return "", errEscrowIntentConflict
	}
}

func (s *Service) currentEscrowLocalStateV2(ctx context.Context, operationID string) (string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err := lockEscrowIntentStore(ctx, tx); err != nil {
		return "", err
	}
	var admission string
	if err := tx.QueryRowContext(ctx, `SELECT state FROM local_fuzz_escrow_pending_owners WHERE operation_id=?`, operationID).Scan(&admission); err != nil {
		return "", err
	}
	state, err := escrowPendingDeliveryState(ctx, tx, operationID, admission)
	if err != nil {
		return "", err
	}
	return state, tx.Commit()
}

// releaseEscrowSelectedOmissionV2 is the only path that may release a selected
// body without a matching receipt. committedHeight and selectionKey must be
// supplied by the producer/import path that observed the committed set; a
// restart, missing pool row or recoverEscrowLocalV2 scan must never call this.
func (s *Service) releaseEscrowSelectedOmissionV2(ctx context.Context, operationID, selectionKey string, committedHeight int64) (string, error) {
	if len(selectionKey) == 0 || len(selectionKey) > 128 || committedHeight <= 0 {
		return "", errEscrowIntentConflict
	}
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
	if admission != "unqueued" {
		return "", errEscrowIntentTerminal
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
	var receiptCount int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_escrow_open_receipts WHERE operation_id=?`, operationID).Scan(&receiptCount); err != nil {
		return "", err
	}
	if receiptCount != 0 {
		return "", errEscrowIntentConflict
	}
	var oldHash, oldOutcome, oldState string
	var oldHeight int64
	err = tx.QueryRowContext(ctx, `SELECT body_hash,outcome,block_index,state FROM local_fuzz_escrow_reconciliation WHERE operation_id=?`, operationID).Scan(&oldHash, &oldOutcome, &oldHeight, &oldState)
	if err == nil {
		if oldHash != hash || oldOutcome != "omitted" || oldHeight != committedHeight || oldState != "omitted" {
			return "", errEscrowIntentConflict
		}
		if err := verifyEscrowRejectedRelease(ctx, tx, operationID, campaign); err != nil {
			return "", err
		}
		return "omitted", tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	var deliveryState, storedKey string
	err = tx.QueryRowContext(ctx, `SELECT state,selection_key FROM local_fuzz_escrow_pending_delivery WHERE operation_id=?`, operationID).Scan(&deliveryState, &storedKey)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errEscrowIntentConflict
	}
	if err != nil {
		return "", err
	}
	if deliveryState != "selected" {
		return "", errEscrowIntentConflict
	}
	if storedKey != selectionKey {
		return "", errEscrowPendingSelected
	}
	if err := verifyEscrowPendingResources(ctx, tx, body); err != nil {
		return "", err
	}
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
	result, err := tx.ExecContext(ctx, `INSERT INTO local_fuzz_escrow_reconciliation(operation_id,body_hash,outcome,block_index,state) VALUES(?,?,?,?,?)`,
		operationID, hash, "omitted", committedHeight, "omitted")
	if err != nil {
		return "", err
	}
	inserted, err := result.RowsAffected()
	if err != nil || inserted != 1 {
		if err != nil {
			return "", err
		}
		return "", errEscrowIntentConflict
	}
	return "omitted", tx.Commit()
}
