package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hackme/internal/hunt"
)

func ciHuntBaselinePost(t *testing.T, a *app, reportToken string, body any) *httptest.ResponseRecorder {
	t.Helper()
	buf, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/ci/hunt/baseline", bytes.NewReader(buf))
	req.Header.Set("Content-Type", "application/json")
	if reportToken != "" {
		req.Header.Set("X-Hackme-Report-Token", reportToken)
	}
	a.rlMu.Lock()
	a.rlHits = make(map[string]rateSlot)
	a.rlBan = make(map[string]int64)
	a.rlMu.Unlock()
	rec := httptest.NewRecorder()
	a.handleCIHuntBaseline(rec, req)
	return rec
}

func ciHuntPostAuth(t *testing.T, a *app, ciToken, reportToken string, body any) *httptest.ResponseRecorder {
	t.Helper()
	buf, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/ci/hunt", bytes.NewReader(buf))
	req.Header.Set("Content-Type", "application/json")
	if ciToken != "" {
		req.Header.Set("X-Hackme-CI-Token", ciToken)
	}
	if reportToken != "" {
		req.Header.Set("X-Hackme-Report-Token", reportToken)
	}
	a.rlMu.Lock()
	a.rlHits = make(map[string]rateSlot)
	a.rlBan = make(map[string]int64)
	a.rlMu.Unlock()
	rec := httptest.NewRecorder()
	a.handleCIHunt(rec, req)
	return rec
}

func seedCompletedHuntCorpus(t *testing.T, a *app, camp, token, cfg string, inputs ...[]byte) {
	t.Helper()
	seedFuzzCampaignWithReportToken(t, a, camp, token)
	_, err := a.db.ExecContext(context.Background(),
		`UPDATE fuzz_campaigns SET campaign_type='hunt', status='completed', config_json=?, summary_json=? WHERE id=?`,
		cfg, `{"runs_done":4}`, camp)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	for i, in := range inputs {
		if _, err := a.db.ExecContext(context.Background(),
			`INSERT INTO fuzz_pool_corpus (campaign_id, input_u64, input_bytes, energy, edge_bucket, path_bucket, is_crash, first_seen_at, last_seen_at, exec_count)
			 VALUES (?, ?, ?, 1, 1, 1, 0, ?, ?, 1)`,
			camp, i+1, in, now, now); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCIHuntBaselineRequiresPayerToken(t *testing.T) {
	a := newCIHuntTestApp(t)
	seedCompletedHuntCorpus(t, a, "hunt-base-auth", "payer-token-aaa", `{"upstream_target_id":"jsmn","hunt_package":"hunt_lite"}`, []byte("seed-a"))
	rec := ciHuntBaselinePost(t, a, "", map[string]any{"campaign_id": "hunt-base-auth"})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing token %d: %s", rec.Code, rec.Body.String())
	}
	rec = ciHuntBaselinePost(t, a, "wrong-token", map[string]any{"campaign_id": "hunt-base-auth"})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token %d: %s", rec.Code, rec.Body.String())
	}
}

func TestCIHuntBaselineRejectsUnknownAndTraversal(t *testing.T) {
	a := newCIHuntTestApp(t)
	seedCompletedHuntCorpus(t, a, "hunt-base-trav", "payer-token-bbb", `{"upstream_target_id":"jsmn","hunt_package":"hunt_lite","hunt_private_repo":true,"hunt_source":"inventory"}`, []byte("seed-b"))
	rec := ciHuntBaselinePost(t, a, "payer-token-bbb", map[string]any{
		"campaign_id": "hunt-base-trav", "corpus_dir": "/tmp/x",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("corpus_dir must be rejected: %d %s", rec.Code, rec.Body.String())
	}
	rec = ciHuntBaselinePost(t, a, "payer-token-bbb", map[string]any{
		"campaign_id": "hunt-base-trav",
		"commit":      "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"path":        "../etc",
		"source_rel":  "fuzz.c",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("path traversal must be rejected: %d %s", rec.Code, rec.Body.String())
	}
	rec = ciHuntBaselinePost(t, a, "payer-token-bbb", map[string]any{
		"campaign_id": "hunt-base-trav",
		"source_rel":  "fuzz.c",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing pin must be rejected: %d %s", rec.Code, rec.Body.String())
	}
}

func TestCIHuntBaselineHubRejectsCustomerPath(t *testing.T) {
	a := newCIHuntTestApp(t)
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "1")
	seedCompletedHuntCorpus(t, a, "hunt-base-hub", "payer-token-ccc", `{"upstream_target_id":"inv","hunt_package":"hunt_harness","hunt_private_repo":true,"hunt_source":"inventory","hunt_source_rel":"fuzz.c"}`, []byte("seed-c"))
	rec := ciHuntBaselinePost(t, a, "payer-token-ccc", map[string]any{
		"campaign_id": "hunt-base-hub",
		"commit":      "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		"path":        t.TempDir(),
		"source_rel":  "fuzz.c",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("hub path must be rejected: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "filesystem path") && !strings.Contains(rec.Body.String(), "https") {
		t.Fatalf("hub reject body: %s", rec.Body.String())
	}
}

func TestCIHuntCustomerBaselineIsolationAndNoCorpusLeak(t *testing.T) {
	a := newCIHuntTestApp(t)
	seedCompletedHuntCorpus(t, a, "hunt-base-one", "payer-token-one", `{"upstream_target_id":"jsmn","hunt_package":"hunt_lite"}`, []byte("seed-one"))
	seedCompletedHuntCorpus(t, a, "hunt-base-two", "payer-token-two", `{"upstream_target_id":"jsmn","hunt_package":"hunt_lite"}`, []byte("seed-two"))

	rec := ciHuntBaselinePost(t, a, "payer-token-one", map[string]any{
		"campaign_id": "hunt-base-one",
		"baseline_id": "cust-one",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("freeze %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, leak := range []string{"seed-one", "pin_path", "corpus_dir", "input_hex", `"corpus":`} {
		if strings.Contains(body, leak) {
			t.Fatalf("freeze leaked %q: %s", leak, body)
		}
	}

	other := ciHuntPostAuth(t, a, "", "payer-token-two", map[string]any{"baseline_id": "cust-one"})
	if other.Code != http.StatusNotFound {
		t.Fatalf("other payer must not replay: %d %s", other.Code, other.Body.String())
	}
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "1")
	ciHub := ciHuntPostAuth(t, a, testCIToken, "", map[string]any{"baseline_id": "cust-one"})
	if ciHub.Code != http.StatusNotFound {
		t.Fatalf("hub CI token must not read a customer baseline: %d %s", ciHub.Code, ciHub.Body.String())
	}

	missing := ciHuntPostAuth(t, a, "", "", map[string]any{"baseline_id": "cust-one"})
	if missing.Code != http.StatusUnauthorized {
		t.Fatalf("missing token %d: %s", missing.Code, missing.Body.String())
	}

	anonExport := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/hunt-base-one/corpus/export", nil)
	anonRec := httptest.NewRecorder()
	a.handleFuzzCampaigns(anonRec, anonExport)
	if anonRec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous corpus export %d", anonRec.Code)
	}
}

func TestCIHuntCustomerReplayRequiresPinOnPrivateBaseline(t *testing.T) {
	a := newCIHuntTestApp(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git required")
	}
	pin := t.TempDir()
	src := "int LLVMFuzzerTestOneInput(const unsigned char *d, unsigned long n) { (void)d; (void)n; return 0; }\n"
	if err := os.WriteFile(filepath.Join(pin, "fuzz.c"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = pin
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	run("init")
	run("add", "fuzz.c")
	run("commit", "-m", "seed")
	shaBytes, err := exec.Command("git", "-C", pin, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	sha := strings.TrimSpace(string(shaBytes))
	cfg, _ := json.Marshal(map[string]any{
		"upstream_target_id": "inv_priv",
		"hunt_package":       "hunt_lite",
		"hunt_private_repo":  true,
		"hunt_source":        "inventory",
		"hunt_source_rel":    "fuzz.c",
		"hunt_pin_path":      pin,
		"hunt_commit":        sha,
	})
	seedCompletedHuntCorpus(t, a, "hunt-base-priv", "payer-token-priv", string(cfg), []byte("seed-priv"))
	freeze := ciHuntBaselinePost(t, a, "payer-token-priv", map[string]any{
		"campaign_id": "hunt-base-priv",
		"baseline_id": "cust-priv",
		"commit":      sha,
		"path":        pin,
		"source_rel":  "fuzz.c",
	})
	if freeze.Code != http.StatusOK {
		t.Fatalf("private freeze %d: %s", freeze.Code, freeze.Body.String())
	}
	if strings.Contains(freeze.Body.String(), pin) {
		t.Fatalf("freeze leaked pin path: %s", freeze.Body.String())
	}
	noPin := ciHuntPostAuth(t, a, "", "payer-token-priv", map[string]any{"baseline_id": "cust-priv"})
	if noPin.Code != http.StatusBadRequest {
		t.Fatalf("missing pin %d: %s", noPin.Code, noPin.Body.String())
	}
	trav := ciHuntPostAuth(t, a, "", "payer-token-priv", map[string]any{
		"baseline_id": "cust-priv",
		"commit":      sha,
		"path":        pin + "/../" + filepath.Base(pin),
	})
	if trav.Code != http.StatusBadRequest {
		t.Fatalf("replay traversal %d: %s", trav.Code, trav.Body.String())
	}
}

func TestCIHuntUnownedCustomerFreezeNotCIReadable(t *testing.T) {
	a := newCIHuntTestApp(t)
	seedCompletedHuntCorpus(t, a, "hunt-base-orphan", "payer-token-orphan", `{"upstream_target_id":"jsmn","hunt_package":"hunt_lite"}`, []byte("seed-orphan"))
	rec := ciHuntBaselinePost(t, a, "payer-token-orphan", map[string]any{
		"campaign_id": "hunt-base-orphan",
		"baseline_id": "cust-orphan",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("freeze %d: %s", rec.Code, rec.Body.String())
	}
	ownerPath := filepath.Join(a.dataDir, "hunt-regression", "cust-orphan", "owner.json")
	if err := os.Remove(ownerPath); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "1")
	ciHub := ciHuntPostAuth(t, a, testCIToken, "", map[string]any{"baseline_id": "cust-orphan"})
	if ciHub.Code != http.StatusNotFound {
		t.Fatalf("unowned customer freeze must not be CI-token readable: %d %s", ciHub.Code, ciHub.Body.String())
	}
}

func TestCIHuntAllowlistedSmokeReplayWithoutOwner(t *testing.T) {
	a := newCIHuntTestApp(t)
	store := filepath.Join(a.dataDir, "hunt-regression", "ci-hunt-smoke-lua-pay")
	if err := os.MkdirAll(filepath.Join(store, "corpus"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store, "corpus", "seed"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	man := []byte(`{"id":"ci-hunt-smoke-lua-pay","target_id":"jsmn","harness_source":"catalog","known_buckets":[],"corpus_sha256":"00","corpus_files":1,"created_at":1,"note":"smoke"}`)
	if err := os.WriteFile(filepath.Join(store, "manifest.json"), man, 0o644); err != nil {
		t.Fatal(err)
	}
	owner, err := hunt.LoadRegressionOwner(a.dataDir, "ci-hunt-smoke-lua-pay")
	if err != nil || owner != nil {
		t.Fatalf("allowlisted smoke owner load: %v %#v", err, owner)
	}
}
