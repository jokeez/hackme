package chain

// Pending-admission storage. HTTP and the producer call this after authentication.
// authenticatedOwner must come from authentication, never from request JSON.
import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"hackme/api/escrowv2"
)

var errEscrowPendingOwner = errors.New("chain: escrow pending owner mismatch")

type escrowPendingStatus struct {
	OperationID string
	CampaignID  string
	BodyHash    string
	State       string // unqueued, queued, selected, cancelled, accepted_pending_projection, projected, dispatch_pending, dispatched or rejected; never a spendable escrow
}

func (s *Service) admitEscrowPendingV2(ctx context.Context, authenticatedOwner string, b escrowv2.Body, work escrowPendingWorkV2) (escrowPendingStatus, error) {
	out := escrowPendingStatus{OperationID: b.OperationID, CampaignID: b.Open.CampaignID, State: "unqueued"}
	if err := b.ValidateTerms(); err != nil {
		return out, err
	}
	if code := escrowV2TermsCode(b.Open); code != "" {
		return out, errors.New("chain: " + code)
	}
	slim, _, err := splitEscrowPendingCorpus(work.Config)
	if err != nil {
		return out, err
	}
	work.Config = slim
	configRaw, configHash, err := work.seal()
	if err != nil {
		return out, err
	}
	owner := b.Open.DebitAddress
	if b.Open.PayerAddress != "" {
		owner = b.Open.PayerAddress
	}
	if authenticatedOwner == "" || authenticatedOwner != owner {
		return out, errEscrowPendingOwner
	}
	raw, err := b.CanonicalJSON()
	if err != nil {
		return out, err
	}
	out.BodyHash, err = b.Fingerprint()
	if err != nil {
		return out, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	if err := lockEscrowIntentStore(ctx, tx); err != nil {
		return out, err
	}
	var oldOwner, oldHash, oldCampaign, oldBody, state string
	err = tx.QueryRowContext(ctx, `SELECT owner_address,body_hash,campaign_id,body_json,state FROM local_fuzz_escrow_pending_owners WHERE operation_id=?`, b.OperationID).Scan(&oldOwner, &oldHash, &oldCampaign, &oldBody, &state)
	if err == nil {
		if oldOwner != authenticatedOwner {
			return out, errEscrowPendingOwner
		}
		if oldHash != out.BodyHash || oldCampaign != b.Open.CampaignID || oldBody != string(raw) {
			return out, errEscrowIntentConflict
		}
		var storedHash, storedJSON, storedOwner, storedCampaign string
		if err := tx.QueryRowContext(ctx, `SELECT config_hash,config_json,owner_address,campaign_id FROM local_fuzz_escrow_pending_configs WHERE operation_id=?`, b.OperationID).Scan(&storedHash, &storedJSON, &storedOwner, &storedCampaign); err != nil {
			return out, err
		}
		if storedHash != configHash || storedJSON != string(configRaw) || storedOwner != authenticatedOwner || storedCampaign != b.Open.CampaignID {
			return out, errEscrowIntentConflict
		}
		out.State, err = escrowPendingDeliveryState(ctx, tx, b.OperationID, state)
		if err != nil {
			return out, err
		}
		return out, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM fuzz_campaign_escrow WHERE campaign_id=?)+(SELECT COUNT(*) FROM fuzz_escrow_open_receipts WHERE operation_id=? OR (campaign_id=? AND outcome='accepted'))+(SELECT COUNT(*) FROM local_fuzz_escrow_pending_configs WHERE campaign_id=?)+(SELECT COUNT(*) FROM local_fuzz_escrow_projections WHERE campaign_id=?)`, b.Open.CampaignID, b.OperationID, b.Open.CampaignID, b.Open.CampaignID, b.Open.CampaignID).Scan(&n); err != nil {
		return out, err
	}
	if n != 0 {
		return out, errEscrowIntentConflict
	}
	var existingOwner string
	existErr := tx.QueryRowContext(ctx, `SELECT COALESCE(owner_ref,'') FROM fuzz_campaigns WHERE id=?`, b.Open.CampaignID).Scan(&existingOwner)
	if existErr != nil && !errors.Is(existErr, sql.ErrNoRows) {
		return out, existErr
	}
	hubShort := escrowV2TxWallet(ctx, tx)
	if existErr == nil && !escrowV2PendingOwnerCompatible(existingOwner, authenticatedOwner, b.Open.PayerAddress == "", hubShort, s.escrowV2TxHubLong(hubShort)) {
		return out, errEscrowIntentConflict
	}
	// Existing ownerless reservations require explicit reconciliation; never
	// adopt them or report an availability error caused by their own resources.
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM local_fuzz_escrow_intents WHERE campaign_id=?`, b.Open.CampaignID).Scan(&n); err != nil {
		return out, err
	}
	if n != 0 {
		return out, errEscrowIntentConflict
	}
	resources := []escrowReservationResource{{"hmc", b.Open.DebitAddress, b.Open.DebitUnits}}
	if b.Open.FeeSUPUnits > 0 {
		resources = append(resources, escrowReservationResource{"sup", b.Open.DebitAddress, b.Open.FeeSUPUnits})
	}
	if b.Open.PayerAddress != "" {
		resources = append(resources, escrowReservationResource{"prepaid", b.Open.PayerAddress, b.Open.DebitUnits})
	}
	for _, r := range resources {
		available, err := escrowIntentAvailable(ctx, tx, r)
		if err != nil {
			return out, err
		}
		if available < r.units {
			return out, ErrFuzzInsufficientBalance
		}
	}
	// Keep the old reservation identity domain separate from canonical operation identity.
	termsRaw, err := json.Marshal(b.Open)
	if err != nil {
		return out, err
	}
	localHash := (BlockTx{Kind: "local_fuzz_escrow_intent_v1", Body: termsRaw}).HashHex()
	if _, err := tx.ExecContext(ctx, `INSERT INTO local_fuzz_escrow_intents(campaign_id,body_hash,body_json,state) VALUES(?,?,?,'pending')`, b.Open.CampaignID, localHash, string(termsRaw)); err != nil {
		return out, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO local_fuzz_escrow_pending_owners(operation_id,campaign_id,owner_address,body_hash,body_json,state) VALUES(?,?,?,?,?,'unqueued')`, b.OperationID, b.Open.CampaignID, authenticatedOwner, out.BodyHash, string(raw)); err != nil {
		return out, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO local_fuzz_escrow_pending_configs(operation_id,campaign_id,owner_address,config_hash,config_json) VALUES(?,?,?,?,?)`, b.OperationID, b.Open.CampaignID, authenticatedOwner, configHash, string(configRaw)); err != nil {
		return out, err
	}
	for _, r := range resources {
		if _, err := tx.ExecContext(ctx, `INSERT INTO local_fuzz_escrow_reservations(campaign_id,resource_kind,address,units) VALUES(?,?,?,?)`, b.Open.CampaignID, r.kind, r.address, r.units); err != nil {
			return out, err
		}
	}
	return out, tx.Commit()
}

// cancelUnqueuedEscrowPendingV2 refuses queued operations; cancelQueuedEscrowPendingV2
// also takes those. Neither may release a selected body.
func (s *Service) cancelUnqueuedEscrowPendingV2(ctx context.Context, authenticatedOwner, operationID string) error {
	return s.cancelEscrowPendingV2(ctx, authenticatedOwner, operationID, false)
}

func (s *Service) cancelEscrowPendingV2(ctx context.Context, authenticatedOwner, operationID string, allowQueued bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockEscrowIntentStore(ctx, tx); err != nil {
		return err
	}
	var owner, campaign, state string
	if err := tx.QueryRowContext(ctx, `SELECT owner_address,campaign_id,state FROM local_fuzz_escrow_pending_owners WHERE operation_id=?`, operationID).Scan(&owner, &campaign, &state); err != nil {
		return err
	}
	if owner != authenticatedOwner {
		return errEscrowPendingOwner
	}
	if state == "cancelled" {
		if err := s.deleteEscrowSUPHoldTx(ctx, tx, campaign); err != nil {
			return err
		}
		return tx.Commit()
	}
	if state != "unqueued" {
		return errEscrowIntentTerminal
	}
	delivery, err := escrowPendingDeliveryState(ctx, tx, operationID, state)
	if err != nil {
		return err
	}
	switch delivery {
	case "unqueued":
	case "queued":
		if !allowQueued {
			return errEscrowIntentTerminal
		}
	case "selected":
		return errEscrowPendingSelected
	default:
		return errEscrowIntentTerminal
	}
	terminal, err := escrowPendingHasCanonicalResult(ctx, tx, operationID, campaign)
	if err != nil {
		return err
	}
	if terminal {
		return errEscrowIntentTerminal
	}
	// A queued row left behind would still be offered to the producer.
	// Keep the sealed config as an identity tombstone; only reservations and the
	// delivery row are released. A later admit must still present the same bytes.
	for _, step := range []struct{ q, key string }{
		{`DELETE FROM local_fuzz_escrow_pending_delivery WHERE operation_id=?`, operationID},
		{`UPDATE local_fuzz_escrow_pending_owners SET state='cancelled' WHERE operation_id=?`, operationID},
		{`UPDATE local_fuzz_escrow_intents SET state='cancelled' WHERE campaign_id=?`, campaign},
		{`DELETE FROM local_fuzz_escrow_reservations WHERE campaign_id=?`, campaign},
	} {
		if _, err := tx.ExecContext(ctx, step.q, step.key); err != nil {
			return err
		}
	}
	if err := s.deleteEscrowSUPHoldTx(ctx, tx, campaign); err != nil {
		return err
	}
	return tx.Commit()
}
