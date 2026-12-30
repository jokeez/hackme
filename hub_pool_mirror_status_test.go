package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hackme/internal/chain"
	"hackme/internal/nodecrypto"
	"hackme/internal/store"
)

func hubPoolMirrorCustomer(t *testing.T, hub string) *app {
	t.Helper()
	t.Setenv("HACKME_ORDERS_HUB_URL", hub)
	t.Setenv("HACKME_POOL_ORDERS_PUBLISH_TOKEN", "mirror-publish-token-for-local-tests")
	t.Setenv("HACKME_ORDERS_PREPAID_HUB_SECRET", "")
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "0")
	t.Setenv("HACKME_ADMIN_TOKEN", "mirror-local-admin-token-for-tests")
	t.Setenv("HACKME_POOL_COORDINATOR_URL", "")
	t.Setenv("HACKME_COORDINATOR_URL", "")
	dir := t.TempDir()
	t.Setenv("HACKME_DATA_DIR", dir)
	db, err := store.Open(filepath.Join(dir, "mirror.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	signer, err := nodecrypto.LoadOrCreate(filepath.Join(dir, "keys"))
	if err != nil {
		t.Fatal(err)
	}
	a := &app{db: db, chain: chain.New(db), signer: signer, dataDir: dir}
	if _, _, err := a.chain.InitGenesis(context.Background(), signer.Address()); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestHubPoolCIProxyTimeoutCoversCloneAndReplay(t *testing.T) {
	clone := 180 * time.Second
	replay := 5*time.Minute + 30*time.Second
	action := 9 * time.Minute
	need := clone + replay
	if hubPoolCIProxyTimeout < need {
		t.Fatalf("proxy timeout %s < clone+replay %s", hubPoolCIProxyTimeout, need)
	}
	if hubPoolCIProxyTimeout < action {
		t.Fatalf("proxy timeout %s < Fuzz Action budget %s", hubPoolCIProxyTimeout, action)
	}
	if hubPoolCIProxyTimeout < need+15*time.Second {
		t.Fatalf("proxy timeout %s needs a small margin over %s", hubPoolCIProxyTimeout, need)
	}
	if hubPoolCIProxyTimeout <= 120*time.Second {
		t.Fatalf("proxy timeout %s must exceed the 120s process WriteTimeout", hubPoolCIProxyTimeout)
	}
}

func TestHubPoolCIProxyWaitsForDelayedHub(t *testing.T) {
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ci/hunt" {
			http.NotFound(w, r)
			return
		}
		time.Sleep(150 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"pass":true}`))
	}))
	defer hub.Close()
	a := hubPoolMirrorCustomer(t, hub.URL)
	if err := a.mirrorHubPoolCampaignLocal(context.Background(), []byte(`{
		"campaign_id":"mirror-ci-delay","hub_pool":true,"pool_distributed":true,
		"customer_report_token":"delay-report-token",
		"campaign":{"id":"mirror-ci-delay","status":"completed","campaign_type":"hunt"}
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
	r.Header.Set("X-Hackme-Report-Token", "delay-report-token")
	w := httptest.NewRecorder()
	if !a.maybeProxyMissingHubPoolCIReplay(w, r, "/api/ci/hunt", body) {
		t.Fatal("expected hub Hunt CI proxy")
	}
	if w.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
	}
}

func TestHubPoolMirrorGETStaysPendingBeforeLaunch(t *testing.T) {
	const tok = "pending-launch-report-token"
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/fuzz/campaigns/mirror-pending/pulse" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Hackme-Admin-Token") != "" {
			t.Error("local admin token reached the hub")
		}
		if r.Header.Get("X-Hackme-Report-Token") != tok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "status": "pending_escrow"})
	}))
	defer hub.Close()
	a := hubPoolMirrorCustomer(t, hub.URL)
	if err := a.mirrorHubPoolCampaignLocal(context.Background(), []byte(`{
		"ok":true,"pending":true,"campaign_id":"mirror-pending","hub_pool":true,
		"customer_report_token":"`+tok+`",
		"campaign":{"id":"mirror-pending","status":"pending_escrow","campaign_type":"hunt","target_ref":"jsmn"}
	}`)); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/mirror-pending", nil)
	r.Header.Set("X-Hackme-Admin-Token", "mirror-local-admin-token-for-tests")
	w := httptest.NewRecorder()
	a.handleFuzzCampaigns(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["pending"] != true {
		t.Fatalf("pending=%v want true before hub launch", got["pending"])
	}
	if got["spendable"] != false {
		t.Fatalf("spendable=%v want false", got["spendable"])
	}
	camp, _ := got["campaign"].(map[string]any)
	if toString(camp["status"]) != "pending_escrow" {
		t.Fatalf("status=%v want pending_escrow", camp["status"])
	}
	if toString(camp["status"]) == "running" {
		t.Fatal("unlaunched hub-pool mirror claimed running")
	}
}

func TestHubPoolMirrorGETAndCompleteAfterHubLaunch(t *testing.T) {
	const tok = "launched-report-token"
	var sawFinalize bool
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Hackme-Admin-Token") == "mirror-local-admin-token-for-tests" {
			t.Error("local admin token reached the hub")
		}
		switch r.URL.Path {
		case "/api/fuzz/campaigns/mirror-live/pulse":
			if r.Header.Get("X-Hackme-Report-Token") != tok {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "status": "running"})
		case "/api/orders/pool/finalize":
			sawFinalize = true
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"campaign_id":"mirror-live","status":"completed"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer hub.Close()
	a := hubPoolMirrorCustomer(t, hub.URL)
	if err := a.mirrorHubPoolCampaignLocal(context.Background(), []byte(`{
		"ok":true,"pending":true,"campaign_id":"mirror-live","hub_pool":true,
		"customer_report_token":"`+tok+`",
		"campaign":{"id":"mirror-live","status":"pending_escrow","campaign_type":"hunt","target_ref":"jsmn"}
	}`)); err != nil {
		t.Fatal(err)
	}

	get := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/mirror-live", nil)
	get.Header.Set("X-Hackme-Admin-Token", "mirror-local-admin-token-for-tests")
	gw := httptest.NewRecorder()
	a.handleFuzzCampaigns(gw, get)
	if gw.Code != http.StatusOK {
		t.Fatalf("GET HTTP %d: %s", gw.Code, gw.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(gw.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["pending"] == true {
		t.Fatal("GET still pending after hub launch")
	}
	if got["spendable"] != false {
		t.Fatalf("hub-pool GET spendable=%v, escrow is not local", got["spendable"])
	}
	camp, _ := got["campaign"].(map[string]any)
	if toString(camp["status"]) != "running" {
		t.Fatalf("status=%v want running after hub launch", camp["status"])
	}

	st := httptest.NewRequest(http.MethodPost, "/api/fuzz/campaigns/mirror-live/status", bytes.NewBufferString(`{"status":"completed"}`))
	st.Header.Set("X-Hackme-Admin-Token", "mirror-local-admin-token-for-tests")
	sw := httptest.NewRecorder()
	a.handleFuzzCampaignStatus(sw, st, "mirror-live")
	if sw.Code != http.StatusOK {
		t.Fatalf("complete HTTP %d: %s", sw.Code, sw.Body.String())
	}
	if !sawFinalize {
		t.Fatal("launched hub-pool complete was not forwarded")
	}
	c, err := a.getFuzzCampaign(context.Background(), "mirror-live")
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != "completed" {
		t.Fatalf("status %q, want completed", c.Status)
	}
}

func TestHubPoolMirrorCompleteStaysLockedBeforeLaunch(t *testing.T) {
	const tok = "still-pending-report-token"
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/fuzz/campaigns/mirror-lock/pulse" {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "status": "pending_escrow"})
			return
		}
		http.NotFound(w, r)
	}))
	defer hub.Close()
	a := hubPoolMirrorCustomer(t, hub.URL)
	if err := a.mirrorHubPoolCampaignLocal(context.Background(), []byte(`{
		"ok":true,"pending":true,"campaign_id":"mirror-lock","hub_pool":true,
		"customer_report_token":"`+tok+`",
		"campaign":{"id":"mirror-lock","status":"pending_escrow","campaign_type":"hunt"}
	}`)); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/fuzz/campaigns/mirror-lock/status", bytes.NewBufferString(`{"status":"completed"}`))
	r.Header.Set("X-Hackme-Admin-Token", "mirror-local-admin-token-for-tests")
	w := httptest.NewRecorder()
	a.handleFuzzCampaignStatus(w, r, "mirror-lock")
	if w.Code != http.StatusConflict {
		t.Fatalf("want pending_locked, got HTTP %d: %s", w.Code, w.Body.String())
	}
	if !bytes.Contains(w.Body.Bytes(), []byte("pending_locked")) {
		t.Fatalf("body: %s", w.Body.String())
	}
}

func TestPoolProgressMirrorPromotesPendingHubCampaignToRunning(t *testing.T) {
	coord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/fuzz/pool/campaigns/progress" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true, "id": "mirror-coord-live", "status": "running",
			"runs_done": 3, "budget_runs": 64,
		})
	}))
	defer coord.Close()
	t.Setenv("HACKME_POOL_COORDINATOR_URL", coord.URL)
	t.Setenv("HACKME_COORDINATOR_ADMIN_TOKEN", "coord-admin")

	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "pending-run.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	const camp = "mirror-coord-live"
	if _, err := db.ExecContext(ctx,
		`INSERT INTO fuzz_campaigns
		 (id, campaign_type, status, title, description, owner_ref, task_id, target_ref, budget_runs, budget_seconds, config_json, summary_json, report_token_hash, report_token_issued_at, created_at, started_at, completed_at)
		 VALUES (?, 'hunt', 'pending_escrow', 'hub hunt', '', '', '', 'jsmn', 64, 3600, '{"pool_distributed":true,"hub_pool":true}', '{}', '', 0, 1, 0, 0)`,
		camp); err != nil {
		t.Fatal(err)
	}
	a := &app{db: db}
	if err := a.syncPoolCampaignProgressFromCoordinator(ctx, camp); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := db.QueryRowContext(ctx, `SELECT status FROM fuzz_campaigns WHERE id=?`, camp).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "running" {
		t.Fatalf("status=%s want running after coordinator launch", status)
	}
}

func TestPoolProgressPendingStaysPendingWhenCoordinatorPlanned(t *testing.T) {
	coord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/fuzz/pool/campaigns/progress" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true, "id": "mirror-coord-planned", "status": "planned",
			"runs_done": 0, "budget_runs": 64,
		})
	}))
	defer coord.Close()
	t.Setenv("HACKME_POOL_COORDINATOR_URL", coord.URL)
	t.Setenv("HACKME_COORDINATOR_ADMIN_TOKEN", "coord-admin")

	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "pending-planned.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	const camp = "mirror-coord-planned"
	if _, err := db.ExecContext(ctx,
		`INSERT INTO fuzz_campaigns
		 (id, campaign_type, status, title, description, owner_ref, task_id, target_ref, budget_runs, budget_seconds, config_json, summary_json, report_token_hash, report_token_issued_at, created_at, started_at, completed_at)
		 VALUES (?, 'hunt', 'pending_escrow', 'hub hunt', '', '', '', 'jsmn', 64, 3600, '{"pool_distributed":true,"hub_pool":true}', '{}', '', 0, 1, 0, 0)`,
		camp); err != nil {
		t.Fatal(err)
	}
	a := &app{db: db}
	if err := a.syncPoolCampaignProgressFromCoordinator(ctx, camp); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := db.QueryRowContext(ctx, `SELECT status FROM fuzz_campaigns WHERE id=?`, camp).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "pending_escrow" {
		t.Fatalf("status=%s want pending_escrow while coordinator is still planned", status)
	}
}

func TestCIHuntReplayMirrorsCampaignForGateProxy(t *testing.T) {
	const origTok = "orig-hub-report-token"
	const replayTok = "replay-hub-report-token"
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/ci/hunt" && r.Method == http.MethodPost:
			if r.Header.Get("X-Hackme-Report-Token") != origTok {
				http.Error(w, "token", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"complete":true,"pass":true,"campaign_id":"hunt-regress-replay1","customer_report_token":"` + replayTok + `"}`))
		case r.URL.Path == "/api/fuzz/campaigns/hunt-regress-replay1/gate" && r.Method == http.MethodGet:
			if r.Header.Get("X-Hackme-Report-Token") != replayTok {
				http.Error(w, "token", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"pass":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer hub.Close()
	a := hubPoolMirrorCustomer(t, hub.URL)
	if err := a.mirrorHubPoolCampaignLocal(context.Background(), []byte(`{
		"campaign_id":"mirror-ci-replay","hub_pool":true,"pool_distributed":true,
		"customer_report_token":"`+origTok+`",
		"campaign":{"id":"mirror-ci-replay","status":"completed","campaign_type":"hunt"}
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
	r.Header.Set("X-Hackme-Report-Token", origTok)
	w := httptest.NewRecorder()
	if !a.maybeProxyMissingHubPoolCIReplay(w, r, "/api/ci/hunt", body) {
		t.Fatal("expected hub Hunt CI proxy")
	}
	if w.Code != http.StatusOK {
		t.Fatalf("replay HTTP %d: %s", w.Code, w.Body.String())
	}

	gate := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/hunt-regress-replay1/gate", nil)
	gate.Header.Set("X-Hackme-Report-Token", replayTok)
	gw := httptest.NewRecorder()
	a.handleFuzzCampaigns(gw, gate)
	if gw.Code != http.StatusOK {
		t.Fatalf("gate HTTP %d: %s", gw.Code, gw.Body.String())
	}
	if gw.Header().Get("X-Hackme-Report-Source") != "hub_proxy" {
		t.Fatalf("gate was not proxied: %s", gw.Body.String())
	}
}

func TestCIHuntReplayLocalOnlyTokenNotProxied(t *testing.T) {
	const localTok = "local-only-report-token"
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("hub must not receive a local-only report token; got %s", r.URL.Path)
	}))
	defer hub.Close()
	a := hubPoolMirrorCustomer(t, hub.URL)
	if _, err := a.db.Exec(`INSERT INTO fuzz_campaigns
		 (id, campaign_type, status, title, description, owner_ref, task_id, target_ref, budget_runs, budget_seconds, config_json, summary_json, report_token_hash, report_token_issued_at, created_at, started_at, completed_at)
		 VALUES ('local-only-hunt', 'hunt', 'completed', 'local', '', '', '', 'jsmn', 8, 3600, '{}', '{}', ?, 1, 1, 1, 1)`,
		reportTokenHash(localTok)); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{
		"baseline_id": "cust-hub",
		"commit":      "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		"git_url":     "https://github.com/example/repo.git",
	})
	r := httptest.NewRequest(http.MethodPost, "/api/ci/hunt", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Hackme-Report-Token", localTok)
	w := httptest.NewRecorder()
	a.handleCIHunt(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("want 404 for local-only token, got HTTP %d: %s", w.Code, w.Body.String())
	}
}

func TestCIHuntReplayHubPoolTokenStillProxies(t *testing.T) {
	const tok = "hub-pool-replay-token"
	var sawTok, sawAdmin bool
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
		_, _ = w.Write([]byte(`{"ok":true,"pass":true}`))
	}))
	defer hub.Close()
	a := hubPoolMirrorCustomer(t, hub.URL)
	if err := a.mirrorHubPoolCampaignLocal(context.Background(), []byte(`{
		"campaign_id":"hub-pool-replay","hub_pool":true,"pool_distributed":true,
		"customer_report_token":"`+tok+`",
		"campaign":{"id":"hub-pool-replay","status":"completed","campaign_type":"hunt"}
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
	r.Header.Set("X-Hackme-Admin-Token", "mirror-local-admin-token-for-tests")
	w := httptest.NewRecorder()
	a.handleCIHunt(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
	}
	if sawAdmin {
		t.Fatal("local admin token reached the hub")
	}
	if !sawTok {
		t.Fatal("hub-pool report token was not forwarded")
	}
}

func TestHubPoolReportTokenStoreIsPrivateAndUnexposed(t *testing.T) {
	const tok = "store-review-report-token"
	a := hubPoolMirrorCustomer(t, "http://127.0.0.1:9")
	if err := a.mirrorHubPoolCampaignLocal(context.Background(), []byte(`{
		"campaign_id":"token-store-camp","hub_pool":true,"pool_distributed":true,
		"customer_report_token":"`+tok+`",
		"campaign":{"id":"token-store-camp","status":"pending_escrow","campaign_type":"hunt"}
	}`)); err != nil {
		t.Fatal(err)
	}
	dir := a.hubPoolReportTokenDir()
	if dir == "" {
		t.Fatal("token store dir missing")
	}
	if hubPoolReportTokenDirPublic(dir) || strings.Contains(filepath.ToSlash(dir), "/web/site") {
		t.Fatalf("token store is under a public web path: %s", dir)
	}
	if !strings.HasPrefix(dir, a.dataDir) {
		t.Fatalf("token store %s is not under dataDir", dir)
	}
	path := filepath.Join(dir, "token-store-camp")
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("token file mode %o, want 0600", st.Mode().Perm())
	}
	dst, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if dst.Mode().Perm() != 0o700 {
		t.Fatalf("token dir mode %o, want 0700", dst.Mode().Perm())
	}

	get := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/token-store-camp", nil)
	get.Header.Set("X-Hackme-Admin-Token", "mirror-local-admin-token-for-tests")
	gw := httptest.NewRecorder()
	a.handleFuzzCampaigns(gw, get)
	if gw.Code != http.StatusOK {
		t.Fatalf("GET HTTP %d: %s", gw.Code, gw.Body.String())
	}
	if strings.Contains(gw.Body.String(), tok) {
		t.Fatal("GET campaign leaked stored report token")
	}

	idx := httptest.NewRequest(http.MethodGet, "/hub_pool_report_tokens/token-store-camp", nil)
	iw := httptest.NewRecorder()
	a.handleIndex(iw, idx)
	if iw.Code != http.StatusNotFound {
		t.Fatalf("token path must not be web-served, got HTTP %d", iw.Code)
	}
	if strings.Contains(iw.Body.String(), tok) {
		t.Fatal("index handler leaked stored report token")
	}
}
