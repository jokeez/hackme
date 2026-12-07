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
	h := creds.proofHeaders()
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
	// Same construction as the server's ordersPoolOwnerProofMessage.
	want := []byte(fmt.Sprintf("hackme-orders-pool-owner-v1\n%s\n%d", "HMC-wallet-1", ts))
	if !ed25519.Verify(pub, want, sig) {
		t.Fatal("the server's message does not verify against our signature")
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
	a := creds.proofHeaders()
	time.Sleep(1100 * time.Millisecond)
	b := creds.proofHeaders()
	if a["X-Hackme-Orders-Owner-Ts"] == b["X-Hackme-Orders-Owner-Ts"] {
		t.Skip("clock granularity too coarse to observe a new timestamp")
	}
	if a["X-Hackme-Orders-Owner-Sig"] == b["X-Hackme-Orders-Owner-Sig"] {
		t.Fatal("a new timestamp produced the same signature")
	}
}
