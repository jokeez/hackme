package chain

// Dispatch outbox for projected v2 opens. The hub worker ACKs and launches.
import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"
)

var errEscrowDispatchAck = errors.New("chain: escrow dispatch ack conflict")

func escrowDispatchKey(operationID, campaignID, bodyHash string) string {
	sum := sha256.Sum256([]byte("local_fuzz_escrow_dispatch_v1\x1f" + operationID + "\x1f" + campaignID + "\x1f" + bodyHash))
	return hex.EncodeToString(sum[:])
}

// enqueueEscrowDispatchV2 records a durable pending dispatch after a successful
// local projection. It does not contact the coordinator, unlock the campaign, or
// authorize workers. Retries return the same pending/acked state.
func (s *Service) enqueueEscrowDispatchV2(ctx context.Context, operationID string) (string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err := lockEscrowIntentStore(ctx, tx); err != nil {
		return "", err
	}
	state, bodyHash, configHash, campaign, err := loadEscrowProjectedIdentity(ctx, tx, operationID)
	if err != nil {
		return "", err
	}
	if state != "projected" && state != "dispatch_pending" && state != "dispatched" {
		return "", errEscrowIntentConflict
	}
	var status string
	err = tx.QueryRowContext(ctx, `SELECT status FROM local_fuzz_escrow_dispatch_outbox WHERE operation_id=?`, operationID).Scan(&status)
	if err == nil {
		if err := verifyEscrowDispatchRow(ctx, tx, operationID, campaign, bodyHash, configHash, status); err != nil {
			return "", err
		}
		out := "dispatch_pending"
		if status == "acked" {
			out = "dispatched"
		}
		return out, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if state != "projected" {
		return "", errEscrowIntentConflict
	}
	key := escrowDispatchKey(operationID, campaign, bodyHash)
	now := time.Now().Unix()
	if now <= 0 {
		now = 1
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO local_fuzz_escrow_dispatch_outbox(operation_id,campaign_id,dispatch_key,body_hash,config_hash,status,ack_token,created_at,acked_at) VALUES(?,?,?,?,?,'pending','',?,0)`,
		operationID, campaign, key, bodyHash, configHash, now)
	if err != nil {
		return "", err
	}
	n, err := result.RowsAffected()
	if err != nil || n != 1 {
		if err != nil {
			return "", err
		}
		return "", errEscrowIntentConflict
	}
	return "dispatch_pending", tx.Commit()
}

// ackEscrowDispatchV2 records a durable external acknowledgement for one
// dispatch_key. The same token may be replayed; a different token fails closed.
// Only after ACK does the launch-locked campaign flip to planned (still not
// wired to runners from this package).
func (s *Service) ackEscrowDispatchV2(ctx context.Context, operationID, ackToken string) (string, error) {
	if n := len([]byte(ackToken)); n < 1 || n > 128 {
		return "", errEscrowDispatchAck
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err := lockEscrowIntentStore(ctx, tx); err != nil {
		return "", err
	}
	_, bodyHash, configHash, campaign, err := loadEscrowProjectedIdentity(ctx, tx, operationID)
	if err != nil {
		return "", err
	}
	var status, token string
	var ackedAt int64
	err = tx.QueryRowContext(ctx, `SELECT status,ack_token,acked_at FROM local_fuzz_escrow_dispatch_outbox WHERE operation_id=?`, operationID).Scan(&status, &token, &ackedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errEscrowIntentConflict
	}
	if err != nil {
		return "", err
	}
	if err := verifyEscrowDispatchRow(ctx, tx, operationID, campaign, bodyHash, configHash, status); err != nil {
		return "", err
	}
	now := time.Now().Unix()
	if now <= 0 {
		now = 1
	}
	if status == "acked" {
		if token != ackToken || ackedAt <= 0 {
			return "", errEscrowDispatchAck
		}
		if err := verifyEscrowDispatchSettled(ctx, tx, campaign); err != nil {
			return "", err
		}
		return "dispatched", tx.Commit()
	}
	res, err := tx.ExecContext(ctx, `UPDATE local_fuzz_escrow_dispatch_outbox SET status='acked',ack_token=?,acked_at=? WHERE operation_id=? AND status='pending' AND ack_token='' AND acked_at=0`, ackToken, now, operationID)
	if err != nil {
		return "", err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		if err != nil {
			return "", err
		}
		return "", errEscrowIntentConflict
	}
	var campStatus string
	if err := tx.QueryRowContext(ctx, `SELECT status FROM fuzz_campaigns WHERE id=?`, campaign).Scan(&campStatus); err != nil {
		return "", err
	}
	// A campaign cancelled or completed before ACK must not be flipped back to
	// planned. Record the acknowledgement so the pending outbox can drain.
	if campStatus == "cancelled" || campStatus == "completed" {
		return "dispatched", tx.Commit()
	}
	camp, err := tx.ExecContext(ctx, `UPDATE fuzz_campaigns SET status='planned' WHERE id=? AND status=?`, campaign, escrowCampaignAwaitingLaunch)
	if err != nil {
		return "", err
	}
	cn, err := camp.RowsAffected()
	if err != nil || cn != 1 {
		if err != nil {
			return "", err
		}
		return "", errEscrowIntentConflict
	}
	if err := verifyEscrowDispatchUnlocked(ctx, tx, campaign); err != nil {
		return "", err
	}
	return "dispatched", tx.Commit()
}

func loadEscrowProjectedIdentity(ctx context.Context, tx *sql.Tx, operationID string) (state, bodyHash, configHash, campaign string, err error) {
	var admission string
	if err = tx.QueryRowContext(ctx, `SELECT campaign_id,body_hash,state FROM local_fuzz_escrow_pending_owners WHERE operation_id=?`, operationID).Scan(&campaign, &bodyHash, &admission); err != nil {
		return
	}
	state, err = escrowPendingDeliveryState(ctx, tx, operationID, admission)
	if err != nil {
		return
	}
	if err = tx.QueryRowContext(ctx, `SELECT config_hash FROM local_fuzz_escrow_projections WHERE operation_id=? AND campaign_id=? AND body_hash=?`, operationID, campaign, bodyHash).Scan(&configHash); err != nil {
		return
	}
	return
}

func verifyEscrowDispatchRow(ctx context.Context, tx *sql.Tx, operationID, campaign, bodyHash, configHash, status string) error {
	var gotCampaign, gotKey, gotBody, gotConfig string
	if err := tx.QueryRowContext(ctx, `SELECT campaign_id,dispatch_key,body_hash,config_hash FROM local_fuzz_escrow_dispatch_outbox WHERE operation_id=?`, operationID).Scan(&gotCampaign, &gotKey, &gotBody, &gotConfig); err != nil {
		return err
	}
	wantKey := escrowDispatchKey(operationID, campaign, bodyHash)
	if gotCampaign != campaign || gotBody != bodyHash || gotConfig != configHash || gotKey != wantKey {
		return errEscrowIntentConflict
	}
	if status != "pending" && status != "acked" {
		return errEscrowIntentConflict
	}
	return nil
}

func verifyEscrowDispatchUnlocked(ctx context.Context, tx *sql.Tx, campaign string) error {
	var status string
	if err := tx.QueryRowContext(ctx, `SELECT status FROM fuzz_campaigns WHERE id=?`, campaign).Scan(&status); err != nil {
		return err
	}
	if status != "planned" {
		return errEscrowIntentConflict
	}
	return nil
}

func verifyEscrowDispatchSettled(ctx context.Context, tx *sql.Tx, campaign string) error {
	var status string
	if err := tx.QueryRowContext(ctx, `SELECT status FROM fuzz_campaigns WHERE id=?`, campaign).Scan(&status); err != nil {
		return err
	}
	switch status {
	case "planned", "cancelled", "completed":
		return nil
	default:
		return errEscrowIntentConflict
	}
}
