package poolfuzz

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"hackme/internal/store"
)

func openReplayCloseDB(t *testing.T) (*Service, context.Context) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "replay-close.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return &Service{DB: db}, context.Background()
}

func registerHuntReplayCamp(t *testing.T, svc *Service, id string, budgetRuns, budgetSeconds int) {
	t.Helper()
	if err := svc.RegisterCampaign(context.Background(), Campaign{
		ID: id, CampaignType: "hunt", Title: id, Status: "running",
		BudgetRuns: budgetRuns, BudgetSeconds: budgetSeconds,
		Config: map[string]any{
			"campaign_type": "hunt", "work_kind": "hunt_shard", "pool_distributed": true,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureWorkItems(context.Background(), id, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
}

func TestWallClockKeepsReplayPending(t *testing.T) {
	svc, ctx := openReplayCloseDB(t)
	id := "hunt-wall-replay"
	registerHuntReplayCamp(t, svc, id, 8, 60)
	started := time.Now().Unix() - 120
	if _, err := svc.DB.ExecContext(ctx, `UPDATE fuzz_campaigns SET started_at=? WHERE id=?`, started, id); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='replay_pending', updated_at=? WHERE campaign_id=? AND input_n=1`,
		started, id); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	completed, err := svc.recomputeProgress(ctx, id, now)
	if err != nil {
		t.Fatal(err)
	}
	if completed {
		t.Fatal("wall clock completed while an accepted replay was still pending")
	}
	var status, replay, pending string
	if err := svc.DB.QueryRowContext(ctx, `SELECT status FROM fuzz_campaigns WHERE id=?`, id).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "running" {
		t.Fatalf("status=%s, want running until the accepted replay finishes", status)
	}
	if err := svc.DB.QueryRowContext(ctx, `SELECT status FROM fuzz_work_items WHERE campaign_id=? AND input_n=1`, id).Scan(&replay); err != nil {
		t.Fatal(err)
	}
	if replay != "replay_pending" {
		t.Fatalf("accepted replay status=%s", replay)
	}
	if err := svc.DB.QueryRowContext(ctx, `SELECT status FROM fuzz_work_items WHERE campaign_id=? AND input_n=2`, id).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != "cancelled" {
		t.Fatalf("unclaimed shard status=%s, want cancelled after the wall clock", pending)
	}
	if _, err := svc.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='done', result_ok=1 WHERE campaign_id=? AND input_n=1`, id); err != nil {
		t.Fatal(err)
	}
	completed, err = svc.recomputeProgress(ctx, id, now+1)
	if err != nil {
		t.Fatal(err)
	}
	if !completed {
		t.Fatal("wall clock should complete after the accepted replay finishes")
	}
}

func TestCoverageStallWaitsForReplayPending(t *testing.T) {
	t.Setenv("HACKME_HUNT_COVERAGE_STALL", "1")
	t.Setenv("HACKME_HUNT_COVERAGE_STALL_WARMUP", "4")
	t.Setenv("HACKME_HUNT_COVERAGE_STALL_RUNS", "4")
	svc, ctx := openReplayCloseDB(t)
	id := "hunt-stall-replay"
	registerHuntReplayCamp(t, svc, id, 64, 3600)
	now := time.Now().Unix()
	if _, err := svc.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='done', result_ok=1, duration_ms=1, updated_at=?
		 WHERE campaign_id=? AND input_n <= 4`, now, id); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.ExecContext(ctx,
		`INSERT INTO fuzz_coverage_seen (campaign_id, kind, bucket, first_seen_at) VALUES (?, 'proven_edge', 1, ?)`,
		id, now); err != nil {
		t.Fatal(err)
	}
	if completed, err := svc.recomputeProgress(ctx, id, now); err != nil || completed {
		t.Fatalf("warmup completed=%v err=%v", completed, err)
	}
	if _, err := svc.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='done', result_ok=1, duration_ms=1, updated_at=?
		 WHERE campaign_id=? AND input_n <= 8`, now, id); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='replay_pending', updated_at=? WHERE campaign_id=? AND input_n=9`,
		now, id); err != nil {
		t.Fatal(err)
	}
	completed, err := svc.recomputeProgress(ctx, id, now)
	if err != nil {
		t.Fatal(err)
	}
	if completed {
		t.Fatal("coverage stall completed while an accepted replay was still pending")
	}
	var status, replay string
	if err := svc.DB.QueryRowContext(ctx, `SELECT status FROM fuzz_campaigns WHERE id=?`, id).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "running" {
		t.Fatalf("status=%s", status)
	}
	if err := svc.DB.QueryRowContext(ctx, `SELECT status FROM fuzz_work_items WHERE campaign_id=? AND input_n=9`, id).Scan(&replay); err != nil {
		t.Fatal(err)
	}
	if replay != "replay_pending" {
		t.Fatalf("replay status=%s", replay)
	}
}

func TestCompletedCampaignKeepsReplayPending(t *testing.T) {
	svc, ctx := openReplayCloseDB(t)
	id := "hunt-complete-replay"
	registerHuntReplayCamp(t, svc, id, 4, 3600)
	now := time.Now().Unix()
	if _, err := svc.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='replay_pending', updated_at=? WHERE campaign_id=? AND input_n=1`,
		now, id); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetCampaignStatus(ctx, id, "completed"); err != nil {
		t.Fatal(err)
	}
	var replay, pending string
	if err := svc.DB.QueryRowContext(ctx, `SELECT status FROM fuzz_work_items WHERE campaign_id=? AND input_n=1`, id).Scan(&replay); err != nil {
		t.Fatal(err)
	}
	if replay != "replay_pending" {
		t.Fatalf("completed campaign cancelled accepted replay: %s", replay)
	}
	if err := svc.DB.QueryRowContext(ctx, `SELECT status FROM fuzz_work_items WHERE campaign_id=? AND input_n=2`, id).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != "cancelled" {
		t.Fatalf("unclaimed shard status=%s, want cancelled", pending)
	}
}

func TestPausedCampaignKeepsReplayPending(t *testing.T) {
	svc, ctx := openReplayCloseDB(t)
	id := "hunt-pause-replay"
	registerHuntReplayCamp(t, svc, id, 4, 3600)
	now := time.Now().Unix()
	if _, err := svc.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='replay_pending', updated_at=? WHERE campaign_id=? AND input_n=1`,
		now, id); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetCampaignStatus(ctx, id, "paused"); err != nil {
		t.Fatal(err)
	}
	var replay string
	if err := svc.DB.QueryRowContext(ctx, `SELECT status FROM fuzz_work_items WHERE campaign_id=? AND input_n=1`, id).Scan(&replay); err != nil {
		t.Fatal(err)
	}
	if replay != "replay_pending" {
		t.Fatalf("pause cancelled accepted replay: %s", replay)
	}
}

func TestHuntReplayJobDoesNotDropCompletedCampaign(t *testing.T) {
	svc, ctx := openReplayCloseDB(t)
	id := "hunt-replay-job-complete"
	registerHuntReplayCamp(t, svc, id, 2, 3600)
	now := time.Now().Unix()
	var itemID int64
	if err := svc.DB.QueryRowContext(ctx,
		`SELECT id FROM fuzz_work_items WHERE campaign_id=? AND input_n=1`, id).Scan(&itemID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='replay_pending', updated_at=? WHERE id=?`, now, itemID); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetCampaignStatus(ctx, id, "completed"); err != nil {
		t.Fatal(err)
	}
	_ = svc.runHuntReplayJob(ctx, huntReplayJob{
		CampaignID: id, ItemID: itemID, WorkerID: "w1", InputN: 1,
		WorkerTrap: "hunt_sanitizer:ubsan/misaligned-pointer",
	}, now, "verifier")
	var replay string
	if err := svc.DB.QueryRowContext(ctx, `SELECT status FROM fuzz_work_items WHERE id=?`, itemID).Scan(&replay); err != nil {
		t.Fatal(err)
	}
	if replay != "replay_pending" {
		t.Fatalf("replay job dropped an accepted crash after complete: %s", replay)
	}
}

func TestHuntReplayJobDropsCancelledCampaign(t *testing.T) {
	svc, ctx := openReplayCloseDB(t)
	id := "hunt-replay-job-cancel"
	registerHuntReplayCamp(t, svc, id, 2, 3600)
	now := time.Now().Unix()
	var itemID int64
	if err := svc.DB.QueryRowContext(ctx,
		`SELECT id FROM fuzz_work_items WHERE campaign_id=? AND input_n=1`, id).Scan(&itemID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='replay_pending', updated_at=? WHERE id=?`, now, itemID); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetCampaignStatus(ctx, id, "cancelled"); err != nil {
		t.Fatal(err)
	}
	err := svc.runHuntReplayJob(ctx, huntReplayJob{
		CampaignID: id, ItemID: itemID, WorkerID: "w1", InputN: 1,
	}, now, "verifier")
	if err == nil {
		t.Fatal("cancelled campaign should refuse replay")
	}
	var replay string
	if err := svc.DB.QueryRowContext(ctx, `SELECT status FROM fuzz_work_items WHERE id=?`, itemID).Scan(&replay); err != nil {
		t.Fatal(err)
	}
	if replay != "cancelled" {
		t.Fatalf("cancelled campaign left replay status=%s", replay)
	}
}

func TestFinalizeCancelledShardInsertsNoFinding(t *testing.T) {
	svc, ctx := openReplayCloseDB(t)
	id := "hunt-finalize-cancelled"
	registerHuntReplayCamp(t, svc, id, 2, 3600)
	now := time.Now().Unix()
	var itemID int64
	if err := svc.DB.QueryRowContext(ctx,
		`SELECT id FROM fuzz_work_items WHERE campaign_id=? AND input_n=1`, id).Scan(&itemID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='cancelled', updated_at=? WHERE id=?`, now, itemID); err != nil {
		t.Fatal(err)
	}
	cfg := map[string]any{"campaign_type": "hunt", "work_kind": "hunt_shard", "pool_distributed": true}
	err := svc.finalizeHuntSubmit(ctx, finalizeHuntSubmitParams{
		req: SubmitRequest{
			WorkerID: "w1", MinerAddress: "HMC-1111111111111111", CampaignID: id, ItemID: itemID,
			InputN: 1, ActualInput: 7, InputBytes: []byte{7}, CheckResult: 1,
			Trap: "hunt_sanitizer:ubsan/misaligned-pointer", DurationMS: 3,
		},
		cfg: cfg, inputN: 1, expectedU: 7, expectedB: []byte{7},
		pass: false, recordFinding: true, findingU: 7, findingB: []byte{7},
		fromReplayPending: true, now: now,
	})
	if err == nil {
		t.Fatal("finalize on a cancelled shard should fail")
	}
	var findings int
	if err := svc.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_findings WHERE campaign_id=?`, id).Scan(&findings); err != nil {
		t.Fatal(err)
	}
	if findings != 0 {
		t.Fatalf("cancelled shard left %d finding(s)", findings)
	}
}

func TestCampaignProgressCountsReplayPending(t *testing.T) {
	svc, ctx := openReplayCloseDB(t)
	id := "hunt-progress-replay"
	registerHuntReplayCamp(t, svc, id, 8, 3600)
	now := time.Now().Unix()
	if _, err := svc.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='done', result_ok=1, updated_at=? WHERE campaign_id=? AND input_n<8`,
		now, id); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='replay_pending', updated_at=? WHERE campaign_id=? AND input_n=8`,
		now, id); err != nil {
		t.Fatal(err)
	}
	prog, err := svc.CampaignProgress(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if intFromJSON(prog["work_leased"]) != 1 {
		t.Fatalf("work_leased=%v want 1 for replay_pending", prog["work_leased"])
	}
	var status string
	if err := svc.DB.QueryRowContext(ctx, `SELECT status FROM fuzz_campaigns WHERE id=?`, id).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "running" {
		t.Fatalf("progress read completed the campaign while replay_pending: %s", status)
	}
}

func TestZombieRepairDoesNotReopenWallClockWhileReplayPending(t *testing.T) {
	svc, ctx := openReplayCloseDB(t)
	id := "hunt-zombie-replay"
	registerHuntReplayCamp(t, svc, id, 8, 60)
	started := time.Now().Unix() - 120
	if _, err := svc.DB.ExecContext(ctx, `UPDATE fuzz_campaigns SET started_at=? WHERE id=?`, started, id); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='replay_pending', updated_at=? WHERE campaign_id=? AND input_n=1`,
		started, id); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if _, err := svc.recomputeProgress(ctx, id, now); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RepairZombiePoolCampaigns(ctx, 20); err != nil {
		t.Fatal(err)
	}
	var pending, replay, cancelled int
	if err := svc.DB.QueryRowContext(ctx,
		`SELECT
		   COALESCE(SUM(CASE WHEN status='pending' THEN 1 ELSE 0 END),0),
		   COALESCE(SUM(CASE WHEN status='replay_pending' THEN 1 ELSE 0 END),0),
		   COALESCE(SUM(CASE WHEN status='cancelled' THEN 1 ELSE 0 END),0)
		 FROM fuzz_work_items WHERE campaign_id=?`, id).Scan(&pending, &replay, &cancelled); err != nil {
		t.Fatal(err)
	}
	if pending != 0 || replay != 1 || cancelled < 1 {
		t.Fatalf("zombie repair reopened wall-clock shards: pending=%d replay=%d cancelled=%d", pending, replay, cancelled)
	}
}

func TestForceCompleteNearDoneSkipsReplayPending(t *testing.T) {
	t.Setenv("HACKME_POOL_STALLED_NEAR_DONE_SEC", "600")
	svc, ctx := openReplayCloseDB(t)
	id := "hunt-neardone-replay"
	registerHuntReplayCamp(t, svc, id, 3, 3600)
	now := time.Now().Unix()
	if _, err := svc.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='done', result_ok=1, updated_at=? WHERE campaign_id=? AND input_n<3`,
		now-3600, id); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='replay_pending', updated_at=? WHERE campaign_id=? AND input_n=3`,
		now, id); err != nil {
		t.Fatal(err)
	}
	n, err := svc.ForceCompleteStalledNearDoneCampaigns(ctx, now, 20)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("force_done=%d want 0 while replay_pending", n)
	}
	var replay, camp string
	if err := svc.DB.QueryRowContext(ctx, `SELECT status FROM fuzz_work_items WHERE campaign_id=? AND input_n=3`, id).Scan(&replay); err != nil {
		t.Fatal(err)
	}
	if replay != "replay_pending" {
		t.Fatalf("near-done force-complete dropped replay: %s", replay)
	}
	if err := svc.DB.QueryRowContext(ctx, `SELECT status FROM fuzz_campaigns WHERE id=?`, id).Scan(&camp); err != nil {
		t.Fatal(err)
	}
	if camp != "running" {
		t.Fatalf("campaign=%s want running", camp)
	}
}

func TestLeaseChurnNearDoneKeepsReplayPending(t *testing.T) {
	svc, ctx := openReplayCloseDB(t)
	id := "hunt-churn-replay-neardone"
	registerHuntReplayCamp(t, svc, id, 3, 3600)
	now := time.Now().Unix()
	if _, err := svc.DB.ExecContext(ctx, `UPDATE fuzz_campaigns SET started_at=? WHERE id=?`, now-60, id); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='done', result_ok=1, updated_at=? WHERE campaign_id=? AND input_n<3`,
		now, id); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='replay_pending', attempts=8, updated_at=? WHERE campaign_id=? AND input_n=3`,
		now, id); err != nil {
		t.Fatal(err)
	}
	n, err := svc.ForceCompleteLeaseChurnItems(ctx, now, 20)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("touched=%d want 0; near-done must not force-complete replay_pending", n)
	}
	var replay string
	if err := svc.DB.QueryRowContext(ctx, `SELECT status FROM fuzz_work_items WHERE campaign_id=? AND input_n=3`, id).Scan(&replay); err != nil {
		t.Fatal(err)
	}
	if replay != "replay_pending" {
		t.Fatalf("status=%s want replay_pending", replay)
	}
}
