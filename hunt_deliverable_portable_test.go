package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hackme/internal/hunt"
)

func TestHuntPortableDeliverableAuthAndHonesty(t *testing.T) {
	a, db := newWalletTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "admin-secret-portable")
	const camp = "hunt-portable-camp"
	const token = "customer-report-token-portable"
	seed := []byte("portable-crash-input")
	sum := sha256.Sum256(seed)
	sha := hex.EncodeToString(sum[:])
	seedFuzzCampaignWithReportToken(t, a, camp, token)
	if _, err := db.Exec(`UPDATE fuzz_campaigns SET campaign_type='hunt', status='completed', config_json=?, summary_json=? WHERE id=?`,
		`{"upstream_target_id":"no-such-target","hunt_package":"hunt_standard"}`,
		`{"runs_done":4,"new_edges":99}`, camp); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if _, err := db.Exec(
		`INSERT INTO fuzz_pool_corpus (campaign_id, input_u64, input_bytes, energy, edge_bucket, path_bucket, is_crash, first_seen_at, last_seen_at, exec_count)
		 VALUES (?, 1, ?, 1, 7, 1, 1, ?, ?, 1)`,
		camp, seed, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(
		`INSERT INTO fuzz_findings (id, campaign_id, finding_type, severity, title, input_sha256, artifact_path, repro_cmd, detail_json, created_at)
		 VALUES (?, ?, 'native_crash', 'critical', 'ASAN overflow', ?, '/var/lib/hackme/artifacts/secret.bin', 'ASAN_OPTIONS=halt_on_error=1 /var/lib/hackme/harness.bin crash.bin', ?, ?)`,
		"finding-portable-1", camp, sha, `{"trap":"hunt_crash:heap-buffer-overflow pc=+0x4c3a11","stable_crash_key":"crash|heap-buffer-overflow|+0x4c3a11","input_hex":"`+hex.EncodeToString(seed)+`"}`, now); err != nil {
		t.Fatal(err)
	}

	anon := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+camp+"/deliverable", nil)
	anonRec := httptest.NewRecorder()
	a.handleFuzzCampaigns(anonRec, anon)
	if anonRec.Code != http.StatusUnauthorized {
		t.Fatalf("anon want 401 got %d %s", anonRec.Code, anonRec.Body.String())
	}

	wrong := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+camp+"/deliverable", nil)
	wrong.Header.Set("X-Hackme-Report-Token", "wrong-token")
	wrongRec := httptest.NewRecorder()
	a.handleFuzzCampaigns(wrongRec, wrong)
	if wrongRec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token want 401 got %d", wrongRec.Code)
	}

	query := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+camp+"/deliverable?report_token="+token, nil)
	queryRec := httptest.NewRecorder()
	a.handleFuzzCampaigns(queryRec, query)
	if queryRec.Code != http.StatusUnauthorized {
		t.Fatalf("query token must not authorize, got %d", queryRec.Code)
	}

	ci := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+camp+"/deliverable", nil)
	ci.Header.Set("X-Hackme-CI-Token", "ci-token-must-not-read-deliverable-0123456789")
	ciRec := httptest.NewRecorder()
	a.handleFuzzCampaigns(ciRec, ci)
	if ciRec.Code != http.StatusUnauthorized {
		t.Fatalf("CI token want 401 got %d %s", ciRec.Code, ciRec.Body.String())
	}

	orig := hunt.RecaptureCrashStackFn
	t.Cleanup(func() { hunt.RecaptureCrashStackFn = orig })
	hunt.RecaptureCrashStackFn = func(ctx context.Context, harness string, input []byte) hunt.CrashStack {
		return hunt.CrashStack{
			Captured: true,
			Frames:   []string{"#0 0x4c3a11 in parse parser.c:12"},
			Note:     "recaptured",
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+camp+"/deliverable", nil)
	req.Header.Set("X-Hackme-Report-Token", token)
	rec := httptest.NewRecorder()
	a.handleFuzzCampaigns(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("payer deliverable %d %s", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("Cache-Control=%q", cc)
	}
	body := rec.Body.String()
	for _, leak := range []string{"/var/lib/hackme", "secret.bin", "hunt_pin_path", "hunt_git_url"} {
		if strings.Contains(body, leak) {
			t.Fatalf("deliverable leaked %q: %s", leak, body)
		}
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["portable"] == true {
		t.Fatalf("unproven coverage must not sell a portable bundle: %s", body)
	}
	cov, _ := payload["coverage"].(map[string]any)
	if cov["worker_edges_trusted"] != false {
		t.Fatalf("worker edges trusted: %#v", cov)
	}
	if cov["proven"] == true && intFromAny(cov["proven_edges"]) == 99 {
		t.Fatalf("worker edges sold as coverage: %#v", cov)
	}
	if cov["proven"] == true {
		t.Fatalf("missing harness must not sell proven coverage: %#v", cov)
	}
	corpus, _ := payload["corpus"].(map[string]any)
	if corpus["minimized"] == true {
		t.Fatalf("unproven corpus must not be minimized: %#v", corpus)
	}
	if !strings.Contains(body, hex.EncodeToString(seed)) {
		t.Fatalf("payer corpus missing crash bytes: %s", body)
	}
	issues, _ := payload["issues"].([]any)
	if len(issues) != 1 {
		t.Fatalf("issues=%v", issues)
	}
	issue, _ := issues[0].(map[string]any)
	if !strings.Contains(toString(issue["repro_cmd"]), "./harness.bin") {
		t.Fatalf("repro must be portable: %#v", issue)
	}
	if strings.Contains(toString(issue["repro_cmd"]), "/var/lib") {
		t.Fatalf("repro leaked coordinator path: %#v", issue)
	}
}

func TestHuntPortableDeliverablePrivateWithholdsStackAndIsolatesToken(t *testing.T) {
	a, db := newWalletTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "admin-private-portable")
	const camp = "hunt-private-portable"
	const token = "payer-private-portable"
	seedPrivateRepoHunt(t, a, camp, token)
	now := time.Now().Unix()
	sum := sha256.Sum256([]byte("private-crash-input"))
	sha := hex.EncodeToString(sum[:])
	if _, err := db.Exec(
		`INSERT INTO fuzz_findings (id, campaign_id, finding_type, severity, title, input_sha256, artifact_path, repro_cmd, detail_json, created_at)
		 VALUES (?, ?, 'native_crash', 'critical', 'private crash', ?, '/var/lib/hackme/hunt-repos/private-customer/crash.bin', './harness', ?, ?)`,
		"finding-private-portable", camp, sha,
		`{"trap":"    #0 0x1 in secret /var/lib/hackme/hunt-repos/private-customer/secret.c:9","stable_crash_key":"crash|private"}`, now); err != nil {
		t.Fatal(err)
	}

	orig := hunt.RecaptureCrashStackFn
	t.Cleanup(func() { hunt.RecaptureCrashStackFn = orig })
	called := false
	hunt.RecaptureCrashStackFn = func(ctx context.Context, harness string, input []byte) hunt.CrashStack {
		called = true
		return hunt.CrashStack{Captured: true, Frames: []string{"#0 0x1 in secret secret.c:9"}}
	}

	req := privateHuntGET("/api/fuzz/campaigns/" + camp + "/deliverable")
	req.Header.Set("X-Hackme-Report-Token", token)
	rec := httptest.NewRecorder()
	a.handleFuzzCampaigns(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("payer private deliverable %d %s", rec.Code, rec.Body.String())
	}
	if called {
		t.Fatal("private repo must not recapture stacks")
	}
	body := rec.Body.String()
	for _, leak := range []string{"secret.c", "private-customer", "hunt-repos", "#0 0x1"} {
		if strings.Contains(body, leak) {
			t.Fatalf("private deliverable leaked %q: %s", leak, body)
		}
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	issues, _ := payload["issues"].([]any)
	if len(issues) != 1 {
		t.Fatalf("issues=%v body=%s", issues, body)
	}
	issue, _ := issues[0].(map[string]any)
	stack, _ := issue["stack"].(map[string]any)
	if stack["withheld"] != true || stack["captured"] == true {
		t.Fatalf("private stack must be withheld: %#v", stack)
	}

	other := privateHuntGET("/api/fuzz/campaigns/" + camp + "/deliverable")
	other.Header.Set("X-Hackme-Report-Token", "someone-else")
	otherRec := httptest.NewRecorder()
	a.handleFuzzCampaigns(otherRec, other)
	if otherRec.Code != http.StatusUnauthorized {
		t.Fatalf("foreign token want 401 got %d", otherRec.Code)
	}

	anon := privateHuntGET("/api/fuzz/campaigns/" + camp + "/deliverable")
	anonRec := httptest.NewRecorder()
	a.handleFuzzCampaigns(anonRec, anon)
	if anonRec.Code != http.StatusUnauthorized {
		t.Fatalf("anon private deliverable want 401 got %d", anonRec.Code)
	}
}

func TestHuntPortableDeliverableSealedWithholdsCorpus(t *testing.T) {
	a, db := newWalletTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "admin-sealed-portable")
	const camp = "hunt-sealed-portable"
	const token = "payer-sealed-portable"
	seed := []byte("SEALED-PORTABLE-SEED")
	seedFuzzCampaignWithReportToken(t, a, camp, token)
	if _, err := db.Exec(`UPDATE fuzz_campaigns SET campaign_type='hunt', status='completed', config_json=? WHERE id=?`,
		`{"upstream_target_id":"jsmn","hunt_package":"hunt_standard","report_seal_pub":"00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"}`,
		camp); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if _, err := db.Exec(
		`INSERT INTO fuzz_pool_corpus (campaign_id, input_u64, input_bytes, energy, edge_bucket, path_bucket, is_crash, first_seen_at, last_seen_at, exec_count)
		 VALUES (?, 1, ?, 1, 1, 1, 0, ?, ?, 1)`,
		camp, seed, now, now); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+camp+"/deliverable", nil)
	req.Header.Set("X-Hackme-Report-Token", token)
	rec := httptest.NewRecorder()
	a.handleFuzzCampaigns(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("sealed deliverable %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, hex.EncodeToString(seed)) || strings.Contains(body, string(seed)) {
		t.Fatalf("sealed deliverable leaked corpus: %s", body)
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["portable"] == true {
		t.Fatalf("sealed campaign must not be portable: %s", body)
	}
	corpus, _ := payload["corpus"].(map[string]any)
	if corpus["withheld"] != true {
		t.Fatalf("sealed corpus not withheld: %#v", corpus)
	}
}

func TestHuntPortableDeliverableDedupCrashClass(t *testing.T) {
	a, db := newWalletTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "admin-dedup-portable")
	const camp = "hunt-dedup-portable"
	const token = "payer-dedup-portable"
	seedA := []byte("crash-a")
	seedB := []byte("crash-b")
	shaA := hex.EncodeToString(sha256Sum(seedA))
	shaB := hex.EncodeToString(sha256Sum(seedB))
	seedFuzzCampaignWithReportToken(t, a, camp, token)
	if _, err := db.Exec(`UPDATE fuzz_campaigns SET campaign_type='hunt', status='completed', config_json=? WHERE id=?`,
		`{"upstream_target_id":"jsmn"}`, camp); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if _, err := db.Exec(
		`INSERT INTO fuzz_pool_corpus (campaign_id, input_u64, input_bytes, energy, edge_bucket, path_bucket, is_crash, first_seen_at, last_seen_at, exec_count)
		 VALUES (?, 1, ?, 1, 1, 1, 1, ?, ?, 1), (?, 2, ?, 1, 1, 1, 1, ?, ?, 1)`,
		camp, seedA, now, now, camp, seedB, now, now); err != nil {
		t.Fatal(err)
	}
	detail := `{"stable_crash_key":"crash|heap-buffer-overflow|parse","trap":"hunt_crash:heap-buffer-overflow"}`
	for i, sha := range []string{shaA, shaB} {
		if _, err := db.Exec(
			`INSERT INTO fuzz_findings (id, campaign_id, finding_type, severity, title, input_sha256, artifact_path, repro_cmd, detail_json, created_at)
			 VALUES (?, ?, 'native_crash', 'critical', 'dup', ?, '', '', ?, ?)`,
			"finding-dedup-"+itoaPrivate(i+1), camp, sha, detail, now+int64(i)); err != nil {
			t.Fatal(err)
		}
	}
	orig := hunt.RecaptureCrashStackFn
	t.Cleanup(func() { hunt.RecaptureCrashStackFn = orig })
	hunt.RecaptureCrashStackFn = func(ctx context.Context, harness string, input []byte) hunt.CrashStack {
		return hunt.CrashStack{Captured: true, Frames: []string{"#0 0x1 in parse parse.c:1"}}
	}
	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+camp+"/deliverable", nil)
	req.Header.Set("X-Hackme-Report-Token", token)
	rec := httptest.NewRecorder()
	a.handleFuzzCampaigns(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("dedup deliverable %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	dedup, _ := payload["dedup"].(map[string]any)
	if intFromAny(dedup["unique_crash_classes"]) != 1 || intFromAny(dedup["finding_count"]) != 2 {
		t.Fatalf("dedup=%#v body=%s", dedup, rec.Body.String())
	}
}

func sha256Sum(b []byte) []byte {
	sum := sha256.Sum256(b)
	return sum[:]
}
