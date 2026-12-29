package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

type fakeHunt struct {
	calls     atomic.Int32
	lastBody  atomic.Value
	status    int
	complete  bool
	newCrash  bool
	pool      bool
	budget    float64
	gateFail  bool
	omitToken bool
}

func (f *fakeHunt) server(t *testing.T) *httptest.Server {
	t.Helper()
	if f.status == 0 {
		f.status = http.StatusOK
	}
	hub := &fakeHub{pulses: []string{"completed"}, gatePass: !f.gateFail && !f.newCrash, budgetRuns: 30}
	inner := hub.handler(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/ci/hunt", func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		payer := r.Header.Get("X-Hackme-Report-Token") == testReportToken
		if r.Method != http.MethodPost || (!payer && r.Header.Get("X-Hackme-CI-Token") != testCIToken) {
			http.Error(w, "ci authentication required", http.StatusUnauthorized)
			return
		}
		b, _ := io.ReadAll(r.Body)
		f.lastBody.Store(string(b))
		var raw map[string]any
		if err := json.Unmarshal(b, &raw); err != nil {
			http.Error(w, `{"error":"invalid_json"}`, http.StatusBadRequest)
			return
		}
		for k := range raw {
			switch k {
			case "baseline_id", "title", "label":
			case "commit", "git_url":
				if !payer {
					http.Error(w, `{"error":"invalid_json"}`, http.StatusBadRequest)
					return
				}
			default:
				http.Error(w, `{"error":"invalid_json"}`, http.StatusBadRequest)
				return
			}
		}
		if f.status != http.StatusOK {
			http.Error(w, `{"ok":false}`, f.status)
			return
		}
		tok := testReportToken
		if f.omitToken {
			tok = ""
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true, "campaign_id": "camp-1", "customer_report_token": tok,
			"baseline_id": raw["baseline_id"], "new_crashes": boolToInt(f.newCrash),
			"known_crashes": 0, "complete": f.complete, "pool_distributed": f.pool,
			"budget_hmc": f.budget, "replayed": 30,
			"assurance_note": huntSmokeNote,
		})
	})
	mux.HandleFunc("/api/fuzz/campaigns/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Hackme-Report-Token") == testReportToken {
			r.Header.Set("X-Hackme-Report-Token", testToken)
		}
		inner.ServeHTTP(w, r)
	})
	return httptest.NewServer(mux)
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func huntArgs(srvURL, dir string, extra ...string) []string {
	return append([]string{"-mode", modeHuntRegress, "-hackme-url", srvURL,
		"-baseline-id", "ci-hunt-smoke-lua-pay", "-gate-poll", "1ms", "-gate-timeout", "5s",
		"-label", "acme/lib@main", "-markdown-out", filepath.Join(dir, "c.md"),
		"-github-output", filepath.Join(dir, "out")}, extra...)
}

func TestHuntRegressCleanPassesAsSmoke(t *testing.T) {
	f := &fakeHunt{complete: true}
	srv := f.server(t)
	defer srv.Close()
	dir := t.TempDir()
	t.Setenv("GITHUB_EVENT_NAME", "workflow_dispatch")
	t.Setenv(ciTokenEnv, testCIToken)
	var out, errb strings.Builder
	if code := run(huntArgs(srv.URL, dir, "-title", "lua smoke"), &out, &errb); code != 0 {
		t.Fatalf("exit=%d stderr=%s", code, errb.String())
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(f.lastBody.Load().(string)), &body); err != nil {
		t.Fatal(err)
	}
	if body["baseline_id"] != "ci-hunt-smoke-lua-pay" || body["label"] != "acme/lib@main" {
		t.Fatalf("body sent: %#v", body)
	}
	for _, banned := range []string{"pool_distributed", "corpus_dir", "git_url", "harness_path", "budget_hmc"} {
		if _, ok := body[banned]; ok {
			t.Fatalf("hunt-regress must not send %s: %#v", banned, body)
		}
	}
	md, _ := os.ReadFile(filepath.Join(dir, "c.md"))
	if !strings.HasPrefix(string(md), huntMarker) {
		t.Fatalf("markdown marker:\n%s", md)
	}
	if !strings.Contains(string(md), "frozen-corpus smoke") || !strings.Contains(string(md), "not a proof") {
		t.Fatalf("CLEAN comment must say this is corpus smoke, not repo safety:\n%s", md)
	}
	outs, _ := os.ReadFile(filepath.Join(dir, "out"))
	if !strings.Contains(string(outs), "campaign-id=camp-1\n") || !strings.Contains(string(outs), "gate-pass=true\n") {
		t.Fatalf("outputs:\n%s", outs)
	}
	all := out.String() + errb.String() + string(md) + string(outs)
	for _, secret := range []string{testReportToken, testCIToken} {
		if strings.Contains(all, secret) {
			t.Fatalf("secret %q leaked", secret)
		}
	}
}

func TestHuntRegressNewCrashFails(t *testing.T) {
	f := &fakeHunt{complete: true, newCrash: true, gateFail: true}
	srv := f.server(t)
	defer srv.Close()
	dir := t.TempDir()
	t.Setenv("GITHUB_EVENT_NAME", "workflow_dispatch")
	t.Setenv(ciTokenEnv, testCIToken)
	var out, errb strings.Builder
	if code := run(huntArgs(srv.URL, dir), &out, &errb); code != 1 {
		t.Fatalf("new crash-class must fail the job: exit=%d stderr=%s", code, errb.String())
	}
	md, _ := os.ReadFile(filepath.Join(dir, "c.md"))
	if !strings.Contains(string(md), "fail") {
		t.Fatalf("markdown:\n%s", md)
	}
}

func TestHuntRegressFailClosed(t *testing.T) {
	cases := []struct {
		name   string
		event  string
		token  string
		status int
		setup  func(*fakeHunt)
		args   []string
		want   int
	}{
		{name: "missing token", event: "workflow_dispatch", token: "", want: 2},
		{name: "missing baseline", event: "workflow_dispatch", token: testCIToken, args: []string{"-baseline-id", ""}, want: 2},
		{name: "401", event: "workflow_dispatch", token: testCIToken, status: http.StatusUnauthorized, want: 1},
		{name: "404", event: "workflow_dispatch", token: testCIToken, status: http.StatusNotFound, want: 1},
		{name: "409", event: "workflow_dispatch", token: testCIToken, status: http.StatusConflict, want: 1},
		{name: "incomplete 200", event: "workflow_dispatch", token: testCIToken, setup: func(f *fakeHunt) { f.complete = false }, want: 1},
		{name: "pooled response", event: "workflow_dispatch", token: testCIToken, setup: func(f *fakeHunt) { f.complete = true; f.pool = true }, want: 1},
		{name: "plain PR", event: "pull_request", token: testCIToken, want: 2},
		{name: "fork PR", event: "pull_request", token: testCIToken, want: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeHunt{complete: true, status: tc.status}
			if tc.setup != nil {
				tc.setup(f)
			}
			srv := f.server(t)
			defer srv.Close()
			t.Setenv("GITHUB_EVENT_NAME", tc.event)
			t.Setenv(ciTokenEnv, tc.token)
			if tc.name == "fork PR" {
				t.Setenv("HFA_HEAD_REPO", "evil/lib")
				t.Setenv("HFA_BASE_REPO", "acme/lib")
				t.Setenv("HFA_PR_LABELS", `["hackme-hunt"]`)
			}
			args := huntArgs(srv.URL, t.TempDir())
			if tc.name == "fork PR" || tc.name == "plain PR" {
				args = append(args, "-publish-label", "hackme-hunt")
			}
			if len(tc.args) > 0 {
				args = append(args, tc.args...)
			}
			var out, errb strings.Builder
			code := run(args, &out, &errb)
			if code != tc.want {
				t.Fatalf("exit=%d want %d: %s", code, tc.want, errb.String())
			}
			if tc.name == "fork PR" && !strings.Contains(errb.String(), "hunt-regress never runs for PRs from forks") {
				t.Fatalf("fork refusal should name hunt-regress: %s", errb.String())
			}
			if tc.want == 2 && f.calls.Load() != 0 {
				t.Fatal("refused hunt-regress must not POST /api/ci/hunt")
			}
		})
	}
}

func TestHuntRegressSameRepoLabelAllowed(t *testing.T) {
	f := &fakeHunt{complete: true}
	srv := f.server(t)
	defer srv.Close()
	t.Setenv("GITHUB_EVENT_NAME", "pull_request")
	t.Setenv("HFA_HEAD_REPO", "acme/lib")
	t.Setenv("HFA_BASE_REPO", "acme/lib")
	t.Setenv("HFA_PR_LABELS", `["hackme-hunt"]`)
	t.Setenv(ciTokenEnv, testCIToken)
	var out, errb strings.Builder
	if code := run(huntArgs(srv.URL, t.TempDir(), "-publish-label", "hackme-hunt"), &out, &errb); code != 0 {
		t.Fatalf("labelled same-repo PR should run: exit=%d %s", code, errb.String())
	}
	if f.calls.Load() != 1 {
		t.Fatalf("calls=%d", f.calls.Load())
	}
}

func TestUnknownModeIsRejected(t *testing.T) {
	var out, errb strings.Builder
	if code := run([]string{"-mode", "hunt"}, &out, &errb); code != 2 {
		t.Fatalf("exit=%d stderr=%s", code, errb.String())
	}
}

func TestHFAEventOverridesGitHubEventName(t *testing.T) {
	f := &fakeHunt{complete: true}
	srv := f.server(t)
	defer srv.Close()
	t.Setenv("GITHUB_EVENT_NAME", "pull_request")
	t.Setenv("HFA_EVENT", "workflow_dispatch")
	t.Setenv(ciTokenEnv, testCIToken)
	var out, errb strings.Builder
	if code := run(huntArgs(srv.URL, t.TempDir()), &out, &errb); code != 0 {
		t.Fatalf("HFA_EVENT should allow the CI job to name a dispatch: exit=%d %s", code, errb.String())
	}
}

func TestHuntRegressPayerHubPin(t *testing.T) {
	f := &fakeHunt{complete: true}
	srv := f.server(t)
	defer srv.Close()
	dir := t.TempDir()
	t.Setenv("GITHUB_EVENT_NAME", "workflow_dispatch")
	t.Setenv(ciTokenEnv, "")
	t.Setenv(reportTokenEnv, testReportToken)
	commit := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	var out, errb strings.Builder
	args := huntArgs(srv.URL, dir, "-commit", commit, "-git-url", "https://github.com/example/repo.git")
	if code := run(args, &out, &errb); code != 0 {
		t.Fatalf("exit=%d stderr=%s", code, errb.String())
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(f.lastBody.Load().(string)), &body); err != nil {
		t.Fatal(err)
	}
	if body["commit"] != commit || body["git_url"] != "https://github.com/example/repo.git" {
		t.Fatalf("payer body=%#v", body)
	}
	all := out.String() + errb.String()
	if strings.Contains(all, testReportToken) {
		t.Fatal("report token leaked")
	}
}

func TestNormalizeBaselineID(t *testing.T) {
	if id, err := normalizeBaselineID(" CI-Hunt-Smoke-Lua-Pay "); err != nil || id != "ci-hunt-smoke-lua-pay" {
		t.Fatalf("got %q %v", id, err)
	}
	for _, bad := range []string{"", "../x", "has space", strings.Repeat("a", 65)} {
		if _, err := normalizeBaselineID(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}
