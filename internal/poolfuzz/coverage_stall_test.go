package poolfuzz

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hackme/internal/store"
)

func TestHuntCoverageStallDecision(t *testing.T) {
	t.Setenv("HACKME_HUNT_COVERAGE_STALL", "1")
	t.Setenv("HACKME_HUNT_COVERAGE_STALL_WARMUP", "8")
	t.Setenv("HACKME_HUNT_COVERAGE_STALL_RUNS", "8")
	cfg := map[string]any{"campaign_type": "hunt", "work_kind": "hunt_shard"}
	sum := map[string]any{}
	if noteHuntCoverageProgress(cfg, sum, 64, 4, 10, 0) {
		t.Fatal("warmup must not stall")
	}
	if !noteHuntCoverageProgress(cfg, sum, 64, 12, 10, 0) {
		t.Fatal("expected stall after flat coverage")
	}
	if sum["complete_reason"] != "coverage_stalled" {
		t.Fatalf("reason=%v", sum["complete_reason"])
	}
	if noteHuntCoverageProgress(cfg, sum, 64, 14, 11, 0) {
		t.Fatal("new coordinator edge must clear the stall")
	}
	dig := map[string]any{"campaign_type": "fuzz"}
	if noteHuntCoverageProgress(dig, map[string]any{}, 64, 40, 1, 0) {
		t.Fatal("dig must not stall")
	}
}

func TestHuntCoverageStallCompletesCampaign(t *testing.T) {
	t.Setenv("HACKME_HUNT_COVERAGE_STALL", "1")
	t.Setenv("HACKME_HUNT_COVERAGE_STALL_WARMUP", "4")
	t.Setenv("HACKME_HUNT_COVERAGE_STALL_RUNS", "4")
	db, err := store.Open(filepath.Join(t.TempDir(), "stall.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	id := "hunt-stall-complete"
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "hunt", Title: "stall", Status: "running",
		BudgetRuns: 64,
		Config:     map[string]any{"campaign_type": "hunt", "work_kind": "hunt_shard", "pool_distributed": true},
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	markDone := func(limit int) {
		t.Helper()
		if _, err := db.ExecContext(ctx,
			`UPDATE fuzz_work_items SET status='done', result_ok=1, duration_ms=1, updated_at=?
			 WHERE campaign_id=? AND input_n < ?`, now, id, limit); err != nil {
			t.Fatal(err)
		}
	}
	markDone(4)
	if _, err := db.ExecContext(ctx,
		`INSERT INTO fuzz_coverage_seen (campaign_id, kind, bucket, first_seen_at) VALUES (?, 'proven_edge', 1, ?)`,
		id, now); err != nil {
		t.Fatal(err)
	}
	if completed, err := svc.recomputeProgress(ctx, id, now); err != nil || completed {
		t.Fatalf("warmup completed=%v err=%v", completed, err)
	}
	markDone(8)
	completed, err := svc.recomputeProgress(ctx, id, now)
	if err != nil {
		t.Fatal(err)
	}
	if !completed {
		t.Fatal("flat Hunt coverage should complete the campaign before budget")
	}
	var status, summary string
	if err := db.QueryRowContext(ctx, `SELECT status, summary_json FROM fuzz_campaigns WHERE id=?`, id).Scan(&status, &summary); err != nil {
		t.Fatal(err)
	}
	if status != "completed" {
		t.Fatalf("status=%s", status)
	}
	if !strings.Contains(summary, "coverage_stalled") {
		t.Fatalf("summary=%s", summary)
	}
}

func TestHuntCoverageStallIgnoresFingerprintGrowth(t *testing.T) {
	t.Setenv("HACKME_HUNT_COVERAGE_STALL", "1")
	t.Setenv("HACKME_HUNT_COVERAGE_ENGINE", "1")
	t.Setenv("HACKME_HUNT_COVERAGE_STALL_WARMUP", "4")
	t.Setenv("HACKME_HUNT_COVERAGE_STALL_RUNS", "4")
	db, err := store.Open(filepath.Join(t.TempDir(), "stall-fp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	id := "hunt-stall-fingerprint"
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "hunt", Title: "stall", Status: "running",
		BudgetRuns: 64,
		Config:     map[string]any{"campaign_type": "hunt", "work_kind": "hunt_shard", "pool_distributed": true, "hunt_engine": "libfuzzer"},
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if _, err := db.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='done', result_ok=1, duration_ms=1, updated_at=?
		 WHERE campaign_id=? AND input_n < 4`, now, id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO fuzz_coverage_seen (campaign_id, kind, bucket, first_seen_at) VALUES (?, 'proven_edge', 7, ?)`,
		id, now); err != nil {
		t.Fatal(err)
	}
	if completed, err := svc.recomputeProgress(ctx, id, now); err != nil || completed {
		t.Fatalf("warmup completed=%v err=%v", completed, err)
	}
	if _, err := db.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='done', result_ok=1, duration_ms=1, updated_at=?
		 WHERE campaign_id=? AND input_n < 8`, now, id); err != nil {
		t.Fatal(err)
	}
	for bucket := 10; bucket < 20; bucket++ {
		if _, err := db.ExecContext(ctx,
			`INSERT INTO fuzz_coverage_seen (campaign_id, kind, bucket, first_seen_at) VALUES (?, 'edge', ?, ?)`,
			id, bucket, now); err != nil {
			t.Fatal(err)
		}
	}
	completed, err := svc.recomputeProgress(ctx, id, now)
	if err != nil {
		t.Fatal(err)
	}
	if !completed {
		t.Fatal("fingerprint edge growth must not keep a coverage Hunt running")
	}
}
