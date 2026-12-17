package chain

// Inert accepted projection. No HTTP, producer, startup or dispatch callers.
import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"hackme/api/escrowv2"
)

var errEscrowPendingProjection = errors.New("chain: escrow accepted projection incomplete")

// projectEscrowAcceptedV2 consumes one accepted_pending_projection journal entry:
// debit the tenant prepaid claim exactly once when reserved, bind a launch-locked
// campaign from the sealed admission config, then release reservations. Canonical
// HMC/SUP were already moved by the open kernel — this path never touches them.
func (s *Service) projectEscrowAcceptedV2(ctx context.Context, operationID string) (string, error) {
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
	var configHash, configJSON, configOwner, configCampaign string
	if err := tx.QueryRowContext(ctx, `SELECT config_hash,config_json,owner_address,campaign_id FROM local_fuzz_escrow_pending_configs WHERE operation_id=?`, operationID).Scan(&configHash, &configJSON, &configOwner, &configCampaign); err != nil {
		return "", err
	}
	if configOwner != owner || configCampaign != campaign {
		return "", errEscrowIntentConflict
	}
	var work escrowPendingWorkV2
	if err := json.Unmarshal([]byte(configJSON), &work); err != nil {
		return "", err
	}
	sealed, sealedHash, err := work.seal()
	if err != nil || sealedHash != configHash || string(sealed) != configJSON {
		return "", errEscrowIntentConflict
	}
	var journalHash, journalOutcome, journalState string
	var journalHeight int64
	if err := tx.QueryRowContext(ctx, `SELECT body_hash,outcome,block_index,state FROM local_fuzz_escrow_reconciliation WHERE operation_id=?`, operationID).Scan(&journalHash, &journalOutcome, &journalHeight, &journalState); err != nil {
		return "", err
	}
	if journalHash != hash || journalOutcome != "accepted" || journalState != "accepted_pending_projection" || journalHeight <= 0 {
		return "", errEscrowIntentConflict
	}
	var receiptHash, receiptCampaign, receiptOutcome string
	var receiptHeight int64
	if err := tx.QueryRowContext(ctx, `SELECT campaign_id,body_hash,outcome,block_index FROM fuzz_escrow_open_receipts WHERE operation_id=?`, operationID).Scan(&receiptCampaign, &receiptHash, &receiptOutcome, &receiptHeight); err != nil {
		return "", err
	}
	if receiptHash != hash || receiptCampaign != campaign || receiptOutcome != "accepted" || receiptHeight != journalHeight {
		return "", errEscrowIntentConflict
	}
	var oldBodyHash, oldConfigHash string
	var oldHeight int64
	var oldPrepaid int
	err = tx.QueryRowContext(ctx, `SELECT body_hash,config_hash,block_index,prepaid_debited FROM local_fuzz_escrow_projections WHERE operation_id=?`, operationID).Scan(&oldBodyHash, &oldConfigHash, &oldHeight, &oldPrepaid)
	if err == nil {
		wantPrepaid := 0
		if body.Open.PayerAddress != "" {
			wantPrepaid = 1
		}
		if oldBodyHash != hash || oldConfigHash != configHash || oldHeight != journalHeight || oldPrepaid != wantPrepaid {
			return "", errEscrowIntentConflict
		}
		if err := verifyEscrowProjectedRelease(ctx, tx, operationID, campaign, owner, work, hash, configHash); err != nil {
			return "", err
		}
		return "projected", tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if err := verifyEscrowPendingResources(ctx, tx, body); err != nil {
		return "", err
	}
	var escrowRows int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_campaign_escrow WHERE campaign_id=?`, campaign).Scan(&escrowRows); err != nil || escrowRows != 1 {
		if err != nil {
			return "", err
		}
		return "", errEscrowIntentConflict
	}
	var existingCampaign int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_campaigns WHERE id=?`, campaign).Scan(&existingCampaign); err != nil {
		return "", err
	}
	if existingCampaign != 0 {
		return "", errEscrowIntentConflict
	}
	prepaidDebited := 0
	if body.Open.PayerAddress != "" {
		if err := s.debitOrdersPrepaidTx(ctx, tx, body.Open.PayerAddress, body.Open.DebitUnits); err != nil {
			return "", err
		}
		prepaidDebited = 1
	}
	now := time.Now().Unix()
	if journalHeight > 0 {
		// Prefer the committed inclusion time identity over wall clock when present.
		var blockTime int64
		if err := tx.QueryRowContext(ctx, `SELECT block_time FROM fuzz_escrow_open_receipts WHERE operation_id=?`, operationID).Scan(&blockTime); err == nil && blockTime > 0 {
			now = blockTime
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO fuzz_campaigns(id,campaign_type,status,title,description,owner_ref,task_id,target_ref,budget_runs,budget_seconds,config_json,summary_json,created_at,started_at,completed_at)
 VALUES(?,?,?,?,?,?,?,?,?,0,?,'{}',?,0,0)`,
		campaign, work.CampaignType, escrowCampaignAwaitingLaunch, work.Title, "", owner, work.TaskID, work.TargetRef, int64(body.Open.BudgetRuns), configJSON, now); err != nil {
		return "", err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO local_fuzz_escrow_projections(operation_id,campaign_id,body_hash,config_hash,block_index,prepaid_debited) VALUES(?,?,?,?,?,?)`,
		operationID, campaign, hash, configHash, journalHeight, prepaidDebited)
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
	for _, step := range []struct{ query, key string }{
		{`DELETE FROM local_fuzz_escrow_pending_delivery WHERE operation_id=?`, operationID},
		{`DELETE FROM local_fuzz_escrow_reservations WHERE campaign_id=?`, campaign},
	} {
		if _, err := tx.ExecContext(ctx, step.query, step.key); err != nil {
			return "", err
		}
	}
	if err := verifyEscrowProjectedRelease(ctx, tx, operationID, campaign, owner, work, hash, configHash); err != nil {
		return "", err
	}
	return "projected", tx.Commit()
}

func verifyEscrowProjectedRelease(ctx context.Context, tx *sql.Tx, operationID, campaign, owner string, work escrowPendingWorkV2, bodyHash, configHash string) error {
	var status, ownerRef, cfg, campType, title, target, task string
	var budget int64
	if err := tx.QueryRowContext(ctx, `SELECT status,owner_ref,config_json,campaign_type,title,target_ref,task_id,budget_runs FROM fuzz_campaigns WHERE id=?`, campaign).Scan(&status, &ownerRef, &cfg, &campType, &title, &target, &task, &budget); err != nil {
		return err
	}
	var storedCfg, storedHash string
	if err := tx.QueryRowContext(ctx, `SELECT config_json,config_hash FROM local_fuzz_escrow_pending_configs WHERE operation_id=?`, operationID).Scan(&storedCfg, &storedHash); err != nil {
		return err
	}
	if status != escrowCampaignAwaitingLaunch || ownerRef != owner || cfg != storedCfg || storedHash != configHash {
		return errEscrowPendingProjection
	}
	if campType != work.CampaignType || title != work.Title || target != work.TargetRef || task != work.TaskID {
		return errEscrowPendingProjection
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM local_fuzz_escrow_reservations WHERE campaign_id=?)+(SELECT COUNT(*) FROM local_fuzz_escrow_pending_delivery WHERE operation_id=?)`, campaign, operationID).Scan(&n); err != nil {
		return err
	}
	if n != 0 {
		return errEscrowPendingProjection
	}
	var projHash string
	if err := tx.QueryRowContext(ctx, `SELECT body_hash FROM local_fuzz_escrow_projections WHERE operation_id=? AND campaign_id=? AND config_hash=?`, operationID, campaign, configHash).Scan(&projHash); err != nil || projHash != bodyHash {
		if err != nil {
			return err
		}
		return errEscrowPendingProjection
	}
	return nil
}
