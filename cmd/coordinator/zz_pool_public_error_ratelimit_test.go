package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hackme/internal/poolfuzz"
	"hackme/internal/store"
)

func TestFuzzSubmitPublicReasonHidesSQL(t *testing.T) {
	if got := fuzzSubmitPublicReason(errString("sql: database is closed")); got != "submit failed" {
		t.Fatalf("got %q", got)
	}
	if got := fuzzSubmitPublicReason(errString("poolfuzz: work item lease expired")); got != "work item lease expired" {
		t.Fatalf("got %q", got)
	}
}

type errString string

func (e errString) Error() string { return string(e) }

func TestPoolListCacheMissHidesSQL(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "list-miss.db"))
	if err != nil {
		t.Fatal(err)
	}
	pf := &poolfuzz.Service{DB: db}
	mux := http.NewServeMux()
	addFuzzPoolRoutes(mux, "admin-tok", "worker-tok", "", false, testWorkManagerBare(), pf)
	_ = db.Close()

	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/pool/campaigns/list", nil)
	req.RemoteAddr = "203.0.113.80:9"
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("want 500, got %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(strings.ToLower(body), "sql") || strings.Contains(body, "database is closed") {
		t.Fatalf("list cache miss leaked store error: %s", body)
	}
	if !strings.Contains(body, "campaign list failed") {
		t.Fatalf("want constant reason, got %s", body)
	}
}

func TestSubmitErrorHidesSQL(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "submit-hide.db"))
	if err != nil {
		t.Fatal(err)
	}
	pf := &poolfuzz.Service{DB: db}
	mux := http.NewServeMux()
	addFuzzPoolRoutes(mux, "admin-tok", "worker-tok", "", true, testWorkManagerBare(), pf)
	_ = db.Close()

	body := `{"worker_id":"w-hide","campaign_id":"no-such","item_id":1,"input_n":1,"actual_input":1,"check_result":0}`
	req := httptest.NewRequest(http.MethodPost, "/api/fuzz/work/submit", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", "worker-tok")
	req.RemoteAddr = "203.0.113.81:9"
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	got := rec.Body.String()
	if strings.Contains(strings.ToLower(got), "sql") || strings.Contains(got, "database is closed") || strings.Contains(got, "poolfuzz:") {
		t.Fatalf("submit leaked internal error: %d %s", rec.Code, got)
	}
}

func TestCoordinatorPublicGETRateLimit(t *testing.T) {
	resetCoordPublicGETLimiter()
	t.Cleanup(resetCoordPublicGETLimiter)
	mux := ordersPublishMux(t)
	last := burstPublicGET(t, mux, "203.0.113.90:9", "")
	if last.Code != http.StatusTooManyRequests {
		t.Fatalf("want 429 after public GET burst, got %d %s", last.Code, last.Body.String())
	}
	if !strings.Contains(last.Body.String(), "rate limited") {
		t.Fatalf("want rate limited body, got %s", last.Body.String())
	}

	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/pool/stats", nil)
	req.RemoteAddr = "203.0.113.91:9"
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("other IP must not share the burst bucket, got %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
}

func TestCoordinatorPublicGETRateLimitUsesForwardedClientIP(t *testing.T) {
	resetCoordPublicGETLimiter()
	t.Cleanup(resetCoordPublicGETLimiter)
	prevTrust := trustClientForwardedFor
	trustClientForwardedFor = true
	t.Cleanup(func() { trustClientForwardedFor = prevTrust })

	mux := ordersPublishMux(t)
	last := burstPublicGET(t, mux, "127.0.0.1:9", "203.0.113.92")
	if last.Code != http.StatusTooManyRequests {
		t.Fatalf("proxied public IP must use the 20 req/s cap, got %d %s", last.Code, last.Body.String())
	}

	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/pool/stats", nil)
	req.RemoteAddr = "127.0.0.1:9"
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("true loopback client must keep the loopback budget, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestCoordinatorPublicGETLimitDoesNotCoverWorkerPOST(t *testing.T) {
	resetCoordPublicGETLimiter()
	t.Cleanup(resetCoordPublicGETLimiter)
	mux := ordersPublishMux(t)
	for i := 0; i < coordPublicGETPerSec+1; i++ {
		req := httptest.NewRequest(http.MethodGet, "/api/fuzz/pool/campaigns/list?limit=1", nil)
		req.RemoteAddr = "203.0.113.93:9"
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
	}
	for _, path := range []string{"/api/fuzz/work/claim", "/api/fuzz/work/submit"} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"worker_id":"w-post"}`))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "203.0.113.93:9"
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code == http.StatusTooManyRequests && strings.Contains(rec.Body.String(), "rate limited") {
			t.Fatalf("%s must not use the public GET limiter, got %d %s", path, rec.Code, rec.Body.String())
		}
	}
}

// burstPublicGET keeps issuing public list GETs until the per-second cap answers 429.
// A burst that straddles a Unix second used to reset the counter and flake under -race.
func burstPublicGET(t *testing.T, mux http.Handler, remote, realIP string) *httptest.ResponseRecorder {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	var last *httptest.ResponseRecorder
	for time.Now().Before(deadline) {
		req := httptest.NewRequest(http.MethodGet, "/api/fuzz/pool/campaigns/list?limit=1", nil)
		req.RemoteAddr = remote
		if realIP != "" {
			req.Header.Set("X-Real-IP", realIP)
		}
		last = httptest.NewRecorder()
		mux.ServeHTTP(last, req)
		if last.Code == http.StatusTooManyRequests {
			return last
		}
	}
	if last == nil {
		t.Fatal("public GET burst sent no request")
	}
	return last
}
