package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"hackme/internal/hunt"
)

func TestHuntLocalAutorunEnabledIndependentOfFuzzAutorun(t *testing.T) {
	t.Setenv("HACKME_FUZZ_AUTORUN", "0")
	t.Setenv("HACKME_HUNT_LOCAL_AUTORUN", "")
	if !huntLocalAutorunEnabled() {
		t.Fatal("Hunt local autorun must stay on when Dig autorun is off")
	}
	t.Setenv("HACKME_HUNT_LOCAL_AUTORUN", "0")
	if huntLocalAutorunEnabled() {
		t.Fatal("HACKME_HUNT_LOCAL_AUTORUN=0 must disable Hunt local autorun")
	}
}

func TestHuntLocalAutoRunnerTickReplaysPaidDiffWhenDigAutorunOff(t *testing.T) {
	t.Setenv("HACKME_FUZZ_AUTORUN", "0")
	t.Setenv("HACKME_HUNT_LOCAL_AUTORUN", "1")
	a, owner := hubPoolCreateApp(t)
	a.dataDir = t.TempDir()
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
		if strings.Contains(harness, "yajl-210") {
			return hunt.DiffSideObs{Crash: true, Bucket: "crash|asan|heap-buffer-overflow", SanitizerClass: "asan"}, nil
		}
		return hunt.DiffSideObs{}, nil
	}
	rec := postHubPool(t, a, owner, "/api/orders/pool/hunt", paidDiffBody(), "hunt-diff-autorun-off")
	if rec.Code != http.StatusOK {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var created map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	camp, _ := created["campaign"].(map[string]any)
	id, _ := camp["id"].(string)
	if id == "" {
		id, _ = created["campaign_id"].(string)
	}
	if id == "" {
		t.Fatalf("missing campaign id: %s", rec.Body.String())
	}
	if err := a.huntLocalAutoRunnerTick(context.Background()); err != nil {
		t.Fatal(err)
	}
	c, err := a.getFuzzCampaign(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != "completed" {
		t.Fatalf("status=%s summary=%v", c.Status, c.Summary)
	}
	if c.Summary["verdict"] != "divergence" {
		t.Fatalf("verdict=%v", c.Summary["verdict"])
	}
	if truthy(c.Config["pool_distributed"]) || truthy(c.Config["hunt_diff_pool"]) {
		t.Fatalf("hunt_diff must stay off the pool: %v", c.Config)
	}
}

func TestHuntLocalAutoRunnerTickSkipsLocalDig(t *testing.T) {
	t.Setenv("HACKME_FUZZ_AUTORUN", "0")
	a, _ := newWalletTestApp(t)
	now := time.Now().Unix()
	if _, err := a.db.Exec(
		`INSERT INTO fuzz_campaigns (id, campaign_type, status, title, budget_runs, budget_seconds, config_json, summary_json, created_at)
		 VALUES (?, 'fuzz', 'running', 'local-dig', 8, 60, ?, '{}', ?)`,
		"campaign-local-dig-skip", `{"pool_distributed":false,"auto_runner":"1"}`, now); err != nil {
		t.Fatal(err)
	}
	if err := a.huntLocalAutoRunnerTick(context.Background()); err != nil {
		t.Fatal(err)
	}
	c, err := a.getFuzzCampaign(context.Background(), "campaign-local-dig-skip")
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != "running" {
		t.Fatalf("Dig campaign ticked while Hunt-only autorun: status=%s", c.Status)
	}
	var n int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM fuzz_work_items WHERE campaign_id=?`, c.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("Hunt-only tick leased Dig work items: %d", n)
	}
}
