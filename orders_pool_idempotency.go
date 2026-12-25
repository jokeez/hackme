package main

// Idempotent pool order creation.
//
// publishPoolDig sends one POST and never retries it, because a retry spends escrow
// twice. That is the right default and it leaves one gap: the order was created, the
// response was lost on the way back, the job failed without an id, and the customer
// presses Re-run. Today that makes a second paid order.
//
// An Idempotency-Key closes it. The key is whatever the client chooses to be stable
// across re-runs of the same logical order — the action uses the repository, the run id
// (which does not change between attempts) and the guard hash. On a repeat the server
// returns the campaign the key already created instead of creating another.
//
// What is stored is deliberately thin: the key hash, the owner and the campaign id. The
// report token is not kept anywhere, in any form. A replay mints a fresh one from the
// campaign row, so this table is worth nothing to an attacker who reads it.
//
// The key is scoped to the owner. A key presented by a different wallet is treated as a
// new key, so one tenant can neither read nor collide with another's orders.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"
)

const (
	idempotencyHeader = "Idempotency-Key"
	// Long enough to outlive any gate (the action caps gate-timeout at 6h) and a
	// person noticing a failed run the next morning; short enough that the table does
	// not grow without bound.
	idempotencyTTL       = 72 * time.Hour
	idempotencyMaxKeyLen = 200
	idempotencyMinKeyLen = 8
)

var errNoIdempotencyKey = errors.New("no idempotency key")

// poolCreateIdempotencyFromRequest requires a stable Idempotency-Key, or a
// client-stable campaign id when the header is absent. Hub Dig/Hunt retries
// without either of those open a second paid campaign.
func poolCreateIdempotencyFromRequest(r *http.Request, owner, clientCampaignID string) (string, error) {
	keyHash, err := idempotencyKeyFromRequest(r, owner)
	if err == nil {
		return keyHash, nil
	}
	if !errors.Is(err, errNoIdempotencyKey) {
		return "", err
	}
	id := strings.TrimSpace(clientCampaignID)
	if id == "" {
		return "", errNoIdempotencyKey
	}
	raw := "cid-" + strings.ToLower(id)
	if len(raw) < idempotencyMinKeyLen {
		raw += "-stable"
	}
	if len(raw) > idempotencyMaxKeyLen {
		raw = raw[:idempotencyMaxKeyLen]
	}
	clone := r.Clone(r.Context())
	clone.Header = r.Header.Clone()
	clone.Header.Set(idempotencyHeader, raw)
	return idempotencyKeyFromRequest(clone, owner)
}

func writePoolCreateIdempotencyRequired(w http.ResponseWriter, err error) {
	if errors.Is(err, errNoIdempotencyKey) {
		writeAPIError(w, http.StatusBadRequest, "idempotency_key_required",
			"Idempotency-Key or a client-stable campaign id is required", nil)
		return
	}
	writeAPIError(w, http.StatusBadRequest, "bad_idempotency_key", err.Error(), nil)
}

// idempotencyKeyFromRequest reads and validates the header. The key is hashed with the
// owner so the stored value cannot be used to probe another tenant.
func idempotencyKeyFromRequest(r *http.Request, owner string) (string, error) {
	raw := strings.TrimSpace(r.Header.Get(idempotencyHeader))
	if raw == "" {
		return "", errNoIdempotencyKey
	}
	if len(raw) < idempotencyMinKeyLen || len(raw) > idempotencyMaxKeyLen {
		return "", errors.New("Idempotency-Key must be between 8 and 200 characters")
	}
	for _, c := range raw {
		// Printable ASCII only: a header with a control character in it is a bug or an
		// attempt at log injection, not a key.
		if c < 0x20 || c > 0x7e {
			return "", errors.New("Idempotency-Key must be printable ASCII")
		}
	}
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(owner)) + "\x00" + raw))
	return hex.EncodeToString(sum[:]), nil
}

// lookupIdempotentOrder returns the campaign a key already created, if it is still
// inside the window.
func lookupIdempotentOrder(ctx context.Context, db *sql.DB, keyHash, owner string, now time.Time) (string, bool, error) {
	var campaignID string
	err := db.QueryRowContext(ctx, `
		SELECT campaign_id FROM orders_pool_idempotency
		 WHERE key_hash = ? AND owner_addr = ? AND created_at >= ?`,
		keyHash, strings.ToLower(strings.TrimSpace(owner)), now.Add(-idempotencyTTL).Unix()).Scan(&campaignID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	campaignID = strings.TrimSpace(campaignID)
	return campaignID, campaignID != "", nil
}

// rememberIdempotentOrder records a created order against its key. INSERT OR IGNORE, so
// two requests racing with the same key leave exactly one row.
func rememberIdempotentOrder(ctx context.Context, db *sql.DB, keyHash, owner, campaignID string, now time.Time) error {
	_, err := db.ExecContext(ctx, `
		INSERT OR IGNORE INTO orders_pool_idempotency (key_hash, owner_addr, campaign_id, created_at)
		VALUES (?, ?, ?, ?)`,
		keyHash, strings.ToLower(strings.TrimSpace(owner)), strings.TrimSpace(campaignID), now.Unix())
	return err
}

// reissueCampaignReportToken mints a new report token for a campaign the owner already
// paid for and replaces the stored hash.
//
// This is what lets the replay path be useful without keeping a token at rest. It also
// means a replay invalidates an older token for the same campaign: in the case this
// exists for the client never received one, and a customer who did can read the campaign
// through Orders as before.
func (a *app) reissueCampaignReportToken(ctx context.Context, campaignID, owner string) (string, error) {
	token := newReportToken()
	now := time.Now().Unix()
	res, err := a.db.ExecContext(ctx, `
		UPDATE fuzz_campaigns SET report_token_hash = ?, report_token_issued_at = ?
		 WHERE id = ? AND owner_ref = ?`,
		reportTokenHash(token), now, strings.TrimSpace(campaignID), strings.TrimSpace(owner))
	if err != nil {
		return "", err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return "", err
	}
	if n == 0 {
		// The key points at a campaign this owner does not own, or it is gone. Refuse
		// rather than hand out a token.
		return "", errors.New("campaign for this idempotency key is not available to this owner")
	}
	return token, nil
}

// purgeExpiredIdempotency drops rows past the window. Cheap, and called on the create
// path so the table stays bounded without a separate timer.
func purgeExpiredIdempotency(ctx context.Context, db *sql.DB, now time.Time) {
	_, _ = db.ExecContext(ctx,
		`DELETE FROM orders_pool_idempotency WHERE created_at < ?`, now.Add(-idempotencyTTL).Unix())
}
