package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hackme/internal/chain"
	"hackme/internal/fuzzescrow"
	"hackme/internal/fuzzupstream"
	"hackme/internal/hunt"
)

func TestHuntMSANReportHonestyFlags(t *testing.T) {
	a, db := newWalletTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "hunt-msan-report-admin")
	const camp = "hunt-msan-report-camp"
	const token = "hunt-msan-report-token"
	seedFuzzCampaignWithReportToken(t, a, camp, token)
	cfg := map[string]any{
		"campaign_type":          "hunt",
		"upstream_target_id":     "jsmn",
		"hunt_package":           "hunt_msan",
		"hunt_sanitizer":         "msan",
		"hunt_sanitizer_profile": "msan",
		"triage_only":            true,
		"escrow_split":           fuzzescrow.EscrowSplit5050,
	}
	cfgJSON, _ := json.Marshal(cfg)
	_, err := db.ExecContext(context.Background(),
		`UPDATE fuzz_campaigns SET campaign_type='hunt', status='completed', config_json=?, summary_json=? WHERE id=?`,
		string(cfgJSON), `{"runs_done":8,"new_edges":99}`, camp)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	insertFuzzFindingDetail(t, db, camp, "msan-find-1", "sanitizer_informational", "info",
		"Hunt MSAN use-of-uninitialized-value on jsmn", "abc123", "",
		`{"sanitizer":"msan","sanitizer_class":"msan","triage_only":true,"trap":"hunt_sanitizer:msan/use-of-uninitialized-value"}`, now)

	report, err := a.buildFuzzReport(context.Background(), camp, 50)
	if err != nil {
		t.Fatal(err)
	}
	sum, _ := report["security_summary"].(map[string]any)
	if sum == nil {
		t.Fatal("missing security_summary")
	}
	if sum["sanitizer"] != "msan" {
		t.Fatalf("sanitizer=%v", sum["sanitizer"])
	}
	if sum["triage_only"] != true {
		t.Fatalf("triage_only=%v", sum["triage_only"])
	}
	if sum["coverage_proven"] == true {
		t.Fatal("MSAN must not mark coverage_proven")
	}
	if toString(report["verdict"]) == "CVE_CANDIDATE" {
		t.Fatal("MSAN report must not claim CVE_CANDIDATE")
	}
	note := toString(sum["assurance_note"]) + toString(sum["human_summary"])
	if !strings.Contains(strings.ToLower(note), "triage") {
		t.Fatalf("report must say hits need triage: %s", note)
	}
}

func TestDefaultHuntCreateStaysASANHTTP(t *testing.T) {
	a, db := newWalletTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "hunt-admin-test")
	t.Setenv("HACKME_REPO_ROOT", a.repoRoot())
	ctx := context.Background()
	addr, _, err := a.chain.Wallet(ctx)
	if err != nil {
		t.Fatal(err)
	}
	credit := uint64(50 * chain.UnitsPerHMC)
	if _, err := db.ExecContext(ctx, `UPDATE wallet SET balance_units=?`, credit); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE accounts SET balance_units=? WHERE address=?`, credit, addr); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{
		"package":   "hunt_lite",
		"target_id": "jsmn",
		"catalog":   true,
		"title":     "Hunt default asan",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/hunt/campaigns", bytes.NewReader(body))
	req.Header.Set("X-Hackme-Admin-Token", "hunt-admin-test")
	rec := httptest.NewRecorder()
	a.handleHuntAPI(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	camp, _ := resp["campaign"].(map[string]any)
	cfg, _ := camp["config"].(map[string]any)
	if hunt.IsMSANHunt(cfg) {
		t.Fatal("default hunt_lite create must stay ASAN")
	}
	profile := strings.ToLower(toString(cfg["hunt_sanitizer_profile"]))
	if profile != "" && !strings.Contains(profile, "asan") {
		t.Fatalf("profile=%q", profile)
	}
}

func TestMSANCreateExplicitHTTPFailClosedPool(t *testing.T) {
	a, _ := newWalletTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "hunt-admin-test")
	t.Setenv("HACKME_REPO_ROOT", a.repoRoot())
	prev := hunt.EnsureMSANHarness
	hunt.EnsureMSANHarness = func(ctx context.Context, repoRoot string, tgt fuzzupstream.Target) (string, string, error) {
		return "/tmp/msan-stub.bin", "", nil
	}
	t.Cleanup(func() { hunt.EnsureMSANHarness = prev })

	body, _ := json.Marshal(map[string]any{
		"package":          "hunt_msan",
		"target_id":        "jsmn",
		"catalog":          true,
		"pool_distributed": true,
		"title":            "Hunt MSAN pool",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/hunt/campaigns", bytes.NewReader(body))
	req.Header.Set("X-Hackme-Admin-Token", "hunt-admin-test")
	rec := httptest.NewRecorder()
	a.handleHuntAPI(rec, req)
	if rec.Code == http.StatusOK {
		t.Fatalf("pool MSAN create must fail closed: %s", rec.Body.String())
	}
}

func TestHuntMSANSignalHitIsNotCrashClassHigh(t *testing.T) {
	a, db := newWalletTestApp(t)
	const camp = "hunt-msan-signal-camp"
	const token = "hunt-msan-signal-token"
	seedFuzzCampaignWithReportToken(t, a, camp, token)
	cfg := map[string]any{
		"campaign_type":          "hunt",
		"upstream_target_id":     "jsmn",
		"hunt_package":           "hunt_msan",
		"hunt_sanitizer":         "msan",
		"hunt_sanitizer_profile": "msan",
		"triage_only":            true,
	}
	cfgJSON, _ := json.Marshal(cfg)
	_, err := db.ExecContext(context.Background(),
		`UPDATE fuzz_campaigns SET campaign_type='hunt', status='completed', config_json=?, summary_json=? WHERE id=?`,
		string(cfgJSON), `{"runs_done":4}`, camp)
	if err != nil {
		t.Fatal(err)
	}
	cf := fuzzupstream.CrashFinding{
		Title:            "jsmn",
		InputHex:         hex.EncodeToString([]byte("signal-seed")),
		SanitizerClass:   "signal",
		SanitizerSubtype: "needs_triage",
		Tail:             "signal abort without MemorySanitizer banner",
	}
	if err := a.insertHuntLocalCrash(context.Background(), camp, cf, time.Now().Unix(), true); err != nil {
		t.Fatal(err)
	}
	var findingType, severity string
	if err := db.QueryRow(`SELECT finding_type, severity FROM fuzz_findings WHERE campaign_id=?`, camp).Scan(&findingType, &severity); err != nil {
		t.Fatal(err)
	}
	if findingType != "sanitizer_informational" || severity != "info" {
		t.Fatalf("MSAN signal stored as %s/%s, want sanitizer_informational/info", findingType, severity)
	}
	report, err := a.buildFuzzReport(context.Background(), camp, 20)
	if err != nil {
		t.Fatal(err)
	}
	if toString(report["verdict"]) == "fail_high" || toString(report["verdict"]) == "fail_critical" {
		t.Fatalf("MSAN-lane signal must not fail_high: %v", report["verdict"])
	}
	sum, _ := report["security_summary"].(map[string]any)
	if sum["coverage_proven"] == true {
		t.Fatal("MSAN must not mark coverage_proven")
	}
	if intFromAny(sum["high_count"]) != 0 {
		t.Fatalf("high_count=%v", sum["high_count"])
	}
}

func TestDefaultASANLocalSignalStaysCrashClassHigh(t *testing.T) {
	a, db := newWalletTestApp(t)
	const camp = "hunt-asan-signal-camp"
	const token = "hunt-asan-signal-token"
	seedFuzzCampaignWithReportToken(t, a, camp, token)
	_, err := db.ExecContext(context.Background(),
		`UPDATE fuzz_campaigns SET campaign_type='hunt', status='completed', config_json=?, summary_json=? WHERE id=?`,
		`{"upstream_target_id":"jsmn","hunt_package":"hunt_lite","hunt_sanitizer_profile":"asan+ubsan+lsan"}`,
		`{"runs_done":4}`, camp)
	if err != nil {
		t.Fatal(err)
	}
	cf := fuzzupstream.CrashFinding{
		Title:            "jsmn",
		InputHex:         hex.EncodeToString([]byte("asan-signal")),
		SanitizerClass:   "signal",
		SanitizerSubtype: "needs_triage",
		Tail:             "signal",
	}
	if err := a.insertHuntLocalCrash(context.Background(), camp, cf, time.Now().Unix(), false); err != nil {
		t.Fatal(err)
	}
	var findingType, severity string
	if err := db.QueryRow(`SELECT finding_type, severity FROM fuzz_findings WHERE campaign_id=?`, camp).Scan(&findingType, &severity); err != nil {
		t.Fatal(err)
	}
	if findingType != "crash" || severity != "high" {
		t.Fatalf("default ASAN signal stored as %s/%s, want crash/high", findingType, severity)
	}
	report, err := a.buildFuzzReport(context.Background(), camp, 20)
	if err != nil {
		t.Fatal(err)
	}
	if toString(report["verdict"]) != "fail_high" {
		t.Fatalf("ASAN signal verdict=%v", report["verdict"])
	}
}

func TestASANCoverageProofPathUnchangedOnMSANReport(t *testing.T) {
	a, db := newWalletTestApp(t)
	const camp = "hunt-asan-cov-camp"
	const token = "hunt-asan-cov-token"
	seedFuzzCampaignWithReportToken(t, a, camp, token)
	_, err := db.ExecContext(context.Background(),
		`UPDATE fuzz_campaigns SET campaign_type='hunt', status='completed', config_json=?, summary_json=? WHERE id=?`,
		`{"upstream_target_id":"jsmn","hunt_package":"hunt_standard","hunt_sanitizer_profile":"asan+ubsan+lsan"}`,
		`{"runs_done":4}`, camp)
	if err != nil {
		t.Fatal(err)
	}
	report, err := a.buildFuzzReport(context.Background(), camp, 20)
	if err != nil {
		t.Fatal(err)
	}
	sum, _ := report["security_summary"].(map[string]any)
	if sum["triage_only"] == true {
		t.Fatal("ASAN Hunt report must not be triage_only MSAN")
	}
	if sum["sanitizer"] == "msan" {
		t.Fatal("ASAN Hunt sanitizer must not be msan")
	}
}

func TestPersistHuntLocalMSANReportStoresTriageAndCompletes(t *testing.T) {
	a, db := newWalletTestApp(t)
	const camp = "hunt-msan-run-local-persist"
	const token = "hunt-msan-run-local-token"
	seedFuzzCampaignWithReportToken(t, a, camp, token)
	cfg := map[string]any{
		"campaign_type":          "hunt",
		"upstream_target_id":     "jsmn",
		"hunt_package":           "hunt_msan",
		"hunt_sanitizer":         "msan",
		"hunt_sanitizer_profile": "msan",
		"triage_only":            true,
		"coverage_proven":        false,
	}
	cfgJSON, _ := json.Marshal(cfg)
	if _, err := db.ExecContext(context.Background(),
		`UPDATE fuzz_campaigns SET campaign_type='hunt', status='running', config_json=?, summary_json=? WHERE id=?`,
		string(cfgJSON), `{}`, camp); err != nil {
		t.Fatal(err)
	}
	rep := &fuzzupstream.HuntReport{
		TargetID:   "jsmn",
		Verdict:    "MSAN_TRIAGE",
		Iterations: 59,
		Crashes: []fuzzupstream.CrashFinding{{
			Title:            "jsmn",
			InputHex:         hex.EncodeToString([]byte("msan-seed")),
			SanitizerClass:   "msan",
			SanitizerSubtype: "use-of-uninitialized-value",
			Tail:             "MemorySanitizer: use-of-uninitialized-value",
		}},
	}
	if err := a.persistHuntLocalReport(context.Background(), camp, cfg, map[string]any{}, rep); err != nil {
		t.Fatal(err)
	}
	var status, summary string
	if err := db.QueryRow(`SELECT status, summary_json FROM fuzz_campaigns WHERE id=?`, camp).Scan(&status, &summary); err != nil {
		t.Fatal(err)
	}
	if status != "completed" {
		t.Fatalf("status=%q", status)
	}
	if !strings.Contains(summary, `"verdict":"MSAN_TRIAGE"`) {
		t.Fatalf("summary=%s", summary)
	}
	var findingType, severity string
	if err := db.QueryRow(`SELECT finding_type, severity FROM fuzz_findings WHERE campaign_id=?`, camp).Scan(&findingType, &severity); err != nil {
		t.Fatal(err)
	}
	if findingType != "sanitizer_informational" || severity != "info" {
		t.Fatalf("persisted MSAN hit as %s/%s", findingType, severity)
	}
}
