package main

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"hackme/internal/chain"
	"hackme/internal/nodecrypto"
)

const testDelegatePublishTok = "orders-publish-token-for-delegate-tests-0123456789"

// delegateKeyPair returns a fresh Ed25519 pair and a signer for the pool owner proof
// message, which is what a CI runner would hold instead of the wallet key.
func delegateKeyPair(t *testing.T) (pubHex string, sign func(owner string, ts int64) string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(pub), func(owner string, ts int64) string {
		return hex.EncodeToString(ed25519.Sign(priv, ordersPoolOwnerProofMessage(owner, ts)))
	}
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
func delegateReq(t *testing.T, a *app, owner, pubHex string, sign func(string, int64) string, body any) *httptest.ResponseRecorder {
	t.Helper()
	buf, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/orders/pool/delegate", strings.NewReader(string(buf)))
	req.Header.Set("Authorization", "Bearer "+testDelegatePublishTok)
	req.Header.Set("X-Hackme-Orders-Owner-Ref", owner)
	ts := time.Now().Unix()
	req.Header.Set("X-Hackme-Orders-Owner-PubKey", pubHex)
	req.Header.Set("X-Hackme-Orders-Owner-Sig", sign(owner, ts))
	req.Header.Set("X-Hackme-Orders-Owner-Ts", strconv.FormatInt(ts, 10))
	rr := httptest.NewRecorder()
	a.handleOrdersPoolAPI(rr, req)
	return rr
}

func walletSigner(t *testing.T, a *app) (string, func(string, int64) string) {
	t.Helper()
	pub := strings.TrimSpace(a.signer.PublicKeyHex())
	return pub, func(owner string, ts int64) string {
		return strings.TrimSpace(a.signer.SignHex(ordersPoolOwnerProofMessage(owner, ts)))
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
func digProof(t *testing.T, a *app, owner, pubHex string, sign func(string, int64) string, budget float64) (string, int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/orders/pool/dig", strings.NewReader("{}"))
	ts := time.Now().Unix()
	req.Header.Set("X-Hackme-Orders-Owner-Ref", owner)
	req.Header.Set("X-Hackme-Orders-Owner-PubKey", pubHex)
	req.Header.Set("X-Hackme-Orders-Owner-Sig", sign(owner, ts))
	req.Header.Set("X-Hackme-Orders-Owner-Ts", strconv.FormatInt(ts, 10))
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
	badSign := func(string, int64) string { return delSign("HMC-0000000000000002", time.Now().Unix()) }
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
	pub, sign := delegateKeyPair(t)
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
