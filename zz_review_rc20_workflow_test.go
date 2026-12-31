package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"hackme/internal/chain"
	"hackme/internal/hunt"
	"hackme/internal/nodecrypto"
	"hackme/internal/store"
)

func reviewRC20Customer(t *testing.T, hub string) *app {
	t.Helper()
	t.Setenv("HACKME_ORDERS_HUB_URL", hub)
	t.Setenv("HACKME_POOL_ORDERS_PUBLISH_TOKEN", "review-publish-token-for-local-tests")
	t.Setenv("HACKME_ORDERS_PREPAID_HUB_SECRET", "")
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "0")
	t.Setenv("HACKME_ADMIN_TOKEN", "review-local-admin-token-for-tests")
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "review.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	signer, err := nodecrypto.LoadOrCreate(filepath.Join(dir, "keys"))
	if err != nil {
		t.Fatal(err)
	}
	a := &app{db: db, chain: chain.New(db), signer: signer}
	if _, _, err := a.chain.InitGenesis(context.Background(), signer.Address()); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestReviewRC20CancelFailureIsReportedToCustomer(t *testing.T) {
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"ok":false,"error":"temporary maintenance"}`))
	}))
	defer hub.Close()
	a := reviewRC20Customer(t, hub.URL)
	ctx := context.Background()
	if err := a.mirrorHubPoolCampaignLocal(ctx, []byte(`{"campaign_id":"review-cancel","hub_pool":true,"pool_distributed":true}`)); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/fuzz/campaigns/review-cancel/status", bytes.NewBufferString(`{"status":"cancelled"}`))
	r.Header.Set("X-Hackme-Admin-Token", "review-local-admin-token-for-tests")
	w := httptest.NewRecorder()
	a.handleFuzzCampaignStatus(w, r, "review-cancel")
	if w.Code < 400 {
		t.Errorf("cancel was not accepted by hub: want error/pending response, got HTTP %d", w.Code)
	}
	c, err := a.getFuzzCampaign(ctx, "review-cancel")
	if err != nil {
		t.Fatal(err)
	}
	if c.Status == "cancelled" {
		t.Errorf("unconfirmed hub cancel is stored locally as cancelled")
	}
}

func TestReviewRC20CreateReturnsAuthoritativeReportURL(t *testing.T) {
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"campaign_id":"review-report","hub_pool":true,"pool_distributed":true,"customer_report_token":"local-test-report-token","report_url":"/api/fuzz/campaigns/review-report/report.html","gate_url":"/api/fuzz/campaigns/review-report/gate","pulse_url":"/api/fuzz/campaigns/review-report/pulse"}`))
	}))
	defer hub.Close()
	a := reviewRC20Customer(t, hub.URL)
	w := httptest.NewRecorder()
	a.proxyOrdersPoolHub(w, httptest.NewRequest(http.MethodPost, "/api/security-audit", nil), "/api/orders/pool/dig", []byte(`{"title":"review"}`))
	if w.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
	}
	var d map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"report", "gate", "pulse"} {
		key := kind + "_url"
		path := "/api/fuzz/campaigns/review-report/" + kind
		if kind == "report" {
			path += ".html"
		}
		got, _ := d[key].(string)
		parsed, err := url.Parse(got)
		expected, _ := url.Parse(hub.URL + path)
		if err != nil || parsed.Scheme != expected.Scheme || parsed.Host != expected.Host || parsed.Path != expected.Path {
			t.Errorf("%s must identify hub origin; got %v", key, d[key])
		}
	}
}

func TestReviewRC20LocalReportProxiesToHub(t *testing.T) {
	const tok = "local-test-report-token"
	const localAdmin = "must-not-reach-hub-admin-secret"
	var sawAdmin, sawAuth bool
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/fuzz/campaigns/review-proxy/report.html" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Hackme-Admin-Token") != "" {
			sawAdmin = true
		}
		if r.Header.Get("Authorization") != "" {
			sawAuth = true
		}
		if r.Header.Get("X-Hackme-Report-Token") != tok {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"ok":false}`))
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<html>hub-authoritative-report</html>`))
	}))
	defer hub.Close()
	a := reviewRC20Customer(t, hub.URL)
	if err := a.mirrorHubPoolCampaignLocal(context.Background(), []byte(`{
		"campaign_id":"review-proxy","hub_pool":true,"pool_distributed":true,
		"customer_report_token":"`+tok+`"
	}`)); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/review-proxy/report.html", nil)
	r.Header.Set("X-Hackme-Report-Token", tok)
	// Poison headers: proxy must strip these so local admin never reaches the hub.
	r.Header.Set("X-Hackme-Admin-Token", localAdmin)
	r.Header.Set("Authorization", "Bearer "+localAdmin)
	w := httptest.NewRecorder()
	a.handleFuzzCampaigns(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("proxy HTTP %d: %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("X-Hackme-Report-Source"); got != "hub_proxy" {
		t.Fatalf("X-Hackme-Report-Source=%q", got)
	}
	if !bytes.Contains(w.Body.Bytes(), []byte("hub-authoritative-report")) {
		t.Fatalf("body missing hub report: %s", w.Body.String())
	}
	if sawAdmin || sawAuth {
		t.Fatalf("hub received local admin credentials (admin=%v auth=%v)", sawAdmin, sawAuth)
	}
}

func TestReviewRC20HubPoolReportRejectsLocalAdminAlone(t *testing.T) {
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("hub must not be contacted without report token; got %s", r.URL.Path)
	}))
	defer hub.Close()
	a := reviewRC20Customer(t, hub.URL)
	if err := a.mirrorHubPoolCampaignLocal(context.Background(), []byte(`{
		"campaign_id":"review-admin-only","hub_pool":true,"pool_distributed":true,
		"customer_report_token":"unused-report-token"
	}`)); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/review-admin-only/report.html", nil)
	r.Header.Set("X-Hackme-Admin-Token", "review-local-admin-token-for-tests")
	w := httptest.NewRecorder()
	a.handleFuzzCampaigns(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("want 401 without report token, got %d: %s", w.Code, w.Body.String())
	}
}

func TestMirrorHubPoolCampaignKeepsPendingEscrowAndTarget(t *testing.T) {
	a := reviewRC20Customer(t, "http://127.0.0.1:9")
	if err := a.mirrorHubPoolCampaignLocal(context.Background(), []byte(`{
		"ok":true,"pending":true,"campaign_id":"review-pending",
		"campaign":{"id":"review-pending","status":"pending_escrow","campaign_type":"hunt","target_ref":"jsmn","title":"pending hunt"}
	}`)); err != nil {
		t.Fatal(err)
	}
	c, err := a.getFuzzCampaign(context.Background(), "review-pending")
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != "pending_escrow" {
		t.Fatalf("status %q, want pending_escrow", c.Status)
	}
	if c.TargetRef != "jsmn" {
		t.Fatalf("target_ref %q, want jsmn", c.TargetRef)
	}
}

func TestCustomerHuntDiffWithoutPoolStillForwardsToHub(t *testing.T) {
	var sawPath string
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"pending":true,"campaign_id":"review-diff","hub_pool":true,"customer_report_token":"diff-token"}`))
	}))
	defer hub.Close()
	a := reviewRC20Customer(t, hub.URL)
	req := httptest.NewRequest(http.MethodPost, "/api/hunt/campaigns", nil)
	w := httptest.NewRecorder()
	if !a.tryCustomerPoolHuntViaHub(w, req, hunt.CreateRequest{
		Package: "hunt_diff", PoolDistributed: false, LeftTargetID: "jsmn", RightTargetID: "jsmn", Family: "json",
	}) {
		t.Fatal("paid hunt_diff on a product Orders node must forward to the hub even when pool_distributed is false")
	}
	if sawPath != "/api/orders/pool/hunt" {
		t.Fatalf("hub path %q", sawPath)
	}
	if w.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
	}
}

func TestCIHuntBaselineHubPoolProxiesToHub(t *testing.T) {
	const tok = "local-test-report-token"
	const localAdmin = "must-not-reach-hub-admin-secret"
	var sawAdmin, sawTok bool
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ci/hunt/baseline" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Hackme-Admin-Token") != "" {
			sawAdmin = true
		}
		if r.Header.Get("X-Hackme-Report-Token") == tok {
			sawTok = true
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"baseline_id":"cust-hub","campaign_id":"review-ci"}`))
	}))
	defer hub.Close()
	a := reviewRC20Customer(t, hub.URL)
	if err := a.mirrorHubPoolCampaignLocal(context.Background(), []byte(`{
		"campaign_id":"review-ci","hub_pool":true,"pool_distributed":true,
		"customer_report_token":"`+tok+`",
		"campaign":{"id":"review-ci","status":"completed","campaign_type":"hunt","target_ref":"jsmn"}
	}`)); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"campaign_id": "review-ci"})
	r := httptest.NewRequest(http.MethodPost, "/api/ci/hunt/baseline", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Hackme-Report-Token", tok)
	r.Header.Set("X-Hackme-Admin-Token", localAdmin)
	w := httptest.NewRecorder()
	a.handleCIHuntBaseline(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
	}
	if sawAdmin {
		t.Fatal("local admin token reached the hub")
	}
	if !sawTok {
		t.Fatal("payer report token was not forwarded")
	}
	if !strings.Contains(w.Body.String(), "cust-hub") {
		t.Fatalf("hub freeze body: %s", w.Body.String())
	}
}

func TestCIHuntReplayHubPoolProxiesToHub(t *testing.T) {
	const tok = "local-test-report-token"
	const localAdmin = "must-not-reach-hub-admin-secret"
	var sawAdmin, sawTok bool
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ci/hunt" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Hackme-Admin-Token") != "" {
			sawAdmin = true
		}
		if r.Header.Get("X-Hackme-Report-Token") == tok {
			sawTok = true
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"pass":true,"baseline_id":"cust-hub"}`))
	}))
	defer hub.Close()
	a := reviewRC20Customer(t, hub.URL)
	if err := a.mirrorHubPoolCampaignLocal(context.Background(), []byte(`{
		"campaign_id":"review-ci-replay","hub_pool":true,"pool_distributed":true,
		"customer_report_token":"`+tok+`",
		"campaign":{"id":"review-ci-replay","status":"completed","campaign_type":"hunt","target_ref":"jsmn"}
	}`)); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{
		"baseline_id": "cust-hub",
		"commit":      "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		"git_url":     "https://github.com/example/repo.git",
	})
	r := httptest.NewRequest(http.MethodPost, "/api/ci/hunt", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Hackme-Report-Token", tok)
	r.Header.Set("X-Hackme-Admin-Token", localAdmin)
	w := httptest.NewRecorder()
	a.handleCIHunt(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
	}
	if sawAdmin {
		t.Fatal("local admin token reached the hub")
	}
	if !sawTok {
		t.Fatal("payer report token was not forwarded")
	}
	if w.Header().Get("X-Hackme-Report-Source") != "hub_proxy" {
		t.Fatalf("X-Hackme-Report-Source=%q", w.Header().Get("X-Hackme-Report-Source"))
	}
}

func TestCIHuntReplayHubPoolRejectsLocalAdminAlone(t *testing.T) {
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("hub must not be contacted without report token; got %s", r.URL.Path)
	}))
	defer hub.Close()
	a := reviewRC20Customer(t, hub.URL)
	body, _ := json.Marshal(map[string]any{"baseline_id": "cust-hub"})
	r := httptest.NewRequest(http.MethodPost, "/api/ci/hunt", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Hackme-Admin-Token", "review-local-admin-token-for-tests")
	w := httptest.NewRecorder()
	a.handleCIHunt(w, r)
	if w.Code != http.StatusUnauthorized && w.Code != http.StatusNotFound {
		t.Fatalf("want 401/404 without report token, got %d: %s", w.Code, w.Body.String())
	}
}

func TestCustomerPoolHuntRejectsInventoryPathBeforeHub(t *testing.T) {
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("hub must not receive a customer inventory path; got %s", r.URL.Path)
	}))
	defer hub.Close()
	a := reviewRC20Customer(t, hub.URL)
	req := httptest.NewRequest(http.MethodPost, "/api/hunt/campaigns", nil)
	w := httptest.NewRecorder()
	if !a.tryCustomerPoolHuntViaHub(w, req, hunt.CreateRequest{
		Package: "hunt_lite", PoolDistributed: true,
		Inventory: &hunt.TargetSummary{Path: "fuzz/customer_secret.c", Source: "inventory"},
		Repo:      &hunt.RepoPinRequest{Path: "/tmp/customer-only-repo"},
	}) {
		t.Fatal("product Orders Hunt must handle a forwarded inventory create")
	}
	if w.Code != http.StatusBadRequest {
		t.Fatalf("want 400, got %d: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "customer_secret") || strings.Contains(w.Body.String(), "customer-only-repo") {
		t.Fatalf("error body leaked customer path: %s", w.Body.String())
	}
	if strings.Contains(w.Body.String(), "attach harness_hash") {
		t.Fatalf("Orders hub-forward still presents harness_hash as a Start path: %s", w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "not a Start path") {
		t.Fatalf("Orders hub-forward inventory reject must say compiled attach is not a Start path: %s", w.Body.String())
	}
}

func TestCustomerPoolHuntRejectsGitURLBeforeHub(t *testing.T) {
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("hub must not receive a Lite/Standard/Heavy git_url create; got %s", r.URL.Path)
	}))
	defer hub.Close()
	a := reviewRC20Customer(t, hub.URL)
	req := httptest.NewRequest(http.MethodPost, "/api/hunt/campaigns", nil)
	w := httptest.NewRecorder()
	if !a.tryCustomerPoolHuntViaHub(w, req, hunt.CreateRequest{
		Package: "hunt_lite", PoolDistributed: true,
		Repo: &hunt.RepoPinRequest{GitURL: "https://github.com/example/repo.git"},
	}) {
		t.Fatal("product Orders Hunt must handle a forwarded Lite git_url create")
	}
	if w.Code != http.StatusBadRequest {
		t.Fatalf("want 400, got %d: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "published harness hashes") || strings.Contains(w.Body.String(), "attach harness_hash") {
		t.Fatalf("Orders hub-forward git_url reject still presents published harness attach as a Start path: %s", w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "not a Start path") {
		t.Fatalf("Orders hub-forward git_url reject must say compiled attach is not a Start path: %s", w.Body.String())
	}
}

func TestCustomerPoolHuntCatalogWithoutHashStillForwards(t *testing.T) {
	var saw bool
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		saw = true
		if r.URL.Path != "/api/orders/pool/hunt" {
			t.Fatalf("catalog Hunt forwarded to unexpected path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"id":"catalog-forward"}`))
	}))
	defer hub.Close()
	a := reviewRC20Customer(t, hub.URL)
	req := httptest.NewRequest(http.MethodPost, "/api/hunt/campaigns", nil)
	w := httptest.NewRecorder()
	if !a.tryCustomerPoolHuntViaHub(w, req, hunt.CreateRequest{
		Package: "hunt_lite", PoolDistributed: true, Catalog: true, TargetID: "jsmn",
	}) {
		t.Fatal("product Orders Hunt must forward catalog Hunt without harness_hash")
	}
	if !saw {
		t.Fatal("catalog Hunt without harness_hash never reached the hub")
	}
	if w.Code != http.StatusOK {
		t.Fatalf("catalog forward status=%d body=%s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "hub_harness_attach_unsupported") {
		t.Fatalf("catalog Hunt without harness_hash was rejected as compiled attach: %s", w.Body.String())
	}
}

func TestCustomerPoolHuntRejectsHarnessHashBeforeHub(t *testing.T) {
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("hub must not receive a Lite compiled harness_hash attach; got %s", r.URL.Path)
	}))
	defer hub.Close()
	a := reviewRC20Customer(t, hub.URL)
	req := httptest.NewRequest(http.MethodPost, "/api/hunt/campaigns", nil)
	w := httptest.NewRecorder()
	if !a.tryCustomerPoolHuntViaHub(w, req, hunt.CreateRequest{
		Package: "hunt_lite", PoolDistributed: true, Catalog: true, TargetID: "jsmn",
		HarnessHash:          "0123456789abcdef0123456789abcdef",
		HarnessContentSHA256: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	}) {
		t.Fatal("product Orders Hunt must handle a forwarded Lite harness_hash create")
	}
	if w.Code != http.StatusBadRequest {
		t.Fatalf("want 400, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "not a Start path") {
		t.Fatalf("Orders hub-forward harness_hash reject must say compiled attach is not a Start path: %s", w.Body.String())
	}
}

func TestCustomerOneShotRejectedOnHubForwardNode(t *testing.T) {
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("hub must not receive a product one-shot attach; got %s", r.URL.Path)
	}))
	defer hub.Close()
	a := reviewRC20Customer(t, hub.URL)
	body, _ := json.Marshal(map[string]any{
		"package": "hunt_lite", "binary_path": "/tmp/harness.bin", "pool_distributed": true,
	})
	r := httptest.NewRequest(http.MethodPost, "/api/hunt/campaigns/one-shot", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Hackme-Admin-Token", "review-local-admin-token-for-tests")
	w := httptest.NewRecorder()
	a.handleHuntCampaignOneShot(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("want 400, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "not a Start path") {
		t.Fatalf("one-shot reject body: %s", w.Body.String())
	}
}

func TestPendingHubPoolCancelGoesToHub(t *testing.T) {
	var sawCancel bool
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/orders/pool/cancel" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Hackme-Admin-Token") == "review-local-admin-token-for-tests" {
			t.Fatal("local admin token reached the hub")
		}
		sawCancel = true
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"campaign_id":"review-pending-cancel","status":"cancelled"}`))
	}))
	defer hub.Close()
	a := reviewRC20Customer(t, hub.URL)
	if err := a.mirrorHubPoolCampaignLocal(context.Background(), []byte(`{
		"ok":true,"pending":true,"campaign_id":"review-pending-cancel","hub_pool":true,
		"campaign":{"id":"review-pending-cancel","status":"pending_escrow","campaign_type":"hunt","target_ref":"jsmn"}
	}`)); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/fuzz/campaigns/review-pending-cancel/status", bytes.NewBufferString(`{"status":"cancelled"}`))
	r.Header.Set("X-Hackme-Admin-Token", "review-local-admin-token-for-tests")
	w := httptest.NewRecorder()
	a.handleFuzzCampaignStatus(w, r, "review-pending-cancel")
	if w.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
	}
	if !sawCancel {
		t.Fatal("pending hub campaign cancel was not forwarded")
	}
	c, err := a.getFuzzCampaign(context.Background(), "review-pending-cancel")
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != "cancelled" {
		t.Fatalf("status %q, want cancelled", c.Status)
	}
}

func TestPendingHubPoolCancelStaysPendingIfHubFails(t *testing.T) {
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"ok":false,"error":"temporary maintenance"}`))
	}))
	defer hub.Close()
	a := reviewRC20Customer(t, hub.URL)
	if err := a.mirrorHubPoolCampaignLocal(context.Background(), []byte(`{
		"ok":true,"pending":true,"campaign_id":"review-pending-fail","hub_pool":true,
		"campaign":{"id":"review-pending-fail","status":"pending_escrow","campaign_type":"hunt"}
	}`)); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/fuzz/campaigns/review-pending-fail/status", bytes.NewBufferString(`{"status":"cancelled"}`))
	r.Header.Set("X-Hackme-Admin-Token", "review-local-admin-token-for-tests")
	w := httptest.NewRecorder()
	a.handleFuzzCampaignStatus(w, r, "review-pending-fail")
	if w.Code < 400 {
		t.Fatalf("want hub cancel failure, got HTTP %d: %s", w.Code, w.Body.String())
	}
	c, err := a.getFuzzCampaign(context.Background(), "review-pending-fail")
	if err != nil {
		t.Fatal(err)
	}
	if c.Status == "cancelled" {
		t.Fatal("unconfirmed hub pending cancel is stored locally as cancelled")
	}
}
