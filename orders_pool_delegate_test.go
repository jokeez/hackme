package main

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hackme/internal/chain"
	"hackme/internal/nodecrypto"
)

const testDelegatePublishTok = "orders-publish-token-for-delegate-tests-0123456789"

// ownerProofSign signs a v2 owner proof bound to method+path+nonce.
type ownerProofSign func(owner, method, path, nonce string, ts int64) string

// delegateKeyPair returns a fresh Ed25519 pair and a v2 signer, which is what a CI
// runner would hold instead of the wallet key.
func delegateKeyPair(t *testing.T) (pubHex string, sign ownerProofSign) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(pub), func(owner, method, path, nonce string, ts int64) string {
		return hex.EncodeToString(ed25519.Sign(priv, ordersPoolOwnerProofMessageV2(owner, method, path, nonce, ts)))
	}
}

func delegateKeyPairV1(t *testing.T) (pubHex string, sign func(owner string, ts int64) string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(pub), func(owner string, ts int64) string {
		return hex.EncodeToString(ed25519.Sign(priv, ordersPoolOwnerProofMessage(owner, ts)))
	}
}

func attachV2OwnerProofHeaders(t *testing.T, req *http.Request, owner, pubHex string, sign ownerProofSign) {
	t.Helper()
	nonce, err := newOrdersOwnerProofNonce()
	if err != nil {
		t.Fatal(err)
	}
	ts := time.Now().Unix()
	req.Header.Set("X-Hackme-Orders-Owner-PubKey", pubHex)
	req.Header.Set("X-Hackme-Orders-Owner-Sig", sign(owner, req.Method, req.URL.Path, nonce, ts))
	req.Header.Set("X-Hackme-Orders-Owner-Ts", strconv.FormatInt(ts, 10))
	req.Header.Set(ordersPoolOwnerNonceHeader, nonce)
}

func newDelegateTestApp(t *testing.T) (*app, string) {
	t.Helper()
	a, _ := newWalletTestApp(t)
	dir := t.TempDir()
	signer, err := nodecrypto.LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	a.signer = signer
	t.Setenv("HACKME_ORDERS_PUBLISH_TOKEN", testDelegatePublishTok)
	return a, chain.OrdersPrepaidNormalizeAddr(signer.Address())
}

// delegateReq posts to the delegate route signing the owner proof with whatever key the
// caller gives, so a test can try the wallet, a delegate, or a stranger.
func delegateReq(t *testing.T, a *app, owner, pubHex string, sign ownerProofSign, body any) *httptest.ResponseRecorder {
	t.Helper()
	buf, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/orders/pool/delegate", strings.NewReader(string(buf)))
	req.Header.Set("Authorization", "Bearer "+testDelegatePublishTok)
	req.Header.Set("X-Hackme-Orders-Owner-Ref", owner)
	attachV2OwnerProofHeaders(t, req, owner, pubHex, sign)
	rr := httptest.NewRecorder()
	a.handleOrdersPoolAPI(rr, req)
	return rr
}

func walletSigner(t *testing.T, a *app) (string, ownerProofSign) {
	t.Helper()
	pub := strings.TrimSpace(a.signer.PublicKeyHex())
	return pub, func(owner, method, path, nonce string, ts int64) string {
		return strings.TrimSpace(a.signer.SignHex(ordersPoolOwnerProofMessageV2(owner, method, path, nonce, ts)))
	}
}

func TestDelegateRegisterRequiresWalletProofAndCap(t *testing.T) {
	a, owner := newDelegateTestApp(t)
	walletPub, walletSign := walletSigner(t, a)
	delPub, delSign := delegateKeyPair(t)

	// A delegate must not be able to enrol another delegate: that would turn a capped
	// key into an uncapped one.
	rr := delegateReq(t, a, owner, delPub, delSign, delegateRegisterRequest{PubKeyHex: delPub, MaxHMCPerDay: 5})
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("delegate self-enrolment: want 401, got %d: %s", rr.Code, rr.Body.String())
	}

	// The wallet may, but the cap is mandatory.
	rr = delegateReq(t, a, owner, walletPub, walletSign, delegateRegisterRequest{PubKeyHex: delPub})
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "cap_required") {
		t.Fatalf("missing cap: want 400 cap_required, got %d: %s", rr.Code, rr.Body.String())
	}

	rr = delegateReq(t, a, owner, walletPub, walletSign,
		delegateRegisterRequest{PubKeyHex: delPub, MaxHMCPerDay: delegateMaxHMCPerDayCeiling + 1})
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "cap_too_high") {
		t.Fatalf("cap above ceiling: want 400 cap_too_high, got %d: %s", rr.Code, rr.Body.String())
	}

	// Registering the wallet itself as its own delegate hides the wallet key being in CI,
	// which is the thing this feature exists to avoid.
	rr = delegateReq(t, a, owner, walletPub, walletSign,
		delegateRegisterRequest{PubKeyHex: walletPub, MaxHMCPerDay: 5})
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "delegate_is_owner") {
		t.Fatalf("wallet as delegate: want 400 delegate_is_owner, got %d: %s", rr.Code, rr.Body.String())
	}

	rr = delegateReq(t, a, owner, walletPub, walletSign,
		delegateRegisterRequest{PubKeyHex: delPub, MaxHMCPerDay: 5, Note: "github ci"})
	if rr.Code != http.StatusOK {
		t.Fatalf("register: want 200, got %d: %s", rr.Code, rr.Body.String())
	}
	d, err := lookupPoolDelegate(context.Background(), a.db, delPub)
	if err != nil {
		t.Fatalf("lookup after register: %v", err)
	}
	if d.OwnerAddr != owner || d.MaxHMCPerDay != 5 || d.Note != "github ci" {
		t.Fatalf("stored wrong: %+v (owner %s)", d, owner)
	}
}

func TestDelegateRevokeTakesEffect(t *testing.T) {
	a, owner := newDelegateTestApp(t)
	walletPub, walletSign := walletSigner(t, a)
	delPub, _ := delegateKeyPair(t)

	if rr := delegateReq(t, a, owner, walletPub, walletSign,
		delegateRegisterRequest{PubKeyHex: delPub, MaxHMCPerDay: 5}); rr.Code != http.StatusOK {
		t.Fatalf("register: %d %s", rr.Code, rr.Body.String())
	}
	rr := delegateReq(t, a, owner, walletPub, walletSign,
		delegateRegisterRequest{PubKeyHex: delPub, Revoke: true})
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"revoked":true`) {
		t.Fatalf("revoke: want 200 revoked true, got %d: %s", rr.Code, rr.Body.String())
	}
	if _, err := lookupPoolDelegate(context.Background(), a.db, delPub); err == nil {
		t.Fatal("revoked delegate still resolves")
	}

	// Re-registering the same key un-revokes it, so rotating a cap does not force a new key.
	if rr := delegateReq(t, a, owner, walletPub, walletSign,
		delegateRegisterRequest{PubKeyHex: delPub, MaxHMCPerDay: 7}); rr.Code != http.StatusOK {
		t.Fatalf("re-register: %d %s", rr.Code, rr.Body.String())
	}
	d, err := lookupPoolDelegate(context.Background(), a.db, delPub)
	if err != nil || d.MaxHMCPerDay != 7 {
		t.Fatalf("re-register did not restore with the new cap: %+v err=%v", d, err)
	}
}

// digProof drives the proof check the Dig route uses, without needing a minting hub.
func digProof(t *testing.T, a *app, owner, pubHex string, sign ownerProofSign, budget float64) (string, int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/orders/pool/dig", strings.NewReader("{}"))
	req.Header.Set("X-Hackme-Orders-Owner-Ref", owner)
	attachV2OwnerProofHeaders(t, req, owner, pubHex, sign)
	rr := httptest.NewRecorder()
	key, ok := a.verifyOrdersPoolDigProof(rr, req, owner, budget)
	if ok {
		return key, 0, ""
	}
	return "", rr.Code, rr.Body.String()
}

func TestDigProofAcceptsWalletAndRegisteredDelegateOnly(t *testing.T) {
	a, owner := newDelegateTestApp(t)
	walletPub, walletSign := walletSigner(t, a)
	delPub, delSign := delegateKeyPair(t)
	strangerPub, strangerSign := delegateKeyPair(t)

	// The wallet needs no registration and is reported as "no delegate", so no cap applies.
	if key, code, body := digProof(t, a, owner, walletPub, walletSign, 3); code != 0 || key != "" {
		t.Fatalf("wallet proof: want accepted with empty key, got key=%q code=%d %s", key, code, body)
	}

	// An unregistered key that genuinely holds its own key is still refused.
	if _, code, body := digProof(t, a, owner, strangerPub, strangerSign, 3); code != http.StatusUnauthorized {
		t.Fatalf("stranger: want 401, got %d: %s", code, body)
	}

	if rr := delegateReq(t, a, owner, walletPub, walletSign,
		delegateRegisterRequest{PubKeyHex: delPub, MaxHMCPerDay: 5}); rr.Code != http.StatusOK {
		t.Fatalf("register: %d %s", rr.Code, rr.Body.String())
	}
	key, code, body := digProof(t, a, owner, delPub, delSign, 3)
	if code != 0 || key != delPub {
		t.Fatalf("delegate proof: want accepted with the delegate key, got key=%q code=%d %s", key, code, body)
	}

	// A valid signature by a delegate registered to a different owner must not pass, and
	// must not say which case it was.
	other := "HMC-0000000000000001"
	if _, code, body := digProof(t, a, other, delPub, delSign, 3); code != http.StatusUnauthorized {
		t.Fatalf("delegate for another owner: want 401, got %d: %s", code, body)
	}

	// A signature over a different owner than the header claims is a bad signature.
	badSign := func(_, method, path, nonce string, ts int64) string {
		return delSign("HMC-0000000000000002", method, path, nonce, ts)
	}
	if _, code, body := digProof(t, a, owner, delPub, badSign, 3); code != http.StatusUnauthorized {
		t.Fatalf("mismatched message: want 401, got %d: %s", code, body)
	}
}

func TestDelegateDailyCapCountsCommittedSpend(t *testing.T) {
	a, owner := newDelegateTestApp(t)
	walletPub, walletSign := walletSigner(t, a)
	delPub, delSign := delegateKeyPair(t)

	if rr := delegateReq(t, a, owner, walletPub, walletSign,
		delegateRegisterRequest{PubKeyHex: delPub, MaxHMCPerDay: 10}); rr.Code != http.StatusOK {
		t.Fatalf("register: %d %s", rr.Code, rr.Body.String())
	}
	ctx := context.Background()
	now := time.Now()

	// 6 HMC committed leaves room for 4, not for 5.
	if err := recordDelegateUse(ctx, a.db, delPub, owner, "campaign-a", 6, now); err != nil {
		t.Fatal(err)
	}
	spent, err := delegateSpentHMCLastDay(ctx, a.db, delPub, now)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprintf("%.8f", spent) != "6.00000000" {
		t.Fatalf("spent: want 6, got %v", spent)
	}
	if _, code, _ := digProof(t, a, owner, delPub, delSign, 4); code != 0 {
		t.Fatalf("4 HMC inside a 10 HMC cap with 6 spent should pass, got %d", code)
	}
	if _, code, body := digProof(t, a, owner, delPub, delSign, 5); code != http.StatusTooManyRequests {
		t.Fatalf("5 HMC over the cap: want 429, got %d: %s", code, body)
	}

	// Spend older than a day no longer counts.
	if err := recordDelegateUse(ctx, a.db, delPub, owner, "campaign-old", 10, now.Add(-25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	spent, err = delegateSpentHMCLastDay(ctx, a.db, delPub, now)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprintf("%.8f", spent) != "6.00000000" {
		t.Fatalf("spend outside the window counted: got %v", spent)
	}

	// The cap belongs to the key, not the owner: the wallet is never capped.
	if key, code, _ := digProof(t, a, owner, walletPub, walletSign, 1000); code != 0 || key != "" {
		t.Fatalf("wallet must not be capped, got key=%q code=%d", key, code)
	}
}

func TestDelegatePerOwnerLimit(t *testing.T) {
	a, owner := newDelegateTestApp(t)
	walletPub, walletSign := walletSigner(t, a)
	for i := 0; i < delegateMaxPerOwner; i++ {
		pub, _ := delegateKeyPair(t)
		if rr := delegateReq(t, a, owner, walletPub, walletSign,
			delegateRegisterRequest{PubKeyHex: pub, MaxHMCPerDay: 1}); rr.Code != http.StatusOK {
			t.Fatalf("register %d: %d %s", i, rr.Code, rr.Body.String())
		}
	}
	pub, _ := delegateKeyPair(t)
	rr := delegateReq(t, a, owner, walletPub, walletSign,
		delegateRegisterRequest{PubKeyHex: pub, MaxHMCPerDay: 1})
	if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "too_many_delegates") {
		t.Fatalf("over the per-owner limit: want 409, got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestDelegateSignatureWindow(t *testing.T) {
	_, owner := newDelegateTestApp(t)
	pub, sign := delegateKeyPairV1(t)
	now := time.Now().Unix()
	if err := verifyDelegateSignature(owner, pub, sign(owner, now), now); err != nil {
		t.Fatalf("fresh proof rejected: %v", err)
	}
	old := now - ordersPoolOwnerProofTTLSec - 10
	if err := verifyDelegateSignature(owner, pub, sign(owner, old), old); err == nil {
		t.Fatal("expired proof accepted")
	}
	future := now + 600
	if err := verifyDelegateSignature(owner, pub, sign(owner, future), future); err == nil {
		t.Fatal("future proof accepted")
	}
	if err := verifyDelegateSignature(owner, "zz", sign(owner, now), now); err == nil {
		t.Fatal("malformed pubkey accepted")
	}
}

func TestIdempotencyKeyIsScopedToTheOwner(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/api/orders/pool/dig", strings.NewReader("{}"))
	r.Header.Set("Idempotency-Key", "run-12345-guard-abc")
	a1, err := idempotencyKeyFromRequest(r, "HMC-alice")
	if err != nil {
		t.Fatal(err)
	}
	a2, err := idempotencyKeyFromRequest(r, "HMC-alice")
	if err != nil {
		t.Fatal(err)
	}
	b1, err := idempotencyKeyFromRequest(r, "HMC-bob")
	if err != nil {
		t.Fatal(err)
	}
	if a1 != a2 {
		t.Fatal("the same key and owner hashed differently")
	}
	if a1 == b1 {
		t.Fatal("two owners presenting the same key collide")
	}
	// Case in the address must not make a different key.
	up, err := idempotencyKeyFromRequest(r, "HMC-ALICE")
	if err != nil || up != a1 {
		t.Fatalf("owner case changed the key: %v", err)
	}
}

func TestIdempotencyKeyValidation(t *testing.T) {
	mk := func(v string) error {
		r := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader("{}"))
		if v != "" {
			r.Header.Set("Idempotency-Key", v)
		}
		_, err := idempotencyKeyFromRequest(r, "HMC-a")
		return err
	}
	if err := mk(""); !errors.Is(err, errNoIdempotencyKey) {
		t.Fatalf("absent header: want errNoIdempotencyKey, got %v", err)
	}
	if err := mk("short"); err == nil {
		t.Fatal("accepted a too-short key")
	}
	if err := mk(strings.Repeat("k", idempotencyMaxKeyLen+1)); err == nil {
		t.Fatal("accepted an over-long key")
	}
	if err := mk("has\tcontrol\tchars"); err == nil {
		t.Fatal("accepted control characters")
	}
	if err := mk("perfectly-fine-key-1234"); err != nil {
		t.Fatalf("rejected a good key: %v", err)
	}
}

func TestIdempotentOrderRoundTripAndWindow(t *testing.T) {
	a, _ := newDelegateTestApp(t)
	ctx := context.Background()
	now := time.Now()
	const owner = "hmc-owner-1"

	if _, found, err := lookupIdempotentOrder(ctx, a.db, "key-hash-1", owner, now); err != nil || found {
		t.Fatalf("empty table reported a hit: found=%v err=%v", found, err)
	}
	if err := rememberIdempotentOrder(ctx, a.db, "key-hash-1", owner, "campaign-abc", now); err != nil {
		t.Fatal(err)
	}
	got, found, err := lookupIdempotentOrder(ctx, a.db, "key-hash-1", owner, now)
	if err != nil || !found || got != "campaign-abc" {
		t.Fatalf("round trip: got %q found=%v err=%v", got, found, err)
	}

	// Another owner presenting the same hash must not see it.
	if _, found, _ := lookupIdempotentOrder(ctx, a.db, "key-hash-1", "hmc-someone-else", now); found {
		t.Fatal("an order leaked across owners")
	}

	// A second insert with the same key must not replace the first campaign.
	if err := rememberIdempotentOrder(ctx, a.db, "key-hash-1", owner, "campaign-second", now); err != nil {
		t.Fatal(err)
	}
	got, _, _ = lookupIdempotentOrder(ctx, a.db, "key-hash-1", owner, now)
	if got != "campaign-abc" {
		t.Fatalf("a racing insert overwrote the first order: %q", got)
	}

	// Outside the window it is not a hit, and the purge removes it.
	old := now.Add(-idempotencyTTL - time.Hour)
	if err := rememberIdempotentOrder(ctx, a.db, "key-hash-old", owner, "campaign-old", old); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := lookupIdempotentOrder(ctx, a.db, "key-hash-old", owner, now); found {
		t.Fatal("an expired key still matched")
	}
	purgeExpiredIdempotency(ctx, a.db, now)
	var n int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM orders_pool_idempotency`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("purge left %d rows, want only the fresh one", n)
	}
}

func TestReissueReportTokenOnlyForTheOwningCampaign(t *testing.T) {
	a, _ := newDelegateTestApp(t)
	ctx := context.Background()
	const owner = "HMC-owner-1"
	if _, err := a.db.ExecContext(ctx, `
		INSERT INTO fuzz_campaigns (id, campaign_type, status, owner_ref, created_at, report_token_hash)
		VALUES ('campaign-reissue', 'dig', 'running', ?, ?, 'old-hash')`, owner, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	tok, err := a.reissueCampaignReportToken(ctx, "campaign-reissue", owner)
	if err != nil {
		t.Fatalf("reissue: %v", err)
	}
	if len(tok) != 48 {
		t.Fatalf("token looks wrong: %q", tok)
	}
	var stored string
	if err := a.db.QueryRowContext(ctx,
		`SELECT report_token_hash FROM fuzz_campaigns WHERE id='campaign-reissue'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != reportTokenHash(tok) {
		t.Fatal("the stored hash does not match the issued token")
	}
	if stored == "old-hash" {
		t.Fatal("the hash was not replaced")
	}
	// The plaintext token must never be what is stored.
	if stored == tok {
		t.Fatal("the token itself was stored")
	}
	// Another owner cannot have a token minted for this campaign.
	if _, err := a.reissueCampaignReportToken(ctx, "campaign-reissue", "HMC-someone-else"); err == nil {
		t.Fatal("minted a token for a campaign belonging to someone else")
	}
	if _, err := a.reissueCampaignReportToken(ctx, "campaign-missing", owner); err == nil {
		t.Fatal("minted a token for a campaign that does not exist")
	}
}

// A delegate key belongs to one owner for its lifetime. pubkey_hex is a global primary
// key, so without the guard a second owner holding a valid proof for their own wallet
// could re-register another tenant's delegate key and the ON CONFLICT would move
// owner_addr to them — silently disabling the first owner's delegate. (Audit #206.)
func TestDelegateKeyCannotBeReassignedAcrossOwners(t *testing.T) {
	a, ownerA := newDelegateTestApp(t)
	walletAPub, walletASign := walletSigner(t, a)
	delPub, _ := delegateKeyPair(t)

	if rr := delegateReq(t, a, ownerA, walletAPub, walletASign,
		delegateRegisterRequest{PubKeyHex: delPub, MaxHMCPerDay: 5}); rr.Code != http.StatusOK {
		t.Fatalf("owner A register: %d %s", rr.Code, rr.Body.String())
	}

	// A real second wallet B, with its own key and address, signing its own proof.
	bPub, bPriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	bPubHex := hex.EncodeToString(bPub)
	ownerB, err := chain.LongAddressFromPubKeyHex(bPubHex)
	if err != nil {
		t.Fatal(err)
	}
	ownerB = chain.OrdersPrepaidNormalizeAddr(ownerB)
	bSign := func(owner, method, path, nonce string, ts int64) string {
		return hex.EncodeToString(ed25519.Sign(bPriv, ordersPoolOwnerProofMessageV2(owner, method, path, nonce, ts)))
	}

	rr := delegateReq(t, a, ownerB, bPubHex, bSign,
		delegateRegisterRequest{PubKeyHex: delPub, MaxHMCPerDay: 5})
	if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "delegate_key_taken") {
		t.Fatalf("owner B seizing A's key: want 409 delegate_key_taken, got %d: %s", rr.Code, rr.Body.String())
	}

	// A's delegate is untouched: still active, still bound to A.
	d, err := lookupPoolDelegate(context.Background(), a.db, delPub)
	if err != nil {
		t.Fatalf("A's delegate after B's attempt: %v", err)
	}
	if d.OwnerAddr != ownerA {
		t.Fatalf("owner_addr moved to %q, want %q", d.OwnerAddr, ownerA)
	}
}

// The daily cap must hold when a signer fires many creates at once. The handler reads the
// spend inside the proof check and writes it only after the order exists; the per-signer
// lock makes that window atomic. This drives the same real functions in the same order,
// concurrently, and asserts the committed spend never exceeds the cap. (Audit #206.)
func TestDelegateCapHoldsUnderConcurrency(t *testing.T) {
	a, owner := newDelegateTestApp(t)
	walletPub, walletSign := walletSigner(t, a)
	delPub, _ := delegateKeyPair(t)

	const cap = 5.0
	const perOrder = 1.0
	if rr := delegateReq(t, a, owner, walletPub, walletSign,
		delegateRegisterRequest{PubKeyHex: delPub, MaxHMCPerDay: cap}); rr.Code != http.StatusOK {
		t.Fatalf("register: %d %s", rr.Code, rr.Body.String())
	}

	// 40 parallel attempts, each the handler's check→(create)→record under the signer
	// lock. Without the lock the reads interleave and the total blows past the cap.
	var wg sync.WaitGroup
	var committed int64 // *1000 to stay integer
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			unlock := a.lockOrdersPoolDigSigner(delPub)
			defer unlock()
			now := time.Now()
			spent, err := delegateSpentHMCLastDay(context.Background(), a.db, delPub, now)
			if err != nil {
				t.Errorf("spend read: %v", err)
				return
			}
			if spent+perOrder > cap+1e-9 {
				return // cap reached — the handler would reject here
			}
			// Model the order-create window between the cap read and the spend record.
			// This is where the race lives: without the per-signer lock every goroutine
			// reads the same spend during this gap and they all record, overshooting the
			// cap. With the lock they serialise and stop at it.
			time.Sleep(2 * time.Millisecond)
			if err := recordDelegateUse(context.Background(), a.db, delPub, owner,
				fmt.Sprintf("campaign-%d", n), perOrder, now); err != nil {
				t.Errorf("record: %v", err)
				return
			}
			atomic.AddInt64(&committed, int64(perOrder*1000))
		}(i)
	}
	wg.Wait()

	total := float64(atomic.LoadInt64(&committed)) / 1000
	if total > cap+1e-9 {
		t.Fatalf("committed %.3f HMC, over the cap of %.3f — the race is open", total, cap)
	}
	if total < cap-1e-9 {
		t.Fatalf("committed %.3f HMC, under the cap of %.3f — the lock is over-serialising", total, cap)
	}
	final, err := delegateSpentHMCLastDay(context.Background(), a.db, delPub, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if final > cap+1e-9 {
		t.Fatalf("recorded spend %.3f exceeds cap %.3f", final, cap)
	}
}

// Two delegates of one owner share an Idempotency-Key. The lock must cover the
// owner, not only each public key, or both creates pass the lookup.
func TestOrdersPoolDigLockSerializesOwnerAcrossDelegates(t *testing.T) {
	a := &app{}
	const owner = "HMC-aaaaaaaaaaaaaaaa"
	pubs := []string{
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	}
	var in, max int32
	var wg sync.WaitGroup
	for _, pub := range pubs {
		wg.Add(1)
		go func(pub string) {
			defer wg.Done()
			for n := 0; n < 30; n++ {
				unlock := a.lockOrdersPoolDig(owner, pub)
				cur := atomic.AddInt32(&in, 1)
				for {
					old := atomic.LoadInt32(&max)
					if cur <= old || atomic.CompareAndSwapInt32(&max, old, cur) {
						break
					}
				}
				time.Sleep(time.Millisecond)
				atomic.AddInt32(&in, -1)
				unlock()
			}
		}(pub)
	}
	wg.Wait()
	if max > 1 {
		t.Fatalf("two delegates of one owner ran together (overlap %d)", max)
	}
}
