package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"hackme/internal/chain"
)

// Fleet publish token alone must not spend another tenant's prepaid (rc20).
// Dig/Hunt/prepaid status require an Ed25519 proof that Owner-Ref is this node's wallet.

const (
	ordersPoolOwnerProofTTLSec     = 300
	ordersPoolOwnerProofMaxSkewSec = 60
	// v2 proof: the signed message binds the exact method+path and a per-request nonce,
	// so one captured proof cannot be presented on a different owner-gated endpoint, and
	// cannot be replayed even on its own endpoint (the nonce is single-use for the TTL).
	ordersPoolOwnerNonceHeader = "X-Hackme-Orders-Owner-Nonce"
	ordersPoolOwnerNonceMinHex = 16 // >= 8 random bytes
	ordersPoolOwnerNonceMaxHex = 128
)

// ordersProofNonceSchemaDB is the database that already has the nonce table.
// One process can open many databases (tests, and a restarted app is a new
// file). A process-wide once would skip CREATE on the next file and then
// treat every proof as a replay.
var (
	ordersProofNonceSchemaMu sync.Mutex
	ordersProofNonceSchemaDB *sql.DB
)

// ordersOwnerProofRequireV2 rejects legacy v1 proofs by default. A v1 proof
// signs only owner+timestamp, is not bound to method/path, and is replayable
// for 300s. Set ORDERS_OWNER_PROOF_REQUIRE_V2=0 only if a live client still
// cannot sign v2.
func ordersOwnerProofRequireV2() bool {
	return envBool("ORDERS_OWNER_PROOF_REQUIRE_V2", true)
}

// --- v1 (legacy): owner + ts only. Replayable across endpoints; kept for rollout. ---

func newOrdersOwnerProofNonce() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("owner proof nonce: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

func ordersPoolOwnerProofMessage(owner string, ts int64) []byte {
	owner = chain.OrdersPrepaidNormalizeAddr(owner)
	return []byte(fmt.Sprintf("hackme-orders-pool-owner-v1\n%s\n%d", owner, ts))
}

// --- v2: owner + method + path + nonce + ts. ---

func ordersPoolOwnerProofMessageV2(owner, method, path, nonce string, ts int64) []byte {
	owner = chain.OrdersPrepaidNormalizeAddr(owner)
	method = strings.ToUpper(strings.TrimSpace(method))
	path = strings.TrimSpace(path)
	nonce = strings.ToLower(strings.TrimSpace(nonce))
	return []byte(fmt.Sprintf("hackme-orders-pool-owner-v2\n%s\n%s\n%s\n%s\n%d",
		owner, method, path, nonce, ts))
}

func escrowV2OwnerProofMessage(owner, method, path, nonce, bodyHash string, ts int64) []byte {
	owner = strings.TrimSpace(owner)
	method = strings.ToUpper(strings.TrimSpace(method))
	path = strings.TrimSpace(path)
	nonce = strings.ToLower(strings.TrimSpace(nonce))
	bodyHash = strings.ToLower(strings.TrimSpace(bodyHash))
	return []byte(fmt.Sprintf("hackme-escrow-v2-owner-v1\n%s\n%s\n%s\n%s\n%d\n%s",
		owner, method, path, nonce, ts, bodyHash))
}

func verifyEscrowV2OwnerProof(owner, method, path, bodyHash, pubHex, sigHex, nonce string, ts int64) error {
	owner = strings.TrimSpace(owner)
	pubHex = strings.TrimSpace(pubHex)
	sigHex = strings.TrimSpace(strings.ToLower(sigHex))
	if owner == "" || pubHex == "" || sigHex == "" {
		return fmt.Errorf("owner proof required (pubkey, sig, ts)")
	}
	if err := ordersProofTimeWindowOK(ts); err != nil {
		return err
	}
	if err := ordersProofNonceWellFormed(nonce); err != nil {
		return err
	}
	if !chain.PubKeyOwnsAddress(pubHex, owner) {
		return fmt.Errorf("owner proof pubkey does not match X-Hackme-Orders-Owner-Ref")
	}
	pub, err := hex.DecodeString(pubHex)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return fmt.Errorf("owner proof invalid pubkey")
	}
	sig, err := hex.DecodeString(sigHex)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return fmt.Errorf("owner proof invalid signature")
	}
	if !ed25519.Verify(ed25519.PublicKey(pub), escrowV2OwnerProofMessage(owner, method, path, nonce, bodyHash, ts), sig) {
		return fmt.Errorf("owner proof bad signature")
	}
	return nil
}

func (a *app) signEscrowV2OwnerProof(owner, method, path, bodyHash string) (pubHex, sigHex, nonce string, ts int64, err error) {
	if a == nil || a.signer == nil {
		return "", "", "", 0, fmt.Errorf("node signer unavailable")
	}
	nonce, err = newOrdersOwnerProofNonce()
	if err != nil {
		return "", "", "", 0, err
	}
	ts = time.Now().Unix()
	msg := escrowV2OwnerProofMessage(owner, method, path, nonce, bodyHash, ts)
	pubHex = strings.TrimSpace(a.signer.PublicKeyHex())
	sigHex = strings.TrimSpace(a.signer.SignHex(msg))
	if pubHex == "" || sigHex == "" {
		return "", "", "", 0, fmt.Errorf("owner proof sign failed")
	}
	return pubHex, sigHex, nonce, ts, nil
}

func (a *app) signOrdersPoolOwnerProof(owner string) (pubHex, sigHex string, ts int64, err error) {
	if a == nil || a.signer == nil {
		return "", "", 0, fmt.Errorf("node signer unavailable")
	}
	owner = chain.OrdersPrepaidNormalizeAddr(owner)
	ts = time.Now().Unix()
	msg := ordersPoolOwnerProofMessage(owner, ts)
	pubHex = strings.TrimSpace(a.signer.PublicKeyHex())
	sigHex = strings.TrimSpace(a.signer.SignHex(msg))
	if pubHex == "" || sigHex == "" {
		return "", "", 0, fmt.Errorf("owner proof sign failed")
	}
	return pubHex, sigHex, ts, nil
}

// signOrdersPoolOwnerProofV2 signs a v2 proof bound to method+path with a fresh nonce.
func (a *app) signOrdersPoolOwnerProofV2(owner, method, path string) (pubHex, sigHex, nonce string, ts int64, err error) {
	if a == nil || a.signer == nil {
		return "", "", "", 0, fmt.Errorf("node signer unavailable")
	}
	owner = chain.OrdersPrepaidNormalizeAddr(owner)
	nonce, err = newOrdersOwnerProofNonce()
	if err != nil {
		return "", "", "", 0, err
	}
	ts = time.Now().Unix()
	msg := ordersPoolOwnerProofMessageV2(owner, method, path, nonce, ts)
	pubHex = strings.TrimSpace(a.signer.PublicKeyHex())
	sigHex = strings.TrimSpace(a.signer.SignHex(msg))
	if pubHex == "" || sigHex == "" {
		return "", "", "", 0, fmt.Errorf("owner proof sign failed")
	}
	return pubHex, sigHex, nonce, ts, nil
}

func ordersProofTimeWindowOK(ts int64) error {
	if ts <= 0 {
		return fmt.Errorf("owner proof required (pubkey, sig, ts)")
	}
	now := time.Now().Unix()
	if ts > now+ordersPoolOwnerProofMaxSkewSec || now-ts > ordersPoolOwnerProofTTLSec {
		return fmt.Errorf("owner proof expired or skewed")
	}
	return nil
}

func ordersProofNonceWellFormed(nonce string) error {
	nonce = strings.ToLower(strings.TrimSpace(nonce))
	if l := len(nonce); l < ordersPoolOwnerNonceMinHex || l > ordersPoolOwnerNonceMaxHex {
		return fmt.Errorf("owner proof invalid nonce")
	}
	if _, err := hex.DecodeString(nonce); err != nil {
		return fmt.Errorf("owner proof invalid nonce")
	}
	return nil
}

func verifyOrdersPoolOwnerProof(owner, pubHex, sigHex string, ts int64) error {
	rawOwner := strings.TrimSpace(owner)
	owner = chain.OrdersPrepaidNormalizeAddr(owner)
	pubHex = strings.TrimSpace(pubHex)
	sigHex = strings.TrimSpace(strings.ToLower(sigHex))
	if owner == "" || pubHex == "" || sigHex == "" {
		return fmt.Errorf("owner proof required (pubkey, sig, ts)")
	}
	if err := ordersProofTimeWindowOK(ts); err != nil {
		return err
	}
	// Long Owner-Ref must bind the full hash before prepaid normalize collapses it.
	if chain.IsLongAddress(rawOwner) && !chain.PubKeyOwnsAddress(pubHex, rawOwner) {
		return fmt.Errorf("owner proof pubkey does not match X-Hackme-Orders-Owner-Ref")
	}
	if !chain.PubKeyOwnsAddress(pubHex, owner) {
		return fmt.Errorf("owner proof pubkey does not match X-Hackme-Orders-Owner-Ref")
	}
	pub, err := hex.DecodeString(pubHex)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return fmt.Errorf("owner proof invalid pubkey")
	}
	sig, err := hex.DecodeString(sigHex)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return fmt.Errorf("owner proof invalid signature")
	}
	if !ed25519.Verify(ed25519.PublicKey(pub), ordersPoolOwnerProofMessage(owner, ts), sig) {
		return fmt.Errorf("owner proof bad signature")
	}
	return nil
}

func verifyOrdersPoolOwnerProofV2(owner, method, path, pubHex, sigHex, nonce string, ts int64) error {
	rawOwner := strings.TrimSpace(owner)
	owner = chain.OrdersPrepaidNormalizeAddr(owner)
	pubHex = strings.TrimSpace(pubHex)
	sigHex = strings.TrimSpace(strings.ToLower(sigHex))
	if owner == "" || pubHex == "" || sigHex == "" {
		return fmt.Errorf("owner proof required (pubkey, sig, ts)")
	}
	if err := ordersProofTimeWindowOK(ts); err != nil {
		return err
	}
	if err := ordersProofNonceWellFormed(nonce); err != nil {
		return err
	}
	if chain.IsLongAddress(rawOwner) && !chain.PubKeyOwnsAddress(pubHex, rawOwner) {
		return fmt.Errorf("owner proof pubkey does not match X-Hackme-Orders-Owner-Ref")
	}
	if !chain.PubKeyOwnsAddress(pubHex, owner) {
		return fmt.Errorf("owner proof pubkey does not match X-Hackme-Orders-Owner-Ref")
	}
	pub, err := hex.DecodeString(pubHex)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return fmt.Errorf("owner proof invalid pubkey")
	}
	sig, err := hex.DecodeString(sigHex)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return fmt.Errorf("owner proof invalid signature")
	}
	if !ed25519.Verify(ed25519.PublicKey(pub), ordersPoolOwnerProofMessageV2(owner, method, path, nonce, ts), sig) {
		return fmt.Errorf("owner proof bad signature")
	}
	return nil
}

func ordersPoolOwnerProofFromRequest(r *http.Request) (pubHex, sigHex string, ts int64) {
	pubHex = strings.TrimSpace(r.Header.Get("X-Hackme-Orders-Owner-PubKey"))
	sigHex = strings.TrimSpace(r.Header.Get("X-Hackme-Orders-Owner-Sig"))
	tsStr := strings.TrimSpace(r.Header.Get("X-Hackme-Orders-Owner-Ts"))
	if tsStr != "" {
		ts, _ = strconv.ParseInt(tsStr, 10, 64)
	}
	return pubHex, sigHex, ts
}

func ordersPoolOwnerNonceFromRequest(r *http.Request) string {
	return strings.ToLower(strings.TrimSpace(r.Header.Get(ordersPoolOwnerNonceHeader)))
}

// consumeOrdersPoolProofNonce records an accepted v2 nonce and returns false if that
// nonce was already used inside its TTL. The nonce is part of the signed message, so a
// replay carries the same nonce and is rejected; distinct requests carry distinct
// nonces, so legitimate traffic (even in the same second) is never collapsed.
func (a *app) consumeOrdersPoolProofNonce(nonce string) bool {
	return a.consumeOrdersPoolProofNonceAt(nonce, time.Now().Unix())
}

func (a *app) consumeOrdersPoolProofNonceAt(nonce string, now int64) bool {
	nonce = strings.ToLower(strings.TrimSpace(nonce))
	if nonce == "" || len(nonce) > ordersPoolOwnerNonceMaxHex {
		return false
	}
	// A proof first accepted with its timestamp 60s ahead remains valid for
	// TTL+skew seconds, including the final second (age == TTL). Retain its
	// nonce through that whole window, in memory and across restarts.
	exp := now + ordersPoolOwnerProofTTLSec + ordersPoolOwnerProofMaxSkewSec + 1
	a.ordersProofNonceMu.Lock()
	defer a.ordersProofNonceMu.Unlock()
	if a.ordersProofNonceSeen == nil {
		a.ordersProofNonceSeen = make(map[string]int64)
	}
	for k, until := range a.ordersProofNonceSeen {
		if until <= now {
			delete(a.ordersProofNonceSeen, k)
		}
	}
	if until, ok := a.ordersProofNonceSeen[nonce]; ok && until > now {
		return false
	}
	if a.db != nil && !a.persistOrdersPoolProofNonce(nonce, now, exp) {
		return false
	}
	a.ordersProofNonceSeen[nonce] = exp
	return true
}

// persistOrdersPoolProofNonce records the nonce in SQLite. False means it was
// already spent or the write failed; either way the proof must not be accepted.
func (a *app) persistOrdersPoolProofNonce(nonce string, now, exp int64) bool {
	ordersProofNonceSchemaMu.Lock()
	if ordersProofNonceSchemaDB != a.db {
		if err := ensureOrdersPoolProofNonceSchema(a.db); err != nil {
			ordersProofNonceSchemaMu.Unlock()
			return false
		}
		ordersProofNonceSchemaDB = a.db
	}
	ordersProofNonceSchemaMu.Unlock()
	if _, err := a.db.Exec(`DELETE FROM orders_owner_proof_nonce WHERE expires_at <= ?`, now); err != nil {
		return false
	}
	res, err := a.db.Exec(`INSERT OR IGNORE INTO orders_owner_proof_nonce (nonce, expires_at) VALUES (?, ?)`, nonce, exp)
	if err != nil {
		return false
	}
	n, err := res.RowsAffected()
	return err == nil && n == 1
}

// ensureOrdersPoolProofNonceSchema extends retained legacy nonces once, before
// cleanup can delete them. The marker and extension commit atomically. Rows
// already purged by an older binary cannot be reconstructed here.
func ensureOrdersPoolProofNonceSchema(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS orders_owner_proof_nonce (
		nonce TEXT PRIMARY KEY,
		expires_at INTEGER NOT NULL
	)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS orders_owner_proof_nonce_migrations (
		version INTEGER PRIMARY KEY
	)`); err != nil {
		return err
	}
	res, err := tx.Exec(`INSERT OR IGNORE INTO orders_owner_proof_nonce_migrations (version) VALUES (1)`)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 1 {
		if _, err := tx.Exec(`UPDATE orders_owner_proof_nonce SET expires_at = expires_at + ?`, ordersPoolOwnerProofMaxSkewSec+1); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// verifyWalletOwnerProof verifies that the wallet `owner` itself signed the proof on r.
// A v2 proof (nonce header present) is bound to r's method+path; a missing-nonce
// v1 proof is rejected unless ORDERS_OWNER_PROOF_REQUIRE_V2 is explicitly off.
// It returns the nonce to consume (empty for v1), or an error. It does not
// consume the nonce — the caller does, after it has decided this is the signer
// it will act on.
func (a *app) verifyWalletOwnerProof(r *http.Request, owner string) (nonce string, err error) {
	pub, sig, ts := ordersPoolOwnerProofFromRequest(r)
	// ordersPoolOwnerRef collapses long→short before this helper runs; re-check the
	// raw header so a prefix-only long Owner-Ref cannot pass via prepaid normalize.
	rawRef := strings.TrimSpace(r.Header.Get("X-Hackme-Orders-Owner-Ref"))
	if chain.IsLongAddress(rawRef) && !chain.PubKeyOwnsAddress(pub, rawRef) {
		return "", fmt.Errorf("owner proof pubkey does not match X-Hackme-Orders-Owner-Ref")
	}
	nonce = ordersPoolOwnerNonceFromRequest(r)
	if nonce != "" {
		if err := verifyOrdersPoolOwnerProofV2(owner, r.Method, r.URL.Path, pub, sig, nonce, ts); err != nil {
			return "", err
		}
		return nonce, nil
	}
	if ordersOwnerProofRequireV2() {
		return "", fmt.Errorf("owner proof v2 required (missing %s)", ordersPoolOwnerNonceHeader)
	}
	if err := verifyOrdersPoolOwnerProof(owner, pub, sig, ts); err != nil {
		return "", err
	}
	return "", nil
}

// requireOrdersPoolOwnerProof gates Dig/Hunt/prepaid so a leaked fleet publish token
// cannot burn another customer's prepaid by spoofing Owner-Ref.
func (a *app) requireOrdersPoolOwnerProof(w http.ResponseWriter, r *http.Request, owner string) bool {
	nonce, err := a.verifyWalletOwnerProof(r, owner)
	if err != nil {
		writeAPIError(w, http.StatusUnauthorized, "owner_proof_required", err.Error(), nil)
		return false
	}
	if nonce != "" && !a.consumeOrdersPoolProofNonce(nonce) {
		writeAPIError(w, http.StatusUnauthorized, "owner_proof_replayed", "owner proof already used", nil)
		return false
	}
	return true
}
