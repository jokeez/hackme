package chain

// Inert local delivery handshake. No producer/HTTP call sites. Never insert
// these bodies into economy_pool until dispatch/activation/recovery are ready.
import (
	"context"
	"database/sql"
	"errors"

	"hackme/api/escrowv2"
)

var errEscrowPendingSelected = errors.New("chain: escrow pending operation selected")

// Caller holds the local intent write lock before every lifecycle read/write.
func escrowPendingDeliveryState(ctx context.Context, tx *sql.Tx, operationID, admissionState string) (string, error) {
	if admissionState != "unqueued" {
		return admissionState, nil
	}
	var dispatchStatus string
	err := tx.QueryRowContext(ctx, `SELECT d.status FROM local_fuzz_escrow_dispatch_outbox d
 JOIN local_fuzz_escrow_projections p ON p.operation_id=d.operation_id AND p.campaign_id=d.campaign_id AND p.body_hash=d.body_hash AND p.config_hash=d.config_hash
 JOIN local_fuzz_escrow_reconciliation j ON j.operation_id=p.operation_id AND j.body_hash=p.body_hash AND j.block_index=p.block_index AND j.state='accepted_pending_projection'
 JOIN fuzz_escrow_open_receipts r ON r.operation_id=p.operation_id AND r.body_hash=p.body_hash AND r.outcome='accepted' AND r.block_index=p.block_index
 JOIN local_fuzz_escrow_pending_configs c ON c.operation_id=p.operation_id AND c.config_hash=p.config_hash AND c.campaign_id=p.campaign_id
 WHERE d.operation_id=?`, operationID).Scan(&dispatchStatus)
	if err == nil {
		switch dispatchStatus {
		case "acked":
			return "dispatched", nil
		case "pending":
			return "dispatch_pending", nil
		default:
			return "", errEscrowIntentConflict
		}
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	var projected int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM local_fuzz_escrow_projections p JOIN local_fuzz_escrow_reconciliation j ON j.operation_id=p.operation_id AND j.body_hash=p.body_hash AND j.block_index=p.block_index AND j.state='accepted_pending_projection' JOIN fuzz_escrow_open_receipts r ON r.operation_id=p.operation_id AND r.body_hash=p.body_hash AND r.outcome='accepted' AND r.block_index=p.block_index JOIN local_fuzz_escrow_pending_configs c ON c.operation_id=p.operation_id AND c.config_hash=p.config_hash AND c.campaign_id=p.campaign_id WHERE p.operation_id=?`, operationID).Scan(&projected); err != nil {
		return "", err
	}
	if projected == 1 {
		return "projected", nil
	}
	if projected != 0 {
		return "", errEscrowIntentConflict
	}
	var state, outcome string
	err = tx.QueryRowContext(ctx, `SELECT state,outcome FROM local_fuzz_escrow_reconciliation WHERE operation_id=?`, operationID).Scan(&state, &outcome)
	if err == nil {
		if state == "omitted" && outcome == "omitted" {
			// Explicit omission has no receipt by construction; require the
			// terminal release invariants instead of a receipt join.
			var campaign string
			if err := tx.QueryRowContext(ctx, `SELECT campaign_id FROM local_fuzz_escrow_pending_owners WHERE operation_id=?`, operationID).Scan(&campaign); err != nil {
				return "", err
			}
			if err := verifyEscrowRejectedRelease(ctx, tx, operationID, campaign); err != nil {
				return "", err
			}
			var receipts int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_escrow_open_receipts WHERE operation_id=?`, operationID).Scan(&receipts); err != nil || receipts != 0 {
				if err != nil {
					return "", err
				}
				return "", errEscrowIntentConflict
			}
			return "omitted", nil
		}
		var matching int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM local_fuzz_escrow_reconciliation j JOIN fuzz_escrow_open_receipts r ON r.operation_id=j.operation_id AND r.body_hash=j.body_hash AND r.outcome=j.outcome AND r.block_index=j.block_index JOIN local_fuzz_escrow_pending_owners o ON o.operation_id=j.operation_id AND o.body_hash=r.body_hash AND o.campaign_id=r.campaign_id WHERE j.operation_id=?`, operationID).Scan(&matching); err != nil {
			return "", err
		}
		if matching != 1 {
			return "", errEscrowIntentConflict
		}
		return state, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	err = tx.QueryRowContext(ctx, `SELECT state FROM local_fuzz_escrow_pending_delivery WHERE operation_id=?`, operationID).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return "unqueued", nil
	}
	return state, err
}

func escrowPendingHasCanonicalResult(ctx context.Context, tx *sql.Tx, operationID, campaign string) (bool, error) {
	var n int
	err := tx.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM fuzz_escrow_open_receipts WHERE operation_id=? OR (campaign_id=? AND outcome='accepted'))+(SELECT COUNT(*) FROM fuzz_campaign_escrow WHERE campaign_id=?)`, operationID, campaign, campaign).Scan(&n)
	return n != 0, err
}

// queueEscrowPendingV2 queues the already authenticated immutable body. Queueing
// does not assert continued funding or authorize campaign/worker creation.
func (s *Service) queueEscrowPendingV2(ctx context.Context, owner, operationID string) (escrowPendingStatus, error) {
	out := escrowPendingStatus{OperationID: operationID}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	if err := lockEscrowIntentStore(ctx, tx); err != nil {
		return out, err
	}
	var storedOwner, admission string
	if err := tx.QueryRowContext(ctx, `SELECT owner_address,campaign_id,body_hash,state FROM local_fuzz_escrow_pending_owners WHERE operation_id=?`, operationID).Scan(&storedOwner, &out.CampaignID, &out.BodyHash, &admission); err != nil {
		return out, err
	}
	if owner == "" || owner != storedOwner {
		return out, errEscrowPendingOwner
	}
	out.State, err = escrowPendingDeliveryState(ctx, tx, operationID, admission)
	if err != nil {
		return out, err
	}
	if out.State == "cancelled" {
		return out, errEscrowIntentTerminal
	}
	terminal, err := escrowPendingHasCanonicalResult(ctx, tx, operationID, out.CampaignID)
	if err != nil {
		return out, err
	}
	if terminal {
		return out, errEscrowIntentTerminal
	}
	if out.State == "unqueued" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO local_fuzz_escrow_pending_delivery(operation_id,state) VALUES(?,'queued')`, operationID); err != nil {
			return out, err
		}
		out.State = "queued"
	}
	return out, tx.Commit()
}

// selectEscrowPendingV2 persists selection BEFORE returning bytes. The stable
// selection key identifies a candidate, not a lease. No timeout, restart, missing
// pool row or changed key can reset selection or release its reservations.
// The eventual real producer must use this protocol before offering the body;
// real inclusion/omission reconciliation is deliberately not implemented here.
func (s *Service) selectEscrowPendingV2(ctx context.Context, operationID, selectionKey string) (BlockTx, error) {
	var out BlockTx
	if len(selectionKey) == 0 || len(selectionKey) > 128 {
		return out, errEscrowIntentConflict
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	if err := lockEscrowIntentStore(ctx, tx); err != nil {
		return out, err
	}
	var admission, campaign, raw, hash string
	if err := tx.QueryRowContext(ctx, `SELECT campaign_id,body_json,body_hash,state FROM local_fuzz_escrow_pending_owners WHERE operation_id=?`, operationID).Scan(&campaign, &raw, &hash, &admission); err != nil {
		return out, err
	}
	state, err := escrowPendingDeliveryState(ctx, tx, operationID, admission)
	if err != nil {
		return out, err
	}
	if state != "queued" && state != "selected" {
		return out, errEscrowIntentTerminal
	}
	terminal, err := escrowPendingHasCanonicalResult(ctx, tx, operationID, campaign)
	if err != nil {
		return out, err
	}
	if terminal {
		return out, errEscrowIntentTerminal
	}
	body, err := escrowv2.DecodeCanonical([]byte(raw))
	if err != nil {
		return out, err
	}
	fingerprint, err := body.Fingerprint()
	if err != nil {
		return out, err
	}
	if fingerprint != hash || body.OperationID != operationID || body.Open.CampaignID != campaign {
		return out, errEscrowIntentConflict
	}
	if err := body.ValidateTerms(); err != nil {
		return out, err
	}
	if state == "selected" {
		var oldKey string
		if err := tx.QueryRowContext(ctx, `SELECT selection_key FROM local_fuzz_escrow_pending_delivery WHERE operation_id=?`, operationID).Scan(&oldKey); err != nil {
			return out, err
		}
		if oldKey != selectionKey {
			return out, errEscrowPendingSelected
		}
	} else {
		if _, err := tx.ExecContext(ctx, `UPDATE local_fuzz_escrow_pending_delivery SET state='selected',selection_key=? WHERE operation_id=?`, selectionKey, operationID); err != nil {
			return out, err
		}
	}
	if err := tx.Commit(); err != nil {
		return out, err
	}
	return BlockTx{Kind: escrowv2.Kind, Body: []byte(raw)}, nil
}

// Owner-aware cancellation permits unqueued/queued operations only. Selected
// bodies remain locked even if the local producer crashes or omits the body.
func (s *Service) cancelQueuedEscrowPendingV2(ctx context.Context, owner, operationID string) error {
	return s.cancelEscrowPendingV2(ctx, owner, operationID, true)
}
