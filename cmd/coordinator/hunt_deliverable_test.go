package main

import (
	"context"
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

func huntDeliverableMux(t *testing.T) (*http.ServeMux, *poolfuzz.Service) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "hunt-deliv.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	pf := &poolfuzz.Service{DB: db}
	mux := http.NewServeMux()
	addHuntDeliverableRoutes(mux, "admin-tok", "publish-tok", false, pf)
	return mux, pf
}

func TestHuntDeliverableCorpusAdminOnlyAndCampaignScoped(t *testing.T) {
	mux, pf := huntDeliverableMux(t)
	ctx := context.Background()
	now := time.Now().Unix()
	for _, id := range []string{"camp-a", "camp-b"} {
		if err := pf.RegisterCampaign(ctx, poolfuzz.Campaign{
			ID: id, CampaignType: "hunt", Title: id, Status: "completed",
			Config: map[string]any{"pool_distributed": true, "upstream_target_id": "jsmn"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pf.DB.ExecContext(ctx,
		`INSERT INTO fuzz_pool_corpus (campaign_id, input_u64, input_bytes, energy, edge_bucket, path_bucket, is_crash, first_seen_at, last_seen_at, exec_count)
		 VALUES ('camp-a', 1, ?, 1, 1, 1, 0, ?, ?, 1), ('camp-b', 1, ?, 1, 1, 1, 0, ?, ?, 1)`,
		[]byte("seed-a"), now, now, []byte("seed-b"), now, now); err != nil {
		t.Fatal(err)
	}

	unauth := httptest.NewRequest(http.MethodGet, "/api/fuzz/pool/campaigns/corpus?id=camp-a", nil)
	unauthRec := httptest.NewRecorder()
	mux.ServeHTTP(unauthRec, unauth)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth corpus %d", unauthRec.Code)
	}

	worker := httptest.NewRequest(http.MethodGet, "/api/fuzz/pool/campaigns/corpus?id=camp-a", nil)
	worker.Header.Set("X-Hackme-Admin-Token", "worker-tok")
	workerRec := httptest.NewRecorder()
	mux.ServeHTTP(workerRec, worker)
	if workerRec.Code != http.StatusUnauthorized {
		t.Fatalf("worker corpus %d", workerRec.Code)
	}

	publish := httptest.NewRequest(http.MethodGet, "/api/fuzz/pool/campaigns/corpus?id=camp-a", nil)
	publish.Header.Set("X-Hackme-Admin-Token", "publish-tok")
	publishRec := httptest.NewRecorder()
	mux.ServeHTTP(publishRec, publish)
	if publishRec.Code != http.StatusUnauthorized {
		t.Fatalf("publish corpus %d", publishRec.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/pool/campaigns/corpus?id=camp-a", nil)
	req.Header.Set("X-Hackme-Admin-Token", "admin-tok")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin corpus %d: %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["campaign_id"] != "camp-a" {
		t.Fatalf("campaign_id=%v", payload["campaign_id"])
	}
	if strings.Contains(rec.Body.String(), "736565642d62") { // seed-b
		t.Fatalf("campaign A leaked B: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "736565642d61") { // seed-a
		t.Fatalf("missing campaign A seed: %s", rec.Body.String())
	}
}

func TestHuntDeliverableCoverageIgnoresWorkerEdges(t *testing.T) {
	mux, pf := huntDeliverableMux(t)
	ctx := context.Background()
	now := time.Now().Unix()
	if err := pf.RegisterCampaign(ctx, poolfuzz.Campaign{
		ID: "camp-cov", CampaignType: "hunt", Title: "cov", Status: "completed",
		Config: map[string]any{"pool_distributed": true, "upstream_target_id": "no-such-target"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := pf.DB.ExecContext(ctx,
		`INSERT INTO fuzz_pool_corpus (campaign_id, input_u64, input_bytes, energy, edge_bucket, path_bucket, is_crash, first_seen_at, last_seen_at, exec_count)
		 VALUES ('camp-cov', 1, ?, 1, 99, 1, 0, ?, ?, 1)`,
		[]byte("cov-seed"), now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := pf.DB.ExecContext(ctx,
		`INSERT INTO fuzz_coverage_seen (campaign_id, kind, bucket, first_seen_at) VALUES ('camp-cov', 'proven_edge', 99, ?)`,
		now); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/pool/campaigns/coverage?id=camp-cov", nil)
	req.Header.Set("X-Hackme-Admin-Token", "admin-tok")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("coverage %d: %s", rec.Code, rec.Body.String())
	}
	var cov map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &cov); err != nil {
		t.Fatal(err)
	}
	if cov["worker_edges_trusted"] != false {
		t.Fatalf("trusted worker edges: %#v", cov)
	}
	if cov["proven"] == true {
		t.Fatalf("coverage proved without showmap: %#v", cov)
	}
	if cov["worker_edges_trusted"] != false {
		t.Fatalf("trusted worker edges: %#v", cov)
	}
	if cov["proven_edges"] != float64(0) && cov["proven_edges"] != 0 {
		t.Fatalf("stored proven_edge rows sold as proven_edges: %#v", cov)
	}
}

func TestHuntDeliverableStacksAdminOnlyPrivateWithheld(t *testing.T) {
	mux, pf := huntDeliverableMux(t)
	ctx := context.Background()
	now := time.Now().Unix()
	if err := pf.RegisterCampaign(ctx, poolfuzz.Campaign{
		ID: "camp-priv-stack", CampaignType: "hunt", Title: "priv", Status: "completed",
		Config: map[string]any{"pool_distributed": true, "hunt_private_repo": true, "upstream_target_id": "inv"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := pf.DB.ExecContext(ctx,
		`INSERT INTO fuzz_pool_corpus (campaign_id, input_u64, input_bytes, energy, edge_bucket, path_bucket, is_crash, first_seen_at, last_seen_at, exec_count)
		 VALUES ('camp-priv-stack', 1, ?, 1, 1, 1, 1, ?, ?, 1)`,
		[]byte("private-crash"), now, now); err != nil {
		t.Fatal(err)
	}

	unauth := httptest.NewRequest(http.MethodGet, "/api/fuzz/pool/campaigns/stacks?id=camp-priv-stack", nil)
	unauthRec := httptest.NewRecorder()
	mux.ServeHTTP(unauthRec, unauth)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth stacks %d", unauthRec.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/pool/campaigns/stacks?id=camp-priv-stack", nil)
	req.Header.Set("X-Hackme-Admin-Token", "admin-tok")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin stacks %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "private-crash") || strings.Contains(rec.Body.String(), "#0") {
		t.Fatalf("private stacks leaked: %s", rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["withheld"] != true {
		t.Fatalf("private stacks must be withheld: %#v", payload)
	}
}
