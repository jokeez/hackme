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
	"testing"

	"hackme/internal/hunt"
)

func newCIHuntTestApp(t *testing.T) *app {
	t.Helper()
	a, _ := newCIDigTestApp(t)
	a.dataDir = t.TempDir()
	t.Setenv("HACKME_REPO_ROOT", hunt.RepoRoot())
	t.Setenv("HACKME_HUNT_ISOLATE_STRICT", "0")
	t.Setenv("HACKME_HUNT_BUILD_SANDBOX", "0")
	return a
}

func ciHuntPost(t *testing.T, a *app, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	buf, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/ci/hunt", bytes.NewReader(buf))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("X-Hackme-CI-Token", token)
	}
	a.rlMu.Lock()
	a.rlHits = make(map[string]rateSlot)
	a.rlBan = make(map[string]int64)
	a.rlMu.Unlock()
	rec := httptest.NewRecorder()
	a.handleCIHunt(rec, req)
	return rec
}

func freezeHuntBaseline(t *testing.T, a *app, body any) *httptest.ResponseRecorder {
	t.Helper()
	buf, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/hunt/regression/baseline", bytes.NewReader(buf))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testCIAdminTok)
	rec := httptest.NewRecorder()
	a.handleHuntRegressionBaseline(rec, req)
	return rec
}

func writeRegressPin(t *testing.T, crash bool) (pin, corpus string) {
	t.Helper()
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang required")
	}
	pin = t.TempDir()
	src := `int LLVMFuzzerTestOneInput(const unsigned char *d, unsigned long n) {
	if (n >= 5 && d[0]=='C' && d[1]=='R' && d[2]=='A' && d[3]=='S' && d[4]=='H') {
		volatile int *p = 0;
		*p = 1;
	}
	return 0;
}
`
	if !crash {
		src = `int LLVMFuzzerTestOneInput(const unsigned char *d, unsigned long n) {
	(void)d; (void)n;
	return 0;
}
`
	}
	if err := os.WriteFile(filepath.Join(pin, "fuzz_target.c"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	corpus = filepath.Join(t.TempDir(), "corpus")
	// corpus must live under the node data dir; caller relocates if needed.
	return pin, corpus
}

func TestCIHuntRouteOffWithoutToken(t *testing.T) {
	a := newCIHuntTestApp(t)
	t.Setenv("HACKME_CI_TOKEN", "")
	rec := ciHuntPost(t, a, testCIToken, map[string]any{"baseline_id": "base-1"})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
}

func TestCIHuntRejectsUnknownField(t *testing.T) {
	a := newCIHuntTestApp(t)
	rec := ciHuntPost(t, a, testCIToken, map[string]any{"baseline_id": "base-1", "harness_path": "/tmp/x"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
}

func TestCIHuntReplayGateNewAndKnownCrash(t *testing.T) {
	if !hunt.BubblewrapWorking() {
		t.Skip("CI Hunt requires a working bwrap cage")
	}
	a := newCIHuntTestApp(t)
	pin, _ := writeRegressPin(t, true)
	corpus := filepath.Join(a.dataDir, "seed-corpus")
	if err := os.Mkdir(corpus, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corpus, "clean"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corpus, "boom"), []byte("CRASH!!"), 0o644); err != nil {
		t.Fatal(err)
	}

	freeze := freezeHuntBaseline(t, a, map[string]any{
		"baseline_id":    "regress-new",
		"target_id":      "regress-demo",
		"corpus_dir":     corpus,
		"harness_source": "inventory",
		"pin_path":       pin,
		"source_rel":     "fuzz_target.c",
		"commit_sha":     "testsha",
	})
	if freeze.Code != http.StatusOK {
		t.Fatalf("freeze %d: %s", freeze.Code, freeze.Body.String())
	}

	rec := ciHuntPost(t, a, testCIToken, map[string]any{"baseline_id": "regress-new", "label": "acme/lib#7"})
	if rec.Code != http.StatusOK {
		t.Fatalf("ci hunt %d: %s", rec.Code, rec.Body.String())
	}
	var created map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if intFromAny(created["new_crashes"]) < 1 {
		t.Fatalf("expected new crash: %s", rec.Body.String())
	}
	camp := toString(created["campaign_id"])
	token := toString(created["customer_report_token"])
	gate := huntRegressGate(t, a, camp, token)
	if gate["pass"] != false {
		t.Fatalf("new crash must fail gate: %#v", gate)
	}

	// Same crash, now recorded on the baseline, must not fail the gate.
	freezeKnown := freezeHuntBaseline(t, a, map[string]any{
		"baseline_id":    "regress-known",
		"target_id":      "regress-demo",
		"corpus_dir":     corpus,
		"harness_source": "inventory",
		"pin_path":       pin,
		"source_rel":     "fuzz_target.c",
		"commit_sha":     "testsha",
		"campaign_id":    camp,
	})
	if freezeKnown.Code != http.StatusOK {
		t.Fatalf("freeze known %d: %s", freezeKnown.Code, freezeKnown.Body.String())
	}
	rec2 := ciHuntPost(t, a, testCIToken, map[string]any{"baseline_id": "regress-known", "label": "acme/lib#8"})
	if rec2.Code != http.StatusOK {
		t.Fatalf("ci hunt known %d: %s", rec2.Code, rec2.Body.String())
	}
	var known map[string]any
	if err := json.Unmarshal(rec2.Body.Bytes(), &known); err != nil {
		t.Fatal(err)
	}
	if intFromAny(known["new_crashes"]) != 0 || intFromAny(known["known_crashes"]) < 1 {
		t.Fatalf("known crash classified wrong: %s", rec2.Body.String())
	}
	gate2 := huntRegressGate(t, a, toString(known["campaign_id"]), toString(known["customer_report_token"]))
	if gate2["pass"] != true {
		t.Fatalf("known baseline crash must pass gate: %#v", gate2)
	}
	note := toString(gate2["assurance_note"])
	if note == "" || !containsAll(note, "not a proof", "frozen corpus") {
		t.Fatalf("assurance note: %q", note)
	}
}

func huntRegressGate(t *testing.T, a *app, campaignID, token string) map[string]any {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+campaignID+"/gate?max_critical=0&max_high=0", nil)
	req.Header.Set("X-Hackme-Report-Token", token)
	rec := httptest.NewRecorder()
	a.handleFuzzCampaigns(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("gate %d: %s", rec.Code, rec.Body.String())
	}
	var gate map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &gate); err != nil {
		t.Fatal(err)
	}
	return gate
}

func containsAll(s string, parts ...string) bool {
	for _, p := range parts {
		if !bytes.Contains([]byte(s), []byte(p)) {
			return false
		}
	}
	return true
}

func TestHuntRegressionBaselineRequiresAdmin(t *testing.T) {
	a := newCIHuntTestApp(t)
	req := httptest.NewRequest(http.MethodPost, "/api/hunt/regression/baseline", bytes.NewReader([]byte(`{"target_id":"x"}`)))
	rec := httptest.NewRecorder()
	a.handleHuntRegressionBaseline(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d", rec.Code)
	}
	_ = context.Background()
}

func TestHuntRegressionBaselineRejectsCIToken(t *testing.T) {
	a := newCIHuntTestApp(t)
	req := httptest.NewRequest(http.MethodPost, "/api/hunt/regression/baseline", bytes.NewReader([]byte(`{"target_id":"x"}`)))
	req.Header.Set("X-Hackme-CI-Token", testCIToken)
	req.Header.Set("Authorization", "Bearer "+testCIToken)
	rec := httptest.NewRecorder()
	a.handleHuntRegressionBaseline(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("CI token must not freeze a baseline: %d %s", rec.Code, rec.Body.String())
	}
}

func TestHuntRegressIncompleteFinishDoesNotComplete(t *testing.T) {
	a := newCIHuntTestApp(t)
	id, _, err := a.reserveHuntRegressCampaign(context.Background(), "incomplete", "ci:test", hunt.RegressionBaseline{
		ID: "base-incomplete", TargetID: "regress-demo", CorpusFiles: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	err = a.finishHuntRegressCampaign(context.Background(), id, hunt.RegressionBaseline{ID: "base-incomplete"}, hunt.RegressionResult{
		Complete: false, Replayed: 1, CorpusFiles: 2,
	})
	if err == nil {
		t.Fatal("incomplete replay must not finish the campaign")
	}
	c, err := a.getFuzzCampaign(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if c.Status == "completed" {
		t.Fatalf("incomplete replay stored completed: %+v", c)
	}
}

func TestCIHuntIncompleteReplayFailsClosed(t *testing.T) {
	a := newCIHuntTestApp(t)
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang required")
	}
	if !hunt.BubblewrapWorking() {
		t.Skip("CI Hunt requires a working bwrap cage")
	}
	pin := t.TempDir()
	src := `#include <unistd.h>
int LLVMFuzzerTestOneInput(const unsigned char *d, unsigned long n) {
	(void)d; (void)n;
	sleep(3);
	return 0;
}
`
	if err := os.WriteFile(filepath.Join(pin, "fuzz_target.c"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	corpus := filepath.Join(a.dataDir, "slow-corpus")
	if err := os.Mkdir(corpus, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		if err := os.WriteFile(filepath.Join(corpus, "seed-"+string(rune('a'+i))), []byte{byte('A' + i)}, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	freeze := freezeHuntBaseline(t, a, map[string]any{
		"baseline_id":    "regress-slow",
		"target_id":      "regress-demo",
		"corpus_dir":     corpus,
		"harness_source": "inventory",
		"pin_path":       pin,
		"source_rel":     "fuzz_target.c",
		"commit_sha":     "testsha",
	})
	if freeze.Code != http.StatusOK {
		t.Fatalf("freeze %d: %s", freeze.Code, freeze.Body.String())
	}
	t.Setenv("HACKME_HUNT_REGRESS_WALL_SEC", "15")
	rec := ciHuntPost(t, a, testCIToken, map[string]any{"baseline_id": "regress-slow", "label": "acme/lib#slow"})
	if rec.Code == http.StatusOK {
		t.Fatalf("incomplete replay must not return 200: %s", rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["ok"] != false || toString(body["code"]) != "regress_replay_incomplete" {
		t.Fatalf("incomplete replay body: %s", rec.Body.String())
	}
	camp := toString(body["campaign_id"])
	if camp == "" {
		t.Fatalf("incomplete replay omitted campaign_id: %s", rec.Body.String())
	}
	c, err := a.getFuzzCampaign(context.Background(), camp)
	if err != nil {
		t.Fatal(err)
	}
	if c.Status == "completed" {
		t.Fatalf("incomplete replay stored completed: %+v", c)
	}
	if c.Status != "failed" {
		t.Fatalf("incomplete replay status %q want failed", c.Status)
	}
}

func TestCIHuntRejectsGitAndCorpusFields(t *testing.T) {
	a := newCIHuntTestApp(t)
	for _, body := range []map[string]any{
		{"baseline_id": "base-1", "git_url": "https://example.invalid/repo.git"},
		{"baseline_id": "base-1", "corpus_dir": "/tmp/x"},
		{"baseline_id": "base-1", "pool_distributed": true},
	} {
		rec := ciHuntPost(t, a, testCIToken, body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status %d body=%v resp=%s", rec.Code, body, rec.Body.String())
		}
	}
}
