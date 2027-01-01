package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hackme/internal/chain"
	"hackme/internal/hunt"
	"hackme/internal/sandbox"
)

func hubPoolCreateApp(t *testing.T) (*app, string) {
	t.Helper()
	a, _ := newWalletTestApp(t)
	owner := chain.OrdersPrepaidNormalizeAddr(a.signer.Address())
	t.Setenv("HACKME_ORDERS_PUBLISH_TOKEN", "retry-fix-publish-token")
	t.Setenv("HACKME_POOL_ORDERS_PUBLISH_TOKEN", "retry-fix-publish-token")
	t.Setenv("HACKME_ORDERS_PREPAID_HUB_SECRET", "retry-fix-prepaid-hub-secret")
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "1")
	t.Setenv("HACKME_COORDINATOR_ADMIN_TOKEN", "retry-fix-coord-admin")
	t.Setenv("HACKME_ALLOW_PRIVATE_EGRESS", "1")
	t.Setenv("HACKME_ESCROW_OPEN_V2_ACTIVATION_HEIGHT", "")
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HACKME_REPO_ROOT", wd)
	chain.ResetEscrowOpenV2ActivationHeightForTest()
	t.Cleanup(chain.ResetEscrowOpenV2ActivationHeightForTest)
	coord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"orders_owner_secret":"retry-fix-owner-secret"}`))
	}))
	t.Cleanup(coord.Close)
	t.Setenv("HACKME_POOL_COORDINATOR_URL", coord.URL)
	t.Setenv("HACKME_COORDINATOR_URL", coord.URL)
	seedPrepaid(t, a, owner, 50)
	return a, owner
}

func postHubPool(t *testing.T, a *app, owner, path string, body any, idem string) *httptest.ResponseRecorder {
	t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", "retry-fix-publish-token")
	req.Header.Set("X-Hackme-Orders-Owner-Ref", owner)
	attachAppOwnerProofV2(t, a, req, owner)
	if idem != "" {
		req.Header.Set(idempotencyHeader, idem)
	}
	rec := httptest.NewRecorder()
	a.handleOrdersPoolAPI(rec, req)
	return rec
}

func TestHubDigRetryDoesNotDebitTwice(t *testing.T) {
	a, owner := hubPoolCreateApp(t)
	before := prepaidHMC(t, a, owner)
	body := map[string]any{
		"title": "retry-dig", "dig_preset": "scan_smoke", "dig_package": "scan",
		"budget_hmc": 1.0, "budget_runs": 64, "wasm_check_hex": sandbox.MinimalGateWasmHex,
	}
	first := postHubPool(t, a, owner, "/api/orders/pool/dig", body, "dig-retry-once-key")
	if first.Code != http.StatusOK {
		t.Fatalf("first dig: %d %s", first.Code, first.Body.String())
	}
	var created map[string]any
	if err := json.Unmarshal(first.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	cid, _ := created["campaign_id"].(string)
	if cid == "" {
		t.Fatalf("missing campaign_id: %s", first.Body.String())
	}
	afterFirst := prepaidHMC(t, a, owner)
	if afterFirst >= before-0.01 {
		t.Fatalf("first dig did not debit prepaid: before=%.4f after=%.4f", before, afterFirst)
	}

	second := postHubPool(t, a, owner, "/api/orders/pool/dig", body, "dig-retry-once-key")
	if second.Code != http.StatusOK {
		t.Fatalf("retry dig: %d %s", second.Code, second.Body.String())
	}
	var replay map[string]any
	if err := json.Unmarshal(second.Body.Bytes(), &replay); err != nil {
		t.Fatal(err)
	}
	if replay["campaign_id"] != cid {
		t.Fatalf("retry campaign %v want %s", replay["campaign_id"], cid)
	}
	if replay["replayed"] != true {
		t.Fatalf("retry was not a replay: %s", second.Body.String())
	}
	afterSecond := prepaidHMC(t, a, owner)
	if afterSecond != afterFirst {
		t.Fatalf("retry debited again: after first=%.4f after retry=%.4f", afterFirst, afterSecond)
	}

	missing := postHubPool(t, a, owner, "/api/orders/pool/dig", body, "")
	if missing.Code != http.StatusBadRequest || !strings.Contains(missing.Body.String(), "idempotency_key_required") {
		t.Fatalf("missing key: want 400 idempotency_key_required, got %d %s", missing.Code, missing.Body.String())
	}
	if prepaidHMC(t, a, owner) != afterFirst {
		t.Fatal("a create without a key spent prepaid")
	}
}

func TestStatusCapturingWriterReadsCampaignIDFromLargeHuntBody(t *testing.T) {
	payload := map[string]any{
		"ok": true,
		"campaign": map[string]any{
			"id":     "hunt-large-body-id",
			"config": map[string]any{"blob": strings.Repeat("x", 9000)},
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) <= 8<<10 {
		t.Fatalf("fixture too small: %d", len(raw))
	}
	rec := httptest.NewRecorder()
	w := &statusCapturingWriter{ResponseWriter: rec}
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(raw); err != nil {
		t.Fatal(err)
	}
	if got := w.campaignID(); got != "hunt-large-body-id" {
		t.Fatalf("campaign id %q from %d-byte hunt body", got, len(raw))
	}
}

func TestHubHuntCreateRetryDoesNotDebitTwice(t *testing.T) {
	a, owner := hubPoolCreateApp(t)
	// This is an accounting/HTTP replay test, not a native compiler test.
	// Use the embedded catalog and an inert published-harness fixture under a
	// temporary root. Nothing here executes the harness or disables sandboxing.
	root := t.TempDir()
	t.Setenv("HACKME_REPO_ROOT", root)
	hash, err := hunt.CatalogHarnessHash(root, "jsmn")
	if err != nil {
		t.Fatal(err)
	}
	cachePath, err := hunt.SafeCacheFile(root, "hunt-harness", hash, "bin")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(cachePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachePath, []byte("retry-accounting-harness-fixture"), 0o644); err != nil {
		t.Fatal(err)
	}
	seedDir := hunt.LibFuzzerSeedDir(root, "jsmn")
	if err := os.MkdirAll(seedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40; i++ {
		name := filepath.Join(seedDir, fmt.Sprintf("lf-retry-%02d.bin", i))
		payload := []byte(fmt.Sprintf(`{"retry":%d,"pad":"%s"}`, i, strings.Repeat("p", 180)))
		if err := os.WriteFile(name, payload, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	before := prepaidHMC(t, a, owner)
	body := map[string]any{
		"title": "hunt-create-retry", "package": "hunt_lite", "catalog": true, "target_id": "jsmn",
		"budget_hmc": 20.0, "pool_distributed": true, "status": "running",
	}
	first := postHubPool(t, a, owner, "/api/orders/pool/hunt", body, "hunt-create-retry-key")
	if first.Code != http.StatusOK {
		t.Fatalf("first hunt: %d %s", first.Code, first.Body.String())
	}
	if first.Body.Len() <= 8<<10 {
		t.Fatalf("hunt body %d bytes; seed corpus should exceed the old 8KiB capture window", first.Body.Len())
	}
	var created map[string]any
	if err := json.Unmarshal(first.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	camp, _ := created["campaign"].(map[string]any)
	cid, _ := camp["id"].(string)
	if cid == "" {
		t.Fatalf("missing hunt campaign id: %s", first.Body.String())
	}
	afterFirst := prepaidHMC(t, a, owner)
	if afterFirst >= before-0.01 {
		t.Fatalf("first hunt did not debit prepaid: before=%.4f after=%.4f", before, afterFirst)
	}

	time.Sleep(1100 * time.Millisecond)
	second := postHubPool(t, a, owner, "/api/orders/pool/hunt", body, "hunt-create-retry-key")
	if second.Code != http.StatusOK {
		t.Fatalf("retry hunt: %d %s", second.Code, second.Body.String())
	}
	var replay map[string]any
	if err := json.Unmarshal(second.Body.Bytes(), &replay); err != nil {
		t.Fatal(err)
	}
	if replay["campaign_id"] != cid {
		t.Fatalf("retry campaign %v want %s", replay["campaign_id"], cid)
	}
	if replay["replayed"] != true {
		t.Fatalf("retry was not a replay: %s", second.Body.String())
	}
	if prepaidHMC(t, a, owner) != afterFirst {
		t.Fatalf("hunt retry debited again: after first=%.4f after retry=%.4f", afterFirst, prepaidHMC(t, a, owner))
	}
}

func TestHubHuntIdempotencyReplayDoesNotDebit(t *testing.T) {
	a, owner := hubPoolCreateApp(t)
	before := prepaidHMC(t, a, owner)
	missing := postHubPool(t, a, owner, "/api/orders/pool/hunt", map[string]any{
		"title": "hunt-missing-key", "package": "hunt_lite", "catalog": true, "target_id": "jsmn",
	}, "")
	if missing.Code != http.StatusBadRequest || !strings.Contains(missing.Body.String(), "idempotency_key_required") {
		t.Fatalf("hunt missing key: want 400, got %d %s", missing.Code, missing.Body.String())
	}

	const camp = "hunt-retry-campaign"
	token := newReportToken()
	if _, err := a.db.Exec(`INSERT INTO fuzz_campaigns (id, campaign_type, status, title, owner_ref, created_at, report_token_hash)
		VALUES (?, 'hunt', 'running', 'hunt retry', ?, ?, ?)`, camp, owner, time.Now().Unix(), reportTokenHash(token)); err != nil {
		t.Fatal(err)
	}
	keyHash, err := poolCreateIdempotencyFromRequest(
		httptest.NewRequest(http.MethodPost, "/api/orders/pool/hunt", nil), owner, "")
	if err == nil {
		t.Fatalf("empty hunt key hashed: %s", keyHash)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/orders/pool/hunt", nil)
	req.Header.Set(idempotencyHeader, "hunt-retry-once-key")
	keyHash, err = poolCreateIdempotencyFromRequest(req, owner, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := rememberIdempotentOrder(context.Background(), a.db, keyHash, owner, camp, time.Now()); err != nil {
		t.Fatal(err)
	}

	retry := postHubPool(t, a, owner, "/api/orders/pool/hunt", map[string]any{
		"title": "hunt-retry", "package": "hunt_lite", "catalog": true, "target_id": "jsmn",
	}, "hunt-retry-once-key")
	if retry.Code != http.StatusOK {
		t.Fatalf("hunt replay: %d %s", retry.Code, retry.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(retry.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["campaign_id"] != camp || resp["replayed"] != true {
		t.Fatalf("hunt replay body %s", retry.Body.String())
	}
	if prepaidHMC(t, a, owner) != before {
		t.Fatal("hunt replay spent prepaid")
	}
}

func TestProxyOrdersPoolHubForwardsIdempotencyKey(t *testing.T) {
	var gotKey string
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.Header.Get(idempotencyHeader)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"campaign_id":"proxy-idem","hub_pool":true,"customer_report_token":"tok"}`))
	}))
	t.Cleanup(hub.Close)
	a := reviewRC20Customer(t, hub.URL)
	req := httptest.NewRequest(http.MethodPost, "/api/security-audit", nil)
	req.Header.Set(idempotencyHeader, "dash-dig-click-1")
	rec := httptest.NewRecorder()
	a.proxyOrdersPoolHub(rec, req, "/api/orders/pool/dig", []byte(`{"title":"proxy"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("proxy HTTP %d %s", rec.Code, rec.Body.String())
	}
	if gotKey != "dash-dig-click-1" {
		t.Fatalf("hub saw Idempotency-Key %q", gotKey)
	}
}

func TestPoolOrderRetryResumesInFlightCampaign(t *testing.T) {
	a, _ := newWalletTestApp(t)
	owner := strings.TrimSpace(a.signer.Address())
	orderJSON := []byte(`{"title":"paid-scan","dig_package":"scan"}`)
	a.insertPoolOrderMirror(context.Background(), "campaign-pool-inflight", securityAuditRequest{Title: "paid-scan", DigPackage: "scan", BudgetRuns: 64, BudgetSeconds: 3600}, "tx-inflight", nil, orderJSON)
	camp, tx, stored, ok := a.inFlightPoolOrder(context.Background(), owner)
	if !ok || camp != "campaign-pool-inflight" || tx != "tx-inflight" {
		t.Fatalf("in-flight lookup camp=%q tx=%q ok=%v", camp, tx, ok)
	}
	if !bytes.Equal(bytes.TrimSpace(stored), orderJSON) {
		t.Fatalf("stored order %s", stored)
	}
}

func TestPoolOrderUnpaidIntentIsInFlightAndKeepsCampaign(t *testing.T) {
	a, _ := newWalletTestApp(t)
	owner := strings.TrimSpace(a.signer.Address())
	orderJSON := []byte(`{"title":"paid-scan","dig_package":"scan"}`)
	audit := securityAuditRequest{Title: "paid-scan", DigPackage: "scan", BudgetRuns: 64, BudgetSeconds: 3600}
	if err := a.savePoolOrderMirror(context.Background(), "campaign-pool-unpaid", audit, "", 7, orderJSON); err != nil {
		t.Fatal(err)
	}
	camp, tx, stored, ok := a.inFlightPoolOrder(context.Background(), owner)
	if !ok || camp != "campaign-pool-unpaid" || tx != "" {
		t.Fatalf("unpaid intent lookup camp=%q tx=%q ok=%v", camp, tx, ok)
	}
	if !bytes.Equal(bytes.TrimSpace(stored), orderJSON) {
		t.Fatalf("stored order %s", stored)
	}
	if err := a.savePoolOrderMirror(context.Background(), "campaign-pool-unpaid", audit, "tx-recovered", 7, orderJSON); err != nil {
		t.Fatal(err)
	}
	camp, tx, _, ok = a.inFlightPoolOrder(context.Background(), owner)
	if !ok || camp != "campaign-pool-unpaid" || tx != "tx-recovered" {
		t.Fatalf("recovered intent camp=%q tx=%q ok=%v", camp, tx, ok)
	}
}

func TestMatchPoolOrderFundingUsesCampaignMemo(t *testing.T) {
	memo := ordersPoolEscrowMemoPrefix + "campaign-pool-unpaid"
	got := matchPoolOrderFunding([]chain.TransferStatusRow{
		{TxHash: "tx-other", Status: "included", To: "HMC-hub", Memo: "orders_escrow:v1:other"},
		{TxHash: "tx-rejected", Status: "rejected", To: "HMC-hub", Memo: memo},
		{TxHash: "tx-paid", Status: "pending", To: "HMC-hub", Memo: memo},
	}, memo, "HMC-hub")
	if got != "tx-paid" {
		t.Fatalf("matched %q", got)
	}
}

func TestFirstPartyHubCreateCallersSendStableIdentity(t *testing.T) {
	needles := map[string][]string{
		"tools/rc20_pool_client/main.go": {
			"Idempotency-Key", "campaign_id", `"id":`,
		},
		"scripts/tests/rc20_customer_pool_e2e.sh": {
			"--idempotency-key", "--campaign-id",
		},
		"scripts/tests/rc20_hunt_catalog_e2e.sh": {
			"--idempotency-key", "--campaign-id",
		},
		"scripts/tests/rc20_demo_multi_catalog_e2e.sh": {
			"--idempotency-key", "--campaign-id",
		},
		"scripts/tests/pool_coordinator_long_address_e2e.sh": {
			"--idempotency-key", "--campaign-id",
		},
		"scripts/tests/rc20_customer_orders_demo_e2e.sh": {
			"Idempotency-Key", "campaign_id",
		},
		"scripts/ops/docker_e2e_smoke.sh": {
			"Idempotency-Key", "campaign_id",
		},
		"cmd/fuzzingclient/hunt.go": {
			"Idempotency-Key", `"id":`,
		},
		"cmd/fuzzingclient/wizard.go": {
			"Idempotency-Key", "campaign_id", "apiDoAdminHdr",
		},
	}
	for path, want := range needles {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		src := string(raw)
		for _, n := range want {
			if !strings.Contains(src, n) {
				t.Errorf("%s missing %q", path, n)
			}
		}
	}
}

func TestOwnerProofV2RequiredByDefault(t *testing.T) {
	if !ordersOwnerProofRequireV2() {
		t.Fatal("code default must require v2 proofs")
	}
	t.Setenv("ORDERS_OWNER_PROOF_REQUIRE_V2", "0")
	if ordersOwnerProofRequireV2() {
		t.Fatal("explicit override must still allow v1")
	}
}

func TestDashboardDigHuntStartSendsIdempotencyKey(t *testing.T) {
	raw, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(raw)
	if !strings.Contains(html, "Idempotency-Key': idem") {
		t.Fatal("dashboard Start does not send Idempotency-Key")
	}
	if !strings.Contains(html, "setOrdersStartBusy(startBtn, true)") {
		t.Fatal("dashboard Start is not disabled while in flight")
	}
	if strings.Contains(html, "newOrdersStartIdempotencyKey") {
		t.Fatal("dashboard Start still mints a per-click Idempotency-Key")
	}
	if !strings.Contains(html, "body.campaign_id = ident.campaignId") {
		t.Fatal("dashboard Dig/Hunt Start must send a client-stable campaign_id")
	}
	if !strings.Contains(html, "body.id = ident.campaignId") {
		t.Fatal("dashboard Hunt Start must send a client-stable id")
	}
	if !strings.Contains(html, "dashboardDigCreateIdentity") || !strings.Contains(html, "dashboardHuntCreateIdentity") {
		t.Fatal("dashboard Start must derive identity from the Start form")
	}
}

func TestDigWizardSourceSendsIdempotencyKey(t *testing.T) {
	raw, err := os.ReadFile("cmd/fuzzingclient/wizard.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	if !strings.Contains(src, `"Idempotency-Key"`) {
		t.Fatal("Dig wizard does not send Idempotency-Key")
	}
	if !strings.Contains(src, "apiDoAdminHdr") {
		t.Fatal("Dig wizard still uses apiDoAdmin without extra headers")
	}
	if strings.Contains(src, `apiDoAdmin(base, adm, http.MethodPost, "/api/orders/pool-order"`) {
		t.Fatal("Dig wizard pool-order still posts without Idempotency-Key")
	}
	if strings.Contains(src, `apiDoAdmin(base, adm, http.MethodPost, path, body)`) {
		t.Fatal("Dig wizard security-audit still posts without Idempotency-Key")
	}
}

func TestDashboardHuntEconomicsLaneDoesNotOverclaimStart(t *testing.T) {
	raw, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(raw)
	if strings.Contains(html, "published <code class=\"text-warn/90\">harness_hash</code>") {
		t.Fatal("dashboard economics Hunt lane still presents published harness_hash")
	}
	if !strings.Contains(html, `id="eco-lane-hunt-copy">libFuzzer · AFL++ Deep · catalog Hunt pool Start. hunt_harness needs a public https pin plus source_rel or synth include, symbol, and shape. Compiled attach is not a Start path.`) {
		t.Fatal("dashboard economics Hunt lane must keep catalog Hunt as the pool Start path")
	}
	if !strings.Contains(html, "hunt_harness needs a public https pin plus source_rel or synth include, symbol, and shape") {
		t.Fatal("dashboard Hunt copy must say hunt_harness needs a public pin plus source_rel or synth")
	}
	if strings.Contains(html, "payer-supplied harness bytes") {
		t.Fatal("dashboard Hunt copy still claims hunt_harness needs payer-supplied harness bytes")
	}
	if !strings.Contains(html, "Compiled attach is not a Start path") {
		t.Fatal("dashboard Hunt copy must say compiled attach is not a Start path")
	}
}
