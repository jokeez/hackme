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
)

func testDelegateSeed(t *testing.T) (seedHex string, pub ed25519.PublicKey) {
	t.Helper()
	pubKey, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(priv.Seed()), pubKey
}

func TestParseDelegateKeyAcceptsSeedAndFullKey(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	fromSeed, err := parseDelegateKey(hex.EncodeToString(priv.Seed()))
	if err != nil {
		t.Fatalf("seed rejected: %v", err)
	}
	fromFull, err := parseDelegateKey(hex.EncodeToString(priv))
	if err != nil {
		t.Fatalf("full key rejected: %v", err)
	}
	for name, k := range map[string]ed25519.PrivateKey{"seed": fromSeed, "full": fromFull} {
		if !k.Public().(ed25519.PublicKey).Equal(pub) {
			t.Fatalf("%s: parsed key has a different public half", name)
		}
	}
	for _, bad := range []string{"", "zz", hex.EncodeToString([]byte("short"))} {
		if _, err := parseDelegateKey(bad); err == nil {
			t.Fatalf("accepted bad key %q", bad)
		}
	}
	// A rejection must not quote the secret back.
	_, err = parseDelegateKey("deadbeef")
	if err == nil || strings.Contains(err.Error(), "deadbeef") {
		t.Fatalf("error leaks the key material: %v", err)
	}
}

func TestPoolCredsFromEnvRequiresEverything(t *testing.T) {
	seed, _ := testDelegateSeed(t)
	full := map[string]string{publishTokenEnv: "tok", delegateKeyEnv: seed}
	get := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	if _, err := poolCredsFromEnv("HMC-abc", get(full)); err != nil {
		t.Fatalf("complete creds rejected: %v", err)
	}
	if _, err := poolCredsFromEnv("", get(full)); err == nil {
		t.Fatal("missing owner-ref accepted")
	}
	if _, err := poolCredsFromEnv("HMC-abc", get(map[string]string{delegateKeyEnv: seed})); err == nil {
		t.Fatal("missing publish token accepted")
	}
	if _, err := poolCredsFromEnv("HMC-abc", get(map[string]string{publishTokenEnv: "tok"})); err == nil {
		t.Fatal("missing delegate key accepted")
	}
}

// The signature must verify against the server's message, byte for byte. This is the
// one thing a typo would break silently at runtime.
func TestProofHeadersVerifyAgainstServerMessage(t *testing.T) {
	seed, pub := testDelegateSeed(t)
	creds, err := poolCredsFromEnv("HMC-wallet-1", func(k string) string {
		return map[string]string{publishTokenEnv: "tok", delegateKeyEnv: seed}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	h, err := creds.proofHeaders(http.MethodPost, "/api/orders/pool/dig")
	if err != nil {
		t.Fatal(err)
	}
	if h["X-Hackme-Orders-Owner-PubKey"] != hex.EncodeToString(pub) {
		t.Fatal("header carries the wrong public key")
	}
	ts, err := strconv.ParseInt(h["X-Hackme-Orders-Owner-Ts"], 10, 64)
	if err != nil {
		t.Fatalf("bad ts header: %v", err)
	}
	sig, err := hex.DecodeString(h["X-Hackme-Orders-Owner-Sig"])
	if err != nil {
		t.Fatalf("bad sig header: %v", err)
	}
	nonce := h["X-Hackme-Orders-Owner-Nonce"]
	if len(nonce) < 16 {
		t.Fatalf("missing/short v2 nonce header: %q", nonce)
	}
	// Same construction as the server's ordersPoolOwnerProofMessageV2.
	want := []byte(fmt.Sprintf("hackme-orders-pool-owner-v2\n%s\n%s\n%s\n%s\n%d",
		"HMC-wallet-1", "POST", "/api/orders/pool/dig", nonce, ts))
	if !ed25519.Verify(pub, want, sig) {
		t.Fatal("the server's v2 message does not verify against our signature")
	}
	if h["Authorization"] != "Bearer tok" {
		t.Fatalf("publish token not presented: %q", h["Authorization"])
	}
}

func TestPublishPoolDigRefusesBeforeSpendingWhenBalanceIsShort(t *testing.T) {
	var digCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/orders/pool/prepaid":
			json.NewEncoder(w).Encode(map[string]any{"ok": true, "owner_ref": "HMC-w", "spendable_hmc": 0.5})
		case "/api/orders/pool/dig":
			digCalls++
			json.NewEncoder(w).Encode(map[string]any{"campaign_id": "campaign-x", "customer_report_token": "t"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	api, err := newAPIClient(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	seed, _ := testDelegateSeed(t)
	creds, err := poolCredsFromEnv("HMC-w", func(k string) string {
		return map[string]string{publishTokenEnv: "tok", delegateKeyEnv: seed}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = publishPoolDig(context.Background(), api, creds, ciDigBody{DigPackage: "scan"}, 1.0)
	if err == nil {
		t.Fatal("published despite an insufficient balance")
	}
	if !strings.Contains(err.Error(), "fund Orders first") {
		t.Fatalf("unhelpful error: %v", err)
	}
	if digCalls != 0 {
		t.Fatalf("the order was still sent %d time(s)", digCalls)
	}
}

func TestPublishPoolDigCreatesAndReturnsTheCampaign(t *testing.T) {
	var gotBody map[string]any
	var gotHeaders http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/orders/pool/prepaid":
			json.NewEncoder(w).Encode(map[string]any{"ok": true, "spendable_hmc": 12.5})
		case "/api/orders/pool/dig":
			gotHeaders = r.Header.Clone()
			json.NewDecoder(r.Body).Decode(&gotBody)
			json.NewEncoder(w).Encode(map[string]any{
				"campaign_id": "campaign-20261207t101010z", "customer_report_token": "report-tok",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	api, err := newAPIClient(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	seed, _ := testDelegateSeed(t)
	creds, err := poolCredsFromEnv("HMC-w", func(k string) string {
		return map[string]string{publishTokenEnv: "tok", delegateKeyEnv: seed}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := publishPoolDig(context.Background(), api, creds,
		ciDigBody{DigPackage: "audit", DigPreset: "scan_smoke", Label: "o/r#1"}, 5.0)
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	if got.CampaignID != "campaign-20261207t101010z" || got.ReportToken != "report-tok" {
		t.Fatalf("unexpected result: %+v", got)
	}
	if gotBody["budget_hmc"] != 5.0 {
		t.Fatalf("budget not sent: %v", gotBody["budget_hmc"])
	}
	if gotBody["pool_distributed"] != true {
		t.Fatalf("pool_distributed not set: %v", gotBody["pool_distributed"])
	}
	if gotHeaders.Get("X-Hackme-Orders-Owner-Ref") != "HMC-w" {
		t.Fatalf("owner ref header missing: %q", gotHeaders.Get("X-Hackme-Orders-Owner-Ref"))
	}
	// The CI token belongs to the other target and must not be sent here.
	if gotHeaders.Get("X-Hackme-CI-Token") != "" {
		t.Fatal("the node CI token was sent to the pool")
	}
}

func TestPublishPoolDigNeedsABudget(t *testing.T) {
	api, err := newAPIClient("https://example.invalid")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := publishPoolDig(context.Background(), api, poolPublishCreds{}, ciDigBody{}, 0); err == nil {
		t.Fatal("accepted a zero budget")
	}
}

func TestNormalizePublishTarget(t *testing.T) {
	for in, want := range map[string]string{"": publishTargetNode, "node": publishTargetNode, "POOL": publishTargetPool} {
		got, err := normalizePublishTarget(in)
		if err != nil || got != want {
			t.Fatalf("%q: got %q err=%v, want %q", in, got, err, want)
		}
	}
	if _, err := normalizePublishTarget("hub"); err == nil {
		t.Fatal("accepted an unknown target")
	}
}

func TestPlanBudgetHMCReadsTheResolvedPrice(t *testing.T) {
	if got := planBudgetHMC(nil); got != 0 {
		t.Fatalf("nil plan: %v", got)
	}
	if got := planBudgetHMC(&Plan{Payload: map[string]any{}}); got != 0 {
		t.Fatalf("missing budget: %v", got)
	}
	if got := planBudgetHMC(&Plan{Payload: map[string]any{"budget_hmc": 5.0}}); got != 5.0 {
		t.Fatalf("budget: %v", got)
	}
}

func TestProofHeadersAreFreshPerRequest(t *testing.T) {
	seed, _ := testDelegateSeed(t)
	creds, err := poolCredsFromEnv("HMC-w", func(k string) string {
		return map[string]string{publishTokenEnv: "tok", delegateKeyEnv: seed}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	a, err := creds.proofHeaders(http.MethodPost, "/api/orders/pool/dig")
	if err != nil {
		t.Fatal(err)
	}
	b, err := creds.proofHeaders(http.MethodPost, "/api/orders/pool/dig")
	if err != nil {
		t.Fatal(err)
	}
	// v2 carries a per-request nonce, so two proofs differ even within the same second.
	if a["X-Hackme-Orders-Owner-Nonce"] == b["X-Hackme-Orders-Owner-Nonce"] {
		t.Fatal("nonce was reused across requests")
	}
	if a["X-Hackme-Orders-Owner-Sig"] == b["X-Hackme-Orders-Owner-Sig"] {
		t.Fatal("two requests produced the same signature")
	}
}

func TestIdempotencyKeyIgnoresTheRunAttempt(t *testing.T) {
	env := map[string]string{
		"GITHUB_REPOSITORY":  "owner/repo",
		"GITHUB_RUN_ID":      "123456",
		"GITHUB_RUN_ATTEMPT": "1",
	}
	get := func(k string) string { return env[k] }
	body := ciDigBody{DigPackage: "scan", DigPreset: "scan_smoke"}

	first := idempotencyKey(get, body, "sha-of-guard")
	if first == "" {
		t.Fatal("no key produced inside Actions")
	}
	// A Re-run is the whole point: same run id, new attempt, same key.
	env["GITHUB_RUN_ATTEMPT"] = "2"
	if again := idempotencyKey(get, body, "sha-of-guard"); again != first {
		t.Fatal("a re-run produced a different key, so it would pay twice")
	}

	// A different guard, package or run must not replay the old order.
	if idempotencyKey(get, body, "different-sha") == first {
		t.Fatal("editing the guard replayed the old order")
	}
	if idempotencyKey(get, ciDigBody{DigPackage: "audit", DigPreset: "scan_smoke"}, "sha-of-guard") == first {
		t.Fatal("asking for a bigger package replayed the old order")
	}
	env["GITHUB_RUN_ID"] = "999999"
	if idempotencyKey(get, body, "sha-of-guard") == first {
		t.Fatal("a new run replayed the old order")
	}

	// Outside Actions there is no run id and so no key: the server then behaves as before.
	if k := idempotencyKey(func(string) string { return "" }, body, "sha"); k != "" {
		t.Fatalf("produced a key with no run id: %q", k)
	}
}

func TestPublishPoolDigSendsTheIdempotencyKeyAndReportsAReplay(t *testing.T) {
	t.Setenv("GITHUB_REPOSITORY", "owner/repo")
	t.Setenv("GITHUB_RUN_ID", "777")
	var gotKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/orders/pool/prepaid":
			json.NewEncoder(w).Encode(map[string]any{"ok": true, "spendable_hmc": 50})
		case "/api/orders/pool/dig":
			gotKey = r.Header.Get("Idempotency-Key")
			json.NewEncoder(w).Encode(map[string]any{
				"campaign_id": "campaign-20261207t111111z", "customer_report_token": "tok", "replayed": true,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	api, err := newAPIClient(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	seed, _ := testDelegateSeed(t)
	creds, err := poolCredsFromEnv("HMC-w", func(k string) string {
		return map[string]string{publishTokenEnv: "tok", delegateKeyEnv: seed}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := publishPoolDig(context.Background(), api, creds, ciDigBody{DigPackage: "scan"}, 1.0)
	if err != nil {
		t.Fatal(err)
	}
	if gotKey == "" {
		t.Fatal("the order went out without an Idempotency-Key")
	}
	if len(gotKey) != 64 {
		t.Fatalf("key is not a sha256 hex digest: %q", gotKey)
	}
	if !got.Replayed {
		t.Fatal("the pool said replayed and the action did not carry it through")
	}
}
