package main

// CI publish delegates for pool Dig orders.
//
// requireOrdersPoolOwnerProof asks for an Ed25519 signature from the wallet that owns the
// prepaid balance, so a leaked fleet publish token cannot spend another tenant's funds.
// That is the right rule for a person at a terminal and the wrong one for CI: a GitHub
// Actions runner would have to hold the key that can move the money.
//
// A delegate is a second keypair. The customer generates it on their own machine and
// registers its public key once, signing that registration with the wallet itself. From
// then on the delegate key may sign the owner proof for exactly one operation — creating
// a pool Dig order — and for nothing else. Funding, Hunt, withdrawals and every admin
// route still demand the wallet.
//
// Two limits make a leaked delegate survivable, and both are deliberate:
//
//   - max_hmc_per_day, mandatory at registration and capped at delegateMaxHMCPerDayCeiling.
//     Spend is summed from an append-only use log, so the cap holds across restarts.
//   - revocation, which the owner can do with the wallet at any time and which takes
//     effect on the next request.
//
// The proof itself is unchanged: same message, same 300 s TTL. A delegate does not widen
// the replay window, it only widens who may sign.

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"hackme/internal/chain"
)

const (
	// A delegate exists to pay for CI runs, not to drain a balance. The audit package is
	// the most expensive one a CI job can ask for, so this leaves room for a few a day.
	delegateMaxHMCPerDayCeiling = 50.0
	delegateMaxNoteRunes        = 120
	delegateMaxPerOwner         = 8
)

var errDelegateNotFound = errors.New("delegate not registered")

type poolDelegate struct {
	PubKeyHex    string
	OwnerAddr    string
	Note         string
	MaxHMCPerDay float64
	CreatedAt    int64
	LastUsedAt   int64
}

// lookupPoolDelegate returns the active delegate for a public key. A revoked row is not
// an error the caller should distinguish from an absent one: both mean "not a delegate".
func lookupPoolDelegate(ctx context.Context, db *sql.DB, pubHex string) (poolDelegate, error) {
	pubHex = normalizeDelegatePubKey(pubHex)
	if pubHex == "" {
		return poolDelegate{}, errDelegateNotFound
	}
	var d poolDelegate
	err := db.QueryRowContext(ctx, `
		SELECT pubkey_hex, owner_addr, note, max_hmc_per_day, created_at, last_used_at
		  FROM orders_pool_delegates
		 WHERE pubkey_hex = ? AND revoked_at = 0`, pubHex).
		Scan(&d.PubKeyHex, &d.OwnerAddr, &d.Note, &d.MaxHMCPerDay, &d.CreatedAt, &d.LastUsedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return poolDelegate{}, errDelegateNotFound
	}
	if err != nil {
		return poolDelegate{}, err
	}
	return d, nil
}

// delegateSpentHMCLastDay sums what this delegate has committed in the last 24 hours.
// Every accepted create is logged, including campaigns that later fail or are cancelled:
// a CI loop that keeps breaking burns its own budget instead of retrying forever.
func delegateSpentHMCLastDay(ctx context.Context, db *sql.DB, pubHex string, now time.Time) (float64, error) {
	pubHex = normalizeDelegatePubKey(pubHex)
	var units sql.NullInt64
	err := db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(budget_units), 0) FROM orders_pool_delegate_use
		 WHERE pubkey_hex = ? AND created_at >= ?`,
		pubHex, now.Add(-24*time.Hour).Unix()).Scan(&units)
	if err != nil {
		return 0, err
	}
	if !units.Valid || units.Int64 < 0 {
		return 0, nil
	}
	return chain.UnitsToHMC(uint64(units.Int64)), nil
}

// recordDelegateUse logs a committed create. It runs after the order is accepted, so a
// rejected request never consumes budget.
func recordDelegateUse(ctx context.Context, db *sql.DB, pubHex, owner, campaignID string, budgetHMC float64, now time.Time) error {
	pubHex = normalizeDelegatePubKey(pubHex)
	if _, err := db.ExecContext(ctx, `
		INSERT INTO orders_pool_delegate_use (pubkey_hex, owner_addr, budget_units, campaign_id, created_at)
		VALUES (?, ?, ?, ?, ?)`,
		pubHex, chain.OrdersPrepaidNormalizeAddr(owner), int64(chain.HMCToUnits(budgetHMC)),
		strings.TrimSpace(campaignID), now.Unix()); err != nil {
		return err
	}
	_, err := db.ExecContext(ctx,
		`UPDATE orders_pool_delegates SET last_used_at = ? WHERE pubkey_hex = ?`, now.Unix(), pubHex)
	return err
}

func normalizeDelegatePubKey(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) != ed25519.PublicKeySize*2 {
		return ""
	}
	if _, err := hex.DecodeString(s); err != nil {
		return ""
	}
	return s
}

// lockOrdersPoolDig serialises pool-order creates for one owner and one signer.
// The delegate daily cap is a read then a later write; two requests with the same
// key would both pass the cap. Idempotency is per owner, so two delegates of the
// same owner must also take turns or one Idempotency-Key opens two paid campaigns.
// Locks are taken in sorted key order. A wallet proof has no delegate key and
// still locks the owner. Returns the unlock to defer.
func (a *app) lockOrdersPoolDig(owner, presentedPubHex string) func() {
	var keys []string
	if o := chain.OrdersPrepaidNormalizeAddr(owner); o != "" {
		keys = append(keys, "owner:"+o)
	}
	if p := normalizeDelegatePubKey(presentedPubHex); p != "" {
		keys = append(keys, "pub:"+p)
	}
	if len(keys) == 0 {
		return func() {}
	}
	sort.Strings(keys)
	a.ordersPoolDelegateMu.Lock()
	if a.ordersPoolDelegateLocks == nil {
		a.ordersPoolDelegateLocks = make(map[string]*sync.Mutex)
	}
	mus := make([]*sync.Mutex, len(keys))
	for i, key := range keys {
		mu := a.ordersPoolDelegateLocks[key]
		if mu == nil {
			mu = &sync.Mutex{}
			a.ordersPoolDelegateLocks[key] = mu
		}
		mus[i] = mu
	}
	a.ordersPoolDelegateMu.Unlock()
	for _, mu := range mus {
		mu.Lock()
	}
	return func() {
		for i := len(mus) - 1; i >= 0; i-- {
			mus[i].Unlock()
		}
	}
}

// lockOrdersPoolDigSigner is the single-key form used by the cap concurrency test.
func (a *app) lockOrdersPoolDigSigner(presentedPubHex string) func() {
	return a.lockOrdersPoolDig("", presentedPubHex)
}

// verifyOrdersPoolDigProof is requireOrdersPoolOwnerProof for the one operation a
// delegate may sign. The wallet is always accepted; a delegate is accepted only when it
// is registered to this exact owner and still inside its daily cap.
//
// It returns the delegate's public key when a delegate signed, so the caller can log the
// spend against it after the order is created. An empty string means the wallet signed
// and no cap applies.
func (a *app) verifyOrdersPoolDigProof(w http.ResponseWriter, r *http.Request, owner string, budgetHMC float64) (delegateKey string, ok bool) {
	pub, sig, ts := ordersPoolOwnerProofFromRequest(r)
	nonce := ordersPoolOwnerNonceFromRequest(r)
	v2 := nonce != ""
	if !v2 && ordersOwnerProofRequireV2() {
		writeAPIError(w, http.StatusUnauthorized, "owner_proof_required",
			"owner proof v2 required (missing "+ordersPoolOwnerNonceHeader+")", nil)
		return "", false
	}

	// The wallet path is tried first, so nothing about an existing caller's behaviour
	// depends on the delegate table being reachable. A v2 proof binds this exact
	// method+path and is single-use; a v1 proof is accepted only while require-v2 is off.
	walletErr := verifyOrdersPoolOwnerProof(owner, pub, sig, ts)
	if v2 {
		walletErr = verifyOrdersPoolOwnerProofV2(owner, r.Method, r.URL.Path, pub, sig, nonce, ts)
	}
	if walletErr == nil {
		if v2 && !a.consumeOrdersPoolProofNonce(nonce) {
			writeAPIError(w, http.StatusUnauthorized, "owner_proof_replayed", "owner proof already used", nil)
			return "", false
		}
		return "", true
	}

	// Anything that is not a well-formed, in-window signature by the presented key is
	// rejected before the table is consulted: a delegate must still prove it holds its
	// own key, and must not be able to probe who is registered.
	delErr := verifyDelegateSignature(owner, pub, sig, ts)
	if v2 {
		delErr = verifyDelegateSignatureV2(owner, r.Method, r.URL.Path, pub, sig, nonce, ts)
	}
	if delErr != nil {
		writeAPIError(w, http.StatusUnauthorized, "owner_proof_required", delErr.Error(), nil)
		return "", false
	}

	d, err := lookupPoolDelegate(r.Context(), a.db, pub)
	if errors.Is(err, errDelegateNotFound) {
		writeAPIError(w, http.StatusUnauthorized, "owner_proof_required",
			"owner proof pubkey is neither the owner wallet nor a registered publish delegate", nil)
		return "", false
	}
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "delegate_lookup_failed", "delegate lookup failed", nil)
		return "", false
	}
	if chain.OrdersPrepaidNormalizeAddr(d.OwnerAddr) != chain.OrdersPrepaidNormalizeAddr(owner) {
		// Registered, but to someone else. Same answer as an unknown key.
		writeAPIError(w, http.StatusUnauthorized, "owner_proof_required",
			"owner proof pubkey is neither the owner wallet nor a registered publish delegate", nil)
		return "", false
	}

	now := time.Now()
	spent, err := delegateSpentHMCLastDay(r.Context(), a.db, d.PubKeyHex, now)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "delegate_cap_failed", "delegate cap check failed", nil)
		return "", false
	}
	if budgetHMC > 0 && spent+budgetHMC > d.MaxHMCPerDay+1e-9 {
		writeAPIError(w, http.StatusTooManyRequests, "delegate_cap_reached",
			fmt.Sprintf("publish delegate has spent %.8f of %.8f HMC in the last 24h; this order needs %.8f",
				spent, d.MaxHMCPerDay, budgetHMC), nil)
		return "", false
	}
	if v2 && !a.consumeOrdersPoolProofNonce(nonce) {
		writeAPIError(w, http.StatusUnauthorized, "owner_proof_replayed", "owner proof already used", nil)
		return "", false
	}
	return d.PubKeyHex, true
}

// verifyDelegateSignature checks everything about a proof except who the signer is: the
// message, the window and the signature itself. verifyOrdersPoolOwnerProof does the same
// work plus the address binding, which is exactly what a delegate replaces.
func verifyDelegateSignature(owner, pubHex, sigHex string, ts int64) error {
	owner = chain.OrdersPrepaidNormalizeAddr(owner)
	pubHex = normalizeDelegatePubKey(pubHex)
	sigHex = strings.ToLower(strings.TrimSpace(sigHex))
	if owner == "" || pubHex == "" || sigHex == "" || ts <= 0 {
		return errors.New("owner proof required (pubkey, sig, ts)")
	}
	now := time.Now().Unix()
	if ts > now+60 || now-ts > ordersPoolOwnerProofTTLSec {
		return errors.New("owner proof expired or skewed")
	}
	pub, err := hex.DecodeString(pubHex)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return errors.New("owner proof invalid pubkey")
	}
	sig, err := hex.DecodeString(sigHex)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return errors.New("owner proof invalid signature")
	}
	if !ed25519.Verify(ed25519.PublicKey(pub), ordersPoolOwnerProofMessage(owner, ts), sig) {
		return errors.New("owner proof bad signature")
	}
	return nil
}

// verifyDelegateSignatureV2 is verifyDelegateSignature for a v2 proof: same checks minus
// the address binding, plus the method+path+nonce binding carried in the signed message.
func verifyDelegateSignatureV2(owner, method, path, pubHex, sigHex, nonce string, ts int64) error {
	owner = chain.OrdersPrepaidNormalizeAddr(owner)
	pubHex = normalizeDelegatePubKey(pubHex)
	sigHex = strings.ToLower(strings.TrimSpace(sigHex))
	if owner == "" || pubHex == "" || sigHex == "" {
		return errors.New("owner proof required (pubkey, sig, ts)")
	}
	if err := ordersProofTimeWindowOK(ts); err != nil {
		return err
	}
	if err := ordersProofNonceWellFormed(nonce); err != nil {
		return err
	}
	pub, err := hex.DecodeString(pubHex)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return errors.New("owner proof invalid pubkey")
	}
	sig, err := hex.DecodeString(sigHex)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return errors.New("owner proof invalid signature")
	}
	if !ed25519.Verify(ed25519.PublicKey(pub), ordersPoolOwnerProofMessageV2(owner, method, path, nonce, ts), sig) {
		return errors.New("owner proof bad signature")
	}
	return nil
}

type delegateRegisterRequest struct {
	PubKeyHex    string  `json:"pubkey_hex"`
	Note         string  `json:"note,omitempty"`
	MaxHMCPerDay float64 `json:"max_hmc_per_day"`
	Revoke       bool    `json:"revoke,omitempty"`
}

// handleOrdersPoolDelegate registers or revokes a publish delegate. Registration needs
// the wallet proof — a delegate can never enrol another delegate, which would otherwise
// turn a capped key into an uncapped one.
func (a *app) handleOrdersPoolDelegate(w http.ResponseWriter, r *http.Request) {
	if !a.allowRate("orders_pool_delegate:"+clientIP(r), 10) {
		writeAPIError(w, http.StatusTooManyRequests, "rate_limited", "rate limited", nil)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST only", nil)
		return
	}
	owner, ok := a.requireOrdersPoolPublishAuth(w, r)
	if !ok {
		return
	}
	if !a.requireOrdersPoolOwnerProof(w, r, owner) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	defer r.Body.Close()
	var req delegateRegisterRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_json", "invalid json", nil)
		return
	}
	pub := normalizeDelegatePubKey(req.PubKeyHex)
	if pub == "" {
		writeAPIError(w, http.StatusBadRequest, "pubkey_required",
			"pubkey_hex must be a 64-character hex Ed25519 public key", nil)
		return
	}
	now := time.Now().Unix()
	owner = chain.OrdersPrepaidNormalizeAddr(owner)

	if req.Revoke {
		res, err := a.db.ExecContext(r.Context(),
			`UPDATE orders_pool_delegates SET revoked_at = ?
			  WHERE pubkey_hex = ? AND owner_addr = ? AND revoked_at = 0`, now, pub, owner)
		if err != nil {
			writeAPIError(w, http.StatusInternalServerError, "delegate_revoke_failed", "revoke failed", nil)
			return
		}
		n, _ := res.RowsAffected()
		writeJSON(w, map[string]any{"ok": true, "owner_ref": owner, "pubkey_hex": pub, "revoked": n > 0})
		return
	}

	// A delegate that signs for the wallet it is delegating from buys nothing and hides
	// the fact that the wallet key is in CI, which is the thing this exists to prevent.
	if chain.PubKeyOwnsAddress(pub, owner) {
		writeAPIError(w, http.StatusBadRequest, "delegate_is_owner",
			"that key is the owner wallet itself; generate a separate delegate key", nil)
		return
	}
	if req.MaxHMCPerDay <= 0 {
		writeAPIError(w, http.StatusBadRequest, "cap_required",
			"max_hmc_per_day must be greater than 0", nil)
		return
	}
	if req.MaxHMCPerDay > delegateMaxHMCPerDayCeiling {
		writeAPIError(w, http.StatusBadRequest, "cap_too_high",
			fmt.Sprintf("max_hmc_per_day must not exceed %.2f", delegateMaxHMCPerDayCeiling), nil)
		return
	}
	note := strings.TrimSpace(req.Note)
	if len([]rune(note)) > delegateMaxNoteRunes {
		note = string([]rune(note)[:delegateMaxNoteRunes])
	}

	// pubkey_hex is a global primary key. Refuse a key already registered to a different
	// owner: without this, a second owner holding a valid proof for their own wallet could
	// re-register another tenant's delegate key and the ON CONFLICT below would reassign
	// owner_addr to them, which disables the first owner's delegate (its binding check then
	// fails). A delegate key belongs to exactly one owner for its lifetime.
	var existingOwner string
	switch err := a.db.QueryRowContext(r.Context(),
		`SELECT owner_addr FROM orders_pool_delegates WHERE pubkey_hex = ?`, pub).Scan(&existingOwner); {
	case err == nil:
		if chain.OrdersPrepaidNormalizeAddr(existingOwner) != owner {
			writeAPIError(w, http.StatusConflict, "delegate_key_taken",
				"that delegate key is already registered to another owner; generate a fresh key", nil)
			return
		}
	case errors.Is(err, sql.ErrNoRows):
		// New key, fall through to register.
	default:
		writeAPIError(w, http.StatusInternalServerError, "delegate_lookup_failed", "delegate lookup failed", nil)
		return
	}

	var active int
	if err := a.db.QueryRowContext(r.Context(),
		`SELECT COUNT(*) FROM orders_pool_delegates WHERE owner_addr = ? AND revoked_at = 0 AND pubkey_hex <> ?`,
		owner, pub).Scan(&active); err != nil {
		writeAPIError(w, http.StatusInternalServerError, "delegate_count_failed", "delegate count failed", nil)
		return
	}
	if active >= delegateMaxPerOwner {
		writeAPIError(w, http.StatusConflict, "too_many_delegates",
			fmt.Sprintf("this owner already has %d active delegates (max %d); revoke one first",
				active, delegateMaxPerOwner), nil)
		return
	}

	// Re-registering the same key updates its cap and note and un-revokes it, so a
	// customer rotating a cap does not have to pick a new key.
	if _, err := a.db.ExecContext(r.Context(), `
		INSERT INTO orders_pool_delegates (pubkey_hex, owner_addr, note, max_hmc_per_day, created_at, revoked_at, last_used_at)
		VALUES (?, ?, ?, ?, ?, 0, 0)
		ON CONFLICT(pubkey_hex) DO UPDATE SET
		  owner_addr = excluded.owner_addr,
		  note = excluded.note,
		  max_hmc_per_day = excluded.max_hmc_per_day,
		  revoked_at = 0`,
		pub, owner, note, req.MaxHMCPerDay, now); err != nil {
		writeAPIError(w, http.StatusInternalServerError, "delegate_register_failed", "register failed", nil)
		return
	}
	writeJSON(w, map[string]any{
		"ok": true, "owner_ref": owner, "pubkey_hex": pub,
		"max_hmc_per_day": req.MaxHMCPerDay, "note": note,
	})
}
