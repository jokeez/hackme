package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

func TestSealedCorpusExportOmitsPayload(t *testing.T) {
	a, db := newWalletTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "admin-secret-deliverable")
	const sealedCamp = "hunt-sealed-export"
	const sealedTok = "customer-report-token-sealed-export"
	const openCamp = "hunt-open-export"
	const openTok = "customer-report-token-open-export"
	seed := []byte("SEALED-SEED-BYTES")
	seedHex := hex.EncodeToString(seed)
	sum := sha256.Sum256(seed)
	seedSHA := hex.EncodeToString(sum[:])

	seedFuzzCampaignWithReportToken(t, a, sealedCamp, sealedTok)
	seedFuzzCampaignWithReportToken(t, a, openCamp, openTok)
	now := time.Now().Unix()
	for _, id := range []string{sealedCamp, openCamp} {
		cfg := `{"upstream_target_id":"jsmn","hunt_package":"hunt_standard"}`
		if id == sealedCamp {
			cfg = `{"upstream_target_id":"jsmn","hunt_package":"hunt_standard","report_seal_pub":"00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"}`
		}
		if _, err := db.Exec(`UPDATE fuzz_campaigns SET campaign_type='hunt', status='completed', config_json=? WHERE id=?`, cfg, id); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(
			`INSERT INTO fuzz_pool_corpus (campaign_id, input_u64, input_bytes, energy, edge_bucket, path_bucket, is_crash, first_seen_at, last_seen_at, exec_count)
			 VALUES (?, 1, ?, 1, 1, 1, 0, ?, ?, 1)`,
			id, seed, now, now); err != nil {
			t.Fatal(err)
		}
	}

	assertNoSeedLeak := func(t *testing.T, body string) {
		t.Helper()
		for _, leak := range []string{seedHex, seedSHA, string(seed)} {
			if strings.Contains(body, leak) {
				t.Fatalf("sealed export still contains %q: %s", leak, body)
			}
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(body), &payload); err != nil {
			t.Fatal(err)
		}
		items, _ := payload["corpus"].([]any)
		for _, raw := range items {
			item, _ := raw.(map[string]any)
			if _, ok := item["input_hex"]; ok {
				t.Fatalf("sealed export returned input_hex: %s", body)
			}
			if sha := strings.TrimSpace(toString(item["sha256"])); sha != "" {
				t.Fatalf("sealed export returned sha256: %s", body)
			}
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+sealedCamp+"/corpus/export", nil)
	req.Header.Set("X-Hackme-Report-Token", sealedTok)
	rec := httptest.NewRecorder()
	a.handleFuzzCampaigns(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("sealed export %d: %s", rec.Code, rec.Body.String())
	}
	assertNoSeedLeak(t, rec.Body.String())
	var sealed map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &sealed); err != nil {
		t.Fatal(err)
	}
	if intFromAny(sealed["count"]) != 1 {
		t.Fatalf("sealed export must keep the unique count: %s", rec.Body.String())
	}
	if sealed["withheld"] != true {
		t.Fatalf("sealed export must mark withheld: %s", rec.Body.String())
	}

	// Coordinator serves the bytes; the handler itself must withhold.
	direct := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+sealedCamp+"/corpus/export", nil)
	directRec := httptest.NewRecorder()
	a.handleFuzzCampaignCorpusExport(directRec, direct, sealedCamp)
	if directRec.Code != http.StatusOK {
		t.Fatalf("sealed coordinator export %d: %s", directRec.Code, directRec.Body.String())
	}
	assertNoSeedLeak(t, directRec.Body.String())

	covReq := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+sealedCamp+"/coverage", nil)
	covReq.Header.Set("X-Hackme-Report-Token", sealedTok)
	covRec := httptest.NewRecorder()
	a.handleFuzzCampaigns(covRec, covReq)
	if covRec.Code != http.StatusOK {
		t.Fatalf("sealed coverage %d: %s", covRec.Code, covRec.Body.String())
	}
	for _, leak := range []string{"input_hex", seedHex, seedSHA, string(seed)} {
		if strings.Contains(covRec.Body.String(), leak) {
			t.Fatalf("sealed coverage still contains %q: %s", leak, covRec.Body.String())
		}
	}

	openReq := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+openCamp+"/corpus/export", nil)
	openReq.Header.Set("X-Hackme-Report-Token", openTok)
	openRec := httptest.NewRecorder()
	a.handleFuzzCampaigns(openRec, openReq)
	if openRec.Code != http.StatusOK {
		t.Fatalf("unsealed export %d: %s", openRec.Code, openRec.Body.String())
	}
	var open map[string]any
	if err := json.Unmarshal(openRec.Body.Bytes(), &open); err != nil {
		t.Fatal(err)
	}
	items, _ := open["corpus"].([]any)
	if len(items) != 1 {
		t.Fatalf("unsealed export must return the owning corpus: %s", openRec.Body.String())
	}
	item, _ := items[0].(map[string]any)
	if toString(item["input_hex"]) != seedHex || toString(item["sha256"]) != seedSHA {
		t.Fatalf("unsealed export omitted bytes for the owning token: %s", openRec.Body.String())
	}
}

func asMintingHubDeliverable(t *testing.T) {
	t.Helper()
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "1")
	t.Setenv("HACKME_ORDERS_PREPAID_HUB_SECRET", "deliverable-prepaid-hub-secret")
	t.Setenv("HACKME_ORDERS_HUB_URL", "")
	t.Setenv("HACKME_POOL_HUB_URL", "")
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", "")
	t.Setenv("HACKME_PUBLIC_AUTHORITY_BASE", "")
}

func TestHuntCorpusExportPoolCampaignUsesCoordinatorSeeds(t *testing.T) {
	a, db := newWalletTestApp(t)
	asMintingHubDeliverable(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "hub-admin-deliverable")
	t.Setenv("HACKME_COORDINATOR_ADMIN_TOKEN", "coord-admin-deliverable")
	t.Setenv("HACKME_POOL_COORDINATOR_ADMIN_TOKEN", "")
	t.Setenv("HACKME_POOL_COORDINATOR_TOKEN", "worker-only")

	const camp = "hunt-pool-export"
	const token = "customer-report-token-pool-export"
	const seed = "coordinator-only-seed"
	seedHex := hex.EncodeToString([]byte(seed))
	sum := sha256.Sum256([]byte(seed))
	seedSHA := hex.EncodeToString(sum[:])

	var sawAdmin, sawCustomerAdmin, sawReport bool
	coord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Hackme-Admin-Token") == "coord-admin-deliverable" {
			sawAdmin = true
		}
		if r.Header.Get("X-Hackme-Admin-Token") == "hub-admin-deliverable" {
			sawCustomerAdmin = true
		}
		if r.Header.Get("X-Hackme-Report-Token") != "" {
			sawReport = true
		}
		if r.URL.Query().Get("id") != camp {
			http.Error(w, "wrong campaign", http.StatusNotFound)
			return
		}
		switch r.URL.Path {
		case "/api/fuzz/pool/campaigns/corpus":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "campaign_id": camp, "truncated": false,
				"corpus": []map[string]any{{
					"sha256": seedSHA, "size": len(seed), "crash": false, "input_hex": seedHex,
				}},
			})
		case "/api/fuzz/pool/campaigns/coverage":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "campaign_id": camp, "proven": false, "proven_edges": 0,
				"worker_edges_trusted": false, "note": "unproven",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(coord.Close)
	t.Setenv("HACKME_POOL_COORDINATOR_URL", coord.URL)

	seedFuzzCampaignWithReportToken(t, a, camp, token)
	if _, err := db.Exec(`UPDATE fuzz_campaigns SET campaign_type='hunt', status='completed', config_json=?, summary_json=? WHERE id=?`,
		`{"upstream_target_id":"no-such-target","hunt_package":"hunt_standard","pool_distributed":true,"hub_pool":true}`,
		`{"runs_done":4,"new_edges":99}`, camp); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if _, err := db.Exec(
		`INSERT INTO fuzz_coverage_seen (campaign_id, kind, bucket, first_seen_at) VALUES (?, 'proven_edge', 42, ?)`,
		camp, now); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+camp+"/corpus/export", nil)
	req.Header.Set("X-Hackme-Report-Token", token)
	req.Header.Set("X-Hackme-Admin-Token", "hub-admin-deliverable")
	rec := httptest.NewRecorder()
	a.handleFuzzCampaigns(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("pool export %d: %s", rec.Code, rec.Body.String())
	}
	var corpus map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &corpus); err != nil {
		t.Fatal(err)
	}
	items, _ := corpus["corpus"].([]any)
	if len(items) != 1 {
		t.Fatalf("hub pool export missed coordinator seeds: %s", rec.Body.String())
	}
	item, _ := items[0].(map[string]any)
	if toString(item["input_hex"]) != seedHex {
		t.Fatalf("hub pool export returned %s", rec.Body.String())
	}
	if !sawAdmin || sawCustomerAdmin || sawReport {
		t.Fatalf("coordinator auth sawAdmin=%v customerAdmin=%v report=%v", sawAdmin, sawCustomerAdmin, sawReport)
	}

	covReq := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+camp+"/coverage", nil)
	covReq.Header.Set("X-Hackme-Report-Token", token)
	covRec := httptest.NewRecorder()
	a.handleFuzzCampaigns(covRec, covReq)
	if covRec.Code != http.StatusOK {
		t.Fatalf("pool coverage %d: %s", covRec.Code, covRec.Body.String())
	}
	var cov map[string]any
	if err := json.Unmarshal(covRec.Body.Bytes(), &cov); err != nil {
		t.Fatal(err)
	}
	if cov["worker_edges_trusted"] != false {
		t.Fatalf("worker edges trusted: %#v", cov)
	}
	if cov["proven"] == true {
		t.Fatalf("coverage trusted stored worker/proven_edge counts: %#v", cov)
	}
}

func TestHuntPoolCoverageReturnsCoordinatorUnprovenSeedsChecked(t *testing.T) {
	a, db := newWalletTestApp(t)
	asMintingHubDeliverable(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "hub-admin-deliverable")
	t.Setenv("HACKME_COORDINATOR_ADMIN_TOKEN", "coord-admin-deliverable")
	t.Setenv("HACKME_POOL_COORDINATOR_ADMIN_TOKEN", "")
	t.Setenv("HACKME_POOL_COORDINATOR_TOKEN", "worker-only")

	const camp = "hunt-pool-unproven-coverage"
	const token = "customer-report-token-pool-unproven"
	const seed = "coordinator-unproven-seed"
	seedHex := hex.EncodeToString([]byte(seed))
	sum := sha256.Sum256([]byte(seed))
	seedSHA := hex.EncodeToString(sum[:])
	const honesty = "Coverage is unproven. Worker edges_touched is not a customer coverage map. The coordinator must re-run afl-showmap before this campaign can sell a coverage deliverable."

	coord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Hackme-Admin-Token") != "coord-admin-deliverable" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.URL.Query().Get("id") != camp {
			http.Error(w, "wrong campaign", http.StatusNotFound)
			return
		}
		switch r.URL.Path {
		case "/api/fuzz/pool/campaigns/corpus":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "campaign_id": camp, "truncated": false,
				"corpus": []map[string]any{{
					"sha256": seedSHA, "size": len(seed), "crash": false, "input_hex": seedHex,
				}},
			})
		case "/api/fuzz/pool/campaigns/coverage":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "campaign_id": camp, "proven": false, "proven_edges": 0,
				"seeds_checked": 32, "seeds_with_signal": 32,
				"worker_edges_trusted": false, "note": honesty,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(coord.Close)
	t.Setenv("HACKME_POOL_COORDINATOR_URL", coord.URL)

	seedFuzzCampaignWithReportToken(t, a, camp, token)
	if _, err := db.Exec(`UPDATE fuzz_campaigns SET campaign_type='hunt', status='completed', config_json=? WHERE id=?`,
		`{"upstream_target_id":"no-such-target","hunt_package":"hunt_standard","pool_distributed":true,"hub_pool":true}`,
		camp); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if _, err := db.Exec(
		`INSERT INTO fuzz_coverage_seen (campaign_id, kind, bucket, first_seen_at) VALUES (?, 'proven_edge', 42, ?)`,
		camp, now); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+camp+"/coverage", nil)
	req.Header.Set("X-Hackme-Report-Token", token)
	rec := httptest.NewRecorder()
	a.handleFuzzCampaigns(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("coverage %d: %s", rec.Code, rec.Body.String())
	}
	var cov map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &cov); err != nil {
		t.Fatal(err)
	}
	if cov["proven"] == true || cov["worker_edges_trusted"] != false {
		t.Fatalf("unproven coordinator re-check sold as proven: %#v", cov)
	}
	if intFromAny(cov["seeds_checked"]) != 32 {
		t.Fatalf("hub dropped coordinator seeds_checked: %#v", cov)
	}
	if intFromAny(cov["seeds_with_signal"]) != 32 {
		t.Fatalf("hub dropped coordinator seeds_with_signal: %#v", cov)
	}
	if toString(cov["note"]) != honesty {
		t.Fatalf("hub dropped coordinator honesty note: %#v", cov)
	}
	if intFromAny(cov["proven_edges"]) != 0 {
		t.Fatalf("unproven coverage sold edges: %#v", cov)
	}
}

func TestHuntPoolCoverageRejectsCoordinatorWorkerEdges(t *testing.T) {
	a, db := newWalletTestApp(t)
	asMintingHubDeliverable(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "hub-admin-deliverable")
	t.Setenv("HACKME_COORDINATOR_ADMIN_TOKEN", "coord-admin-deliverable")
	t.Setenv("HACKME_POOL_COORDINATOR_ADMIN_TOKEN", "")
	t.Setenv("HACKME_POOL_COORDINATOR_TOKEN", "worker-only")

	const camp = "hunt-pool-worker-edges"
	const token = "customer-report-token-pool-worker-edges"
	const seed = "worker-edge-seed"
	seedHex := hex.EncodeToString([]byte(seed))
	sum := sha256.Sum256([]byte(seed))
	seedSHA := hex.EncodeToString(sum[:])

	coord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("id") != camp {
			http.Error(w, "wrong campaign", http.StatusNotFound)
			return
		}
		switch r.URL.Path {
		case "/api/fuzz/pool/campaigns/corpus":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "campaign_id": camp, "truncated": false,
				"corpus": []map[string]any{{
					"sha256": seedSHA, "size": len(seed), "crash": false, "input_hex": seedHex,
				}},
			})
		case "/api/fuzz/pool/campaigns/coverage":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "campaign_id": camp, "proven": true, "proven_edges": 99,
				"seeds_checked": 1, "bitmap_sha256": "abcd",
				"worker_edges_trusted": true, "note": "worker map",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(coord.Close)
	t.Setenv("HACKME_POOL_COORDINATOR_URL", coord.URL)

	seedFuzzCampaignWithReportToken(t, a, camp, token)
	if _, err := db.Exec(`UPDATE fuzz_campaigns SET campaign_type='hunt', status='completed', config_json=? WHERE id=?`,
		`{"upstream_target_id":"no-such-target","pool_distributed":true,"hub_pool":true}`,
		camp); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+camp+"/coverage", nil)
	req.Header.Set("X-Hackme-Report-Token", token)
	rec := httptest.NewRecorder()
	a.handleFuzzCampaigns(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("coverage %d: %s", rec.Code, rec.Body.String())
	}
	var cov map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &cov); err != nil {
		t.Fatal(err)
	}
	if cov["proven"] == true || intFromAny(cov["proven_edges"]) == 99 || cov["worker_edges_trusted"] != false {
		t.Fatalf("worker edges proved customer coverage: %#v", cov)
	}
}

func TestHuntCorpusExportPoolCampaignIsolationAndSeal(t *testing.T) {
	a, db := newWalletTestApp(t)
	asMintingHubDeliverable(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "hub-admin-deliverable")
	t.Setenv("HACKME_COORDINATOR_ADMIN_TOKEN", "coord-admin-deliverable")
	t.Setenv("HACKME_POOL_COORDINATOR_ADMIN_TOKEN", "")
	t.Setenv("HACKME_POOL_COORDINATOR_TOKEN", "worker-only")

	const campA = "hunt-pool-a"
	const tokA = "customer-report-token-pool-a"
	const campB = "hunt-pool-b"
	const tokB = "customer-report-token-pool-b"
	seedA := []byte("pool-seed-a")
	seedB := []byte("pool-seed-b")
	hexA := hex.EncodeToString(seedA)
	hexB := hex.EncodeToString(seedB)
	sumA := sha256.Sum256(seedA)
	sumB := sha256.Sum256(seedB)

	coord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Hackme-Admin-Token") != "coord-admin-deliverable" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		id := r.URL.Query().Get("id")
		var seed []byte
		var sha string
		switch id {
		case campA:
			seed, sha = seedA, hex.EncodeToString(sumA[:])
		case campB:
			seed, sha = seedB, hex.EncodeToString(sumB[:])
		default:
			http.NotFound(w, r)
			return
		}
		switch r.URL.Path {
		case "/api/fuzz/pool/campaigns/corpus":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "campaign_id": id, "truncated": false,
				"corpus": []map[string]any{{
					"sha256": sha, "size": len(seed), "input_hex": hex.EncodeToString(seed),
				}},
			})
		case "/api/fuzz/pool/campaigns/coverage":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "campaign_id": id, "proven": false, "worker_edges_trusted": false,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(coord.Close)
	t.Setenv("HACKME_POOL_COORDINATOR_URL", coord.URL)

	seedFuzzCampaignWithReportToken(t, a, campA, tokA)
	seedFuzzCampaignWithReportToken(t, a, campB, tokB)
	cfgA := `{"upstream_target_id":"no-such-target","pool_distributed":true,"hub_pool":true,"report_seal_pub":"00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"}`
	cfgB := `{"upstream_target_id":"no-such-target","pool_distributed":true,"hub_pool":true}`
	if _, err := db.Exec(`UPDATE fuzz_campaigns SET campaign_type='hunt', status='completed', config_json=? WHERE id=?`, cfgA, campA); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE fuzz_campaigns SET campaign_type='hunt', status='completed', config_json=? WHERE id=?`, cfgB, campB); err != nil {
		t.Fatal(err)
	}

	reqB := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+campB+"/corpus/export", nil)
	reqB.Header.Set("X-Hackme-Report-Token", tokA)
	recB := httptest.NewRecorder()
	a.handleFuzzCampaigns(recB, reqB)
	if recB.Code != http.StatusUnauthorized {
		t.Fatalf("campaign A token exported B: %d %s", recB.Code, recB.Body.String())
	}

	reqA := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+campA+"/corpus/export", nil)
	reqA.Header.Set("X-Hackme-Report-Token", tokA)
	recA := httptest.NewRecorder()
	a.handleFuzzCampaigns(recA, reqA)
	if recA.Code != http.StatusOK {
		t.Fatalf("sealed pool export %d: %s", recA.Code, recA.Body.String())
	}
	bodyA := recA.Body.String()
	for _, leak := range []string{hexA, hex.EncodeToString(sumA[:]), string(seedA), hexB, string(seedB)} {
		if strings.Contains(bodyA, leak) {
			t.Fatalf("sealed pool export leaked %q: %s", leak, bodyA)
		}
	}
	var sealed map[string]any
	if err := json.Unmarshal(recA.Body.Bytes(), &sealed); err != nil {
		t.Fatal(err)
	}
	if sealed["withheld"] != true || intFromAny(sealed["count"]) != 1 {
		t.Fatalf("sealed pool export: %s", bodyA)
	}

	openReq := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+campB+"/corpus/export", nil)
	openReq.Header.Set("X-Hackme-Report-Token", tokB)
	openRec := httptest.NewRecorder()
	a.handleFuzzCampaigns(openRec, openReq)
	if openRec.Code != http.StatusOK {
		t.Fatalf("open pool export %d: %s", openRec.Code, openRec.Body.String())
	}
	if strings.Contains(openRec.Body.String(), hexA) || !strings.Contains(openRec.Body.String(), hexB) {
		t.Fatalf("campaign B export mixed seeds: %s", openRec.Body.String())
	}
}

func TestHuntCorpusExportRejectsCoordinatorObjectMarker(t *testing.T) {
	a, db := newWalletTestApp(t)
	asMintingHubDeliverable(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "hub-admin-deliverable")
	t.Setenv("HACKME_COORDINATOR_ADMIN_TOKEN", "coord-admin-deliverable")
	t.Setenv("HACKME_POOL_COORDINATOR_ADMIN_TOKEN", "")
	t.Setenv("HACKME_POOL_COORDINATOR_TOKEN", "worker-only")
	const camp = "hunt-pool-marker"
	const token = "customer-report-token-pool-marker"
	marker := "@obj:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	coord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true, "campaign_id": camp,
			"corpus": []map[string]any{{
				"sha256": "", "size": len(marker), "input_hex": hex.EncodeToString([]byte(marker)),
			}},
		})
	}))
	t.Cleanup(coord.Close)
	t.Setenv("HACKME_POOL_COORDINATOR_URL", coord.URL)
	seedFuzzCampaignWithReportToken(t, a, camp, token)
	if _, err := db.Exec(`UPDATE fuzz_campaigns SET campaign_type='hunt', status='completed', config_json=? WHERE id=?`,
		`{"pool_distributed":true,"hub_pool":true}`, camp); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+camp+"/corpus/export", nil)
	req.Header.Set("X-Hackme-Report-Token", token)
	rec := httptest.NewRecorder()
	a.handleFuzzCampaigns(rec, req)
	if rec.Code == http.StatusOK {
		t.Fatalf("marker export succeeded: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), marker) || strings.Contains(rec.Body.String(), hex.EncodeToString([]byte(marker))) {
		t.Fatalf("marker leaked to customer: %s", rec.Body.String())
	}
}

func TestHuntCorpusExportLocalCampaignIgnoresCoordinator(t *testing.T) {
	a, db := newWalletTestApp(t)
	asMintingHubDeliverable(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "hub-admin-deliverable")
	t.Setenv("HACKME_COORDINATOR_ADMIN_TOKEN", "coord-admin-deliverable")
	t.Setenv("HACKME_POOL_COORDINATOR_ADMIN_TOKEN", "")
	t.Setenv("HACKME_POOL_COORDINATOR_TOKEN", "worker-only")
	coord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("local campaign contacted coordinator: %s", r.URL.Path)
		http.Error(w, "no", http.StatusInternalServerError)
	}))
	t.Cleanup(coord.Close)
	t.Setenv("HACKME_POOL_COORDINATOR_URL", coord.URL)

	const camp = "hunt-local-export"
	const token = "customer-report-token-local-export"
	seedFuzzCampaignWithReportToken(t, a, camp, token)
	if _, err := db.Exec(`UPDATE fuzz_campaigns SET campaign_type='hunt', status='completed', config_json=? WHERE id=?`,
		`{"upstream_target_id":"jsmn","hunt_package":"hunt_standard"}`, camp); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if _, err := db.Exec(
		`INSERT INTO fuzz_pool_corpus (campaign_id, input_u64, input_bytes, energy, edge_bucket, path_bucket, is_crash, first_seen_at, last_seen_at, exec_count)
		 VALUES (?, 1, ?, 1, 1, 1, 0, ?, ?, 1)`,
		camp, []byte("local-only-seed"), now, now); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+camp+"/corpus/export", nil)
	req.Header.Set("X-Hackme-Report-Token", token)
	rec := httptest.NewRecorder()
	a.handleFuzzCampaigns(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("local export %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), hex.EncodeToString([]byte("local-only-seed"))) {
		t.Fatalf("local export missed local seed: %s", rec.Body.String())
	}
}

func isolateHuntAdminCoordinatorEnv(t *testing.T) {
	t.Helper()
	t.Setenv("HACKME_COORDINATOR_URL", "")
	t.Setenv("HACKME_POOL_SYNC_PREFER_DIRECT", "")
	t.Setenv("HACKME_POOL_DIRECT", "")
	t.Setenv("HACKME_DESKTOP_GPU_POOL", "")
	t.Setenv("HACKME_POOL_DIRECT_URL", "")
	t.Setenv("HACKME_POOL_SYNC_PREFER_LOOPBACK", "1")
}

func TestHuntCorpusExportCoordinatorURLPrefersLoopbackOverNginx(t *testing.T) {
	a, db := newWalletTestApp(t)
	asMintingHubDeliverable(t)
	isolateHuntAdminCoordinatorEnv(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "hub-admin-deliverable")
	t.Setenv("HACKME_COORDINATOR_ADMIN_TOKEN", "coord-admin-deliverable")
	t.Setenv("HACKME_POOL_COORDINATOR_ADMIN_TOKEN", "")
	t.Setenv("HACKME_POOL_COORDINATOR_TOKEN", "worker-only")

	const camp = "hunt-pool-loopback-export"
	const token = "customer-report-token-loopback-export"
	const seed = "loopback-admin-seed"
	seedHex := hex.EncodeToString([]byte(seed))
	sum := sha256.Sum256([]byte(seed))
	seedSHA := hex.EncodeToString(sum[:])

	var sawAdmin, sawCustomerAdmin, sawReport bool
	coord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
			return
		}
		if r.Header.Get("X-Hackme-Admin-Token") == "coord-admin-deliverable" {
			sawAdmin = true
		}
		if r.Header.Get("X-Hackme-Admin-Token") == "hub-admin-deliverable" {
			sawCustomerAdmin = true
		}
		if r.Header.Get("X-Hackme-Report-Token") != "" {
			sawReport = true
		}
		if r.URL.Query().Get("id") != camp {
			http.Error(w, "wrong campaign", http.StatusNotFound)
			return
		}
		switch r.URL.Path {
		case "/api/fuzz/pool/campaigns/corpus":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "campaign_id": camp, "truncated": false,
				"corpus": []map[string]any{{
					"sha256": seedSHA, "size": len(seed), "crash": false, "input_hex": seedHex,
				}},
			})
		case "/api/fuzz/pool/campaigns/coverage":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "campaign_id": camp, "proven": false, "proven_edges": 0,
				"worker_edges_trusted": false, "note": "unproven",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(coord.Close)

	// Live hub COORDINATOR_URL is the nginx miner front. Loopback health is the
	// admin coordinator. Fetch must not send the admin token to :18083.
	t.Setenv("HACKME_POOL_COORDINATOR_URL", "http://127.0.0.1:18083")
	t.Setenv("HACKME_POOL_SYNC_LOOPBACK_URL", coord.URL)

	if got := coordinatorHuntAdminURL(); got != strings.TrimRight(coord.URL, "/") {
		t.Fatalf("admin coordinator URL = %q, want loopback test coordinator", got)
	}
	if !coordinatorHuntAdminURLAllowed(coord.URL) {
		t.Fatal("loopback admin coordinator must be allowed")
	}
	if coordinatorHuntAdminURLAllowed("http://127.0.0.1:18083") {
		t.Fatal("nginx :18083 must not receive the coordinator admin token")
	}

	seedFuzzCampaignWithReportToken(t, a, camp, token)
	if _, err := db.Exec(`UPDATE fuzz_campaigns SET campaign_type='hunt', status='completed', config_json=? WHERE id=?`,
		`{"upstream_target_id":"no-such-target","hunt_package":"hunt_standard","pool_distributed":true,"hub_pool":true}`,
		camp); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+camp+"/corpus/export", nil)
	req.Header.Set("X-Hackme-Report-Token", token)
	req.Header.Set("X-Hackme-Admin-Token", "hub-admin-deliverable")
	rec := httptest.NewRecorder()
	a.handleFuzzCampaigns(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("pool export via nginx front %d: %s", rec.Code, rec.Body.String())
	}
	var corpus map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &corpus); err != nil {
		t.Fatal(err)
	}
	items, _ := corpus["corpus"].([]any)
	if len(items) != 1 {
		t.Fatalf("hub pool export missed loopback coordinator seeds: %s", rec.Body.String())
	}
	item, _ := items[0].(map[string]any)
	if toString(item["input_hex"]) != seedHex {
		t.Fatalf("hub pool export returned %s", rec.Body.String())
	}
	if !sawAdmin || sawCustomerAdmin || sawReport {
		t.Fatalf("coordinator auth sawAdmin=%v customerAdmin=%v report=%v", sawAdmin, sawCustomerAdmin, sawReport)
	}

	covReq := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+camp+"/coverage", nil)
	covReq.Header.Set("X-Hackme-Report-Token", token)
	covRec := httptest.NewRecorder()
	a.handleFuzzCampaigns(covRec, covReq)
	if covRec.Code != http.StatusOK {
		t.Fatalf("pool coverage via nginx front %d: %s", covRec.Code, covRec.Body.String())
	}
}

func TestCoordinatorURLHuntAdminFetchRefusesProxyAndRemoteMintingHub(t *testing.T) {
	asMintingHubDeliverable(t)
	isolateHuntAdminCoordinatorEnv(t)

	t.Setenv("HACKME_POOL_COORDINATOR_URL", "http://127.0.0.1:18083")
	t.Setenv("HACKME_POOL_SYNC_PREFER_LOOPBACK", "0")
	t.Setenv("HACKME_POOL_SYNC_LOOPBACK_URL", "http://127.0.0.1:9")
	if got := coordinatorHuntAdminURL(); got != "http://127.0.0.1:18083" {
		t.Fatalf("resolver with loopback prefer off = %q", got)
	}
	if coordinatorHuntAdminURLAllowed(coordinatorHuntAdminURL()) {
		t.Fatal("minting hub must refuse attaching admin token to nginx :18083")
	}

	t.Setenv("HACKME_POOL_COORDINATOR_URL", "https://hackme.tech/pool/coordinator")
	if coordinatorHuntAdminURLAllowed(coordinatorHuntAdminURL()) {
		t.Fatal("minting hub must refuse attaching admin token to the public coordinator front")
	}

	t.Setenv("HACKME_POOL_COORDINATOR_URL", "http://203.0.113.10:18081")
	if coordinatorHuntAdminURLAllowed(coordinatorHuntAdminURL()) {
		t.Fatal("minting hub must fail closed on a non-loopback admin coordinator URL")
	}

	t.Setenv("HACKME_CHAIN_MINTING_HUB", "0")
	t.Setenv("HACKME_POOL_COORDINATOR_URL", "http://203.0.113.10:18081")
	if !coordinatorHuntAdminURLAllowed(coordinatorHuntAdminURL()) {
		t.Fatal("off-hub operator coordinator URL should match existing admin pulls")
	}
}
