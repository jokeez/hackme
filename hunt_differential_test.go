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

	"hackme/internal/hunt"
)

func newHuntDiffTestApp(t *testing.T) *app {
	t.Helper()
	a, _ := newCIDigTestApp(t)
	a.dataDir = t.TempDir()
	t.Setenv("HACKME_REPO_ROOT", hunt.RepoRoot())
	return a
}

func huntDiffPost(t *testing.T, a *app, body any, admin bool) *httptest.ResponseRecorder {
	t.Helper()
	buf, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/hunt/differential", bytes.NewReader(buf))
	req.Header.Set("Content-Type", "application/json")
	if admin {
		req.Header.Set("Authorization", "Bearer "+testCIAdminTok)
	}
	rec := httptest.NewRecorder()
	a.handleHuntDifferential(rec, req)
	return rec
}

func TestHuntDifferentialRequiresAdmin(t *testing.T) {
	a := newHuntDiffTestApp(t)
	rec := huntDiffPost(t, a, map[string]any{"left_target_id": "yajl", "right_target_id": "yajl-210"}, false)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestHuntDifferentialRejectsPoolAndPaid(t *testing.T) {
	a := newHuntDiffTestApp(t)
	rec := huntDiffPost(t, a, map[string]any{
		"left_target_id": "yajl", "right_target_id": "yajl-210", "pool_distributed": true,
	}, true)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("pool status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = huntDiffPost(t, a, map[string]any{
		"left_target_id": "yajl", "right_target_id": "yajl-210", "budget_hmc": 20,
	}, true)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("paid status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestHuntDifferentialIgnoresWorkerReport(t *testing.T) {
	a := newHuntDiffTestApp(t)
	prevReplay := hunt.DiffReplayInput
	prevEnsure := hunt.DiffEnsureCatalogHarness
	t.Cleanup(func() {
		hunt.DiffReplayInput = prevReplay
		hunt.DiffEnsureCatalogHarness = prevEnsure
	})
	hunt.DiffEnsureCatalogHarness = func(ctx context.Context, repoRoot, targetID string) (string, error) {
		return "/tmp/hunt-diff-" + targetID + ".bin", nil
	}
	hunt.DiffReplayInput = func(ctx context.Context, harness string, input []byte) (hunt.DiffSideObs, error) {
		if harness == "/tmp/hunt-diff-yajl-210.bin" {
			return hunt.DiffSideObs{Crash: true, Bucket: "crash|asan|heap-buffer-overflow", SanitizerClass: "asan"}, nil
		}
		return hunt.DiffSideObs{}, nil
	}
	rec := huntDiffPost(t, a, map[string]any{
		"family":          "yajl_stdin",
		"left_target_id":  "yajl",
		"right_target_id": "yajl-210",
		"inputs_hex":      []string{"7b7d"},
		"worker_report": map[string]any{
			"verdict":  "no_divergence_on_inputs",
			"complete": true,
		},
	}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["verdict"] != "divergence" {
		t.Fatalf("worker match claim hid coordinator divergence: %v", out)
	}
	if ignored, _ := out["worker_report_ignored"].(bool); !ignored {
		t.Fatalf("worker report was not marked ignored: %v", out)
	}
	if out["budget_hmc"] != float64(0) || out["pool_distributed"] != false {
		t.Fatalf("differential must stay unpaid and local: %v", out)
	}
}

func TestHuntDifferentialTimeoutFailClosed(t *testing.T) {
	a := newHuntDiffTestApp(t)
	prevReplay := hunt.DiffReplayInput
	prevEnsure := hunt.DiffEnsureCatalogHarness
	t.Cleanup(func() {
		hunt.DiffReplayInput = prevReplay
		hunt.DiffEnsureCatalogHarness = prevEnsure
	})
	hunt.DiffEnsureCatalogHarness = func(ctx context.Context, repoRoot, targetID string) (string, error) {
		return "/tmp/hunt-diff-" + targetID + ".bin", nil
	}
	hunt.DiffReplayInput = func(ctx context.Context, harness string, input []byte) (hunt.DiffSideObs, error) {
		return hunt.DiffSideObs{}, context.DeadlineExceeded
	}
	rec := huntDiffPost(t, a, map[string]any{
		"left_target_id": "yajl", "right_target_id": "yajl-210",
		"inputs_hex": []string{"7b7d"},
	}, true)
	if rec.Code != http.StatusConflict {
		t.Fatalf("timeout must fail closed, status=%d body=%s", rec.Code, rec.Body.String())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte(`"verdict":"no_divergence_on_inputs"`)) {
		t.Fatalf("timeout sold as match: %s", rec.Body.String())
	}
}

func TestHuntDifferentialRejectsInputOverflow(t *testing.T) {
	a := newHuntDiffTestApp(t)
	prevEnsure := hunt.DiffEnsureCatalogHarness
	t.Cleanup(func() { hunt.DiffEnsureCatalogHarness = prevEnsure })
	hunt.DiffEnsureCatalogHarness = func(ctx context.Context, repoRoot, targetID string) (string, error) {
		return "/tmp/hunt-diff-" + targetID + ".bin", nil
	}
	hexes := make([]string, 0, 33)
	for i := 0; i < 33; i++ {
		hexes = append(hexes, hex.EncodeToString([]byte{byte(i + 1)}))
	}
	rec := huntDiffPost(t, a, map[string]any{
		"left_target_id": "yajl", "right_target_id": "yajl-210",
		"inputs_hex": hexes,
	}, true)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("overflow status=%d body=%s", rec.Code, rec.Body.String())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte(`"verdict":"no_divergence_on_inputs"`)) {
		t.Fatalf("overflow sold as match: %s", rec.Body.String())
	}
}

func TestHuntDifferentialMatchIsNotEquivalence(t *testing.T) {
	a := newHuntDiffTestApp(t)
	prevReplay := hunt.DiffReplayInput
	prevEnsure := hunt.DiffEnsureCatalogHarness
	t.Cleanup(func() {
		hunt.DiffReplayInput = prevReplay
		hunt.DiffEnsureCatalogHarness = prevEnsure
	})
	hunt.DiffEnsureCatalogHarness = func(ctx context.Context, repoRoot, targetID string) (string, error) {
		return "/tmp/hunt-diff-" + targetID + ".bin", nil
	}
	hunt.DiffReplayInput = func(ctx context.Context, harness string, input []byte) (hunt.DiffSideObs, error) {
		return hunt.DiffSideObs{}, nil
	}
	rec := huntDiffPost(t, a, map[string]any{
		"left_target_id": "yajl", "right_target_id": "yajl-210",
		"inputs_hex": []string{"7b7d"},
	}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["verdict"] != "no_divergence_on_inputs" {
		t.Fatalf("verdict=%v", out["verdict"])
	}
	note, _ := out["assurance_note"].(string)
	if !strings.Contains(strings.ToLower(note), "not a proof") {
		t.Fatalf("assurance note must deny equivalence: %q", note)
	}
}
