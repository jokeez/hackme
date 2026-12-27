package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hackme/internal/hunt"
)

func TestHuntCorpusAndCoverageExportHonesty(t *testing.T) {
	a, db := newWalletTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "admin-secret-deliverable")
	const camp = "hunt-deliver-camp"
	const token = "customer-report-token-deliver"
	seedFuzzCampaignWithReportToken(t, a, camp, token)
	_, err := db.ExecContext(context.Background(),
		`UPDATE fuzz_campaigns SET campaign_type='hunt', status='completed', config_json=?, summary_json=? WHERE id=?`,
		`{"upstream_target_id":"jsmn","hunt_package":"hunt_standard"}`,
		`{"runs_done":4,"new_edges":99}`, camp)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if _, err := db.ExecContext(context.Background(),
		`INSERT INTO fuzz_pool_corpus (campaign_id, input_u64, input_bytes, energy, edge_bucket, path_bucket, is_crash, first_seen_at, last_seen_at, exec_count)
		 VALUES (?, 1, ?, 3, 7, 1, 0, ?, ?, 1), (?, 2, ?, 1, 8, 1, 0, ?, ?, 1)`,
		camp, []byte(`{"a":1}`), now, now, camp, []byte(`{"a":1}`), now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(context.Background(),
		`INSERT INTO fuzz_coverage_seen (campaign_id, kind, bucket, first_seen_at) VALUES (?, 'edge', 7, ?)`,
		camp, now); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+camp+"/corpus/export", nil)
	req.Header.Set("X-Hackme-Report-Token", token)
	rec := httptest.NewRecorder()
	a.handleFuzzCampaigns(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("corpus export %d: %s", rec.Code, rec.Body.String())
	}
	var corpus map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &corpus); err != nil {
		t.Fatal(err)
	}
	if intFromAny(corpus["count"]) != 1 {
		t.Fatalf("duplicate corpus bytes must collapse: %s", rec.Body.String())
	}

	req2 := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+camp+"/coverage", nil)
	req2.Header.Set("X-Hackme-Report-Token", token)
	rec2 := httptest.NewRecorder()
	a.handleFuzzCampaigns(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("coverage %d: %s", rec2.Code, rec2.Body.String())
	}
	var cov map[string]any
	if err := json.Unmarshal(rec2.Body.Bytes(), &cov); err != nil {
		t.Fatal(err)
	}
	if cov["worker_edges_trusted"] != false {
		t.Fatalf("worker edges must stay untrusted: %#v", cov)
	}
	// A structural edge bucket is not a sold coverage map.
	if cov["proven"] == true && intFromAny(cov["proven_edges"]) == 0 {
		t.Fatalf("proven without edges: %#v", cov)
	}

	req3 := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+camp+"/report?format=json", nil)
	req3.Header.Set("X-Hackme-Report-Token", token)
	rec3 := httptest.NewRecorder()
	a.handleFuzzCampaigns(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("report %d: %s", rec3.Code, rec3.Body.String())
	}
	var report map[string]any
	if err := json.Unmarshal(rec3.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	sum, _ := report["security_summary"].(map[string]any)
	if intFromAny(sum["coverage_edges"]) == 99 {
		t.Fatalf("hunt report must not sell summary/worker edges: %#v", sum)
	}
	if sum["coverage_proven"] != true && intFromAny(sum["coverage_edges"]) != 0 {
		t.Fatalf("unproven hunt coverage must report 0 edges: %#v", sum)
	}
	if sum["worker_edges_trusted"] != false {
		t.Fatalf("report trusted worker edges: %#v", sum)
	}
}

func TestHuntCorpusExportDoesNotLeakOtherCampaignOrPersistDir(t *testing.T) {
	a, db := newWalletTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "admin-secret-deliverable")
	repo := t.TempDir()
	t.Setenv("HACKME_REPO_ROOT", repo)
	persist := hunt.PersistentLibFuzzerCorpusDir(repo, "jsmn")
	if err := os.MkdirAll(persist, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(persist, "foreign"), []byte("other-campaign-seed"), 0o644); err != nil {
		t.Fatal(err)
	}

	const campA = "hunt-export-a"
	const tokA = "customer-report-token-export-a"
	const campB = "hunt-export-b"
	const tokB = "customer-report-token-export-b"
	seedFuzzCampaignWithReportToken(t, a, campA, tokA)
	seedFuzzCampaignWithReportToken(t, a, campB, tokB)
	cfg := `{"upstream_target_id":"jsmn","hunt_package":"hunt_standard"}`
	for _, id := range []string{campA, campB} {
		if _, err := db.Exec(`UPDATE fuzz_campaigns SET campaign_type='hunt', status='completed', config_json=? WHERE id=?`, cfg, id); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().Unix()
	if _, err := db.Exec(
		`INSERT INTO fuzz_pool_corpus (campaign_id, input_u64, input_bytes, energy, edge_bucket, path_bucket, is_crash, first_seen_at, last_seen_at, exec_count)
		 VALUES (?, 1, ?, 1, 1, 1, 0, ?, ?, 1)`,
		campB, []byte("campaign-b-only"), now, now); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+campA+"/corpus/export", nil)
	req.Header.Set("X-Hackme-Report-Token", tokA)
	rec := httptest.NewRecorder()
	a.handleFuzzCampaigns(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("export %d: %s", rec.Code, rec.Body.String())
	}
	var corpus map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &corpus); err != nil {
		t.Fatal(err)
	}
	if intFromAny(corpus["count"]) != 0 {
		t.Fatalf("empty campaign must not inherit persist or another campaign corpus: %s", rec.Body.String())
	}

	reqB := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+campB+"/corpus/export", nil)
	reqB.Header.Set("X-Hackme-Report-Token", tokA)
	recB := httptest.NewRecorder()
	a.handleFuzzCampaigns(recB, reqB)
	if recB.Code != http.StatusUnauthorized {
		t.Fatalf("campaign A token must not export campaign B: %d %s", recB.Code, recB.Body.String())
	}
}
