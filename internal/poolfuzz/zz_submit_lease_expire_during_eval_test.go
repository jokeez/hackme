package poolfuzz

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hackme/internal/fuzzengine"
	"hackme/internal/sandbox"
	"hackme/internal/store"
)

func waitUntilUnixAfter(t *testing.T, sec int64) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Unix() <= sec {
		if time.Now().After(deadline) {
			t.Fatal("clock did not advance past lease second")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestDigSubmitRejectsLeaseExpiredDuringEval(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "lease-eval.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	spy := &failThenOKSettler{failUntil: 0}
	svc := &Service{DB: db, Settler: spy}
	ctx := context.Background()
	cfg := fuzzengine.NormalizeCampaignConfig(map[string]any{
		"pool_distributed": true,
		"check_semantics":  "pow_gate",
		"wasm_check_hex":   sandbox.MinimalGateWasmHex,
		"budget_hmc":       1.0,
	}, "property")
	id := "lease-eval"
	if err := svc.RegisterCampaign(ctx, Campaign{ID: id, CampaignType: "property", Status: "running", BudgetRuns: 1, Config: cfg}); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureWorkItems(ctx, id, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	leaseWorkItemForTest(t, ctx, db, id, 1, "worker-a")
	start := time.Now().Unix()
	if _, err := db.ExecContext(ctx, `UPDATE fuzz_work_items SET lease_until=? WHERE campaign_id=? AND id=1`, start, id); err != nil {
		t.Fatal(err)
	}
	prev := submitEvalHook
	t.Cleanup(func() { submitEvalHook = prev })
	submitEvalHook = func() { waitUntilUnixAfter(t, start) }

	inN, actual := actualInputForWorkItem(t, ctx, svc, id, 1, cfg)
	err = svc.Submit(ctx, SubmitRequest{
		WorkerID: "worker-a", MinerAddress: "HMC-aaaaaaaaaaaaaaaa",
		CampaignID: id, ItemID: 1, InputN: inN, ActualInput: actual, CheckResult: 1, DurationMS: 1,
	})
	if err == nil || !strings.Contains(err.Error(), "lease expired") {
		t.Fatalf("want lease expired after eval, got %v", err)
	}
	var st, settle string
	_ = db.QueryRowContext(ctx, `SELECT status, COALESCE(settle_run_status,'') FROM fuzz_work_items WHERE campaign_id=? AND id=1`, id).Scan(&st, &settle)
	if st != "leased" {
		t.Fatalf("shard must not complete after lease expired during eval, got %q", st)
	}
	if settle != "" {
		t.Fatalf("must not enqueue pay after lease expired during eval, settle_run_status=%q", settle)
	}
}

func TestHuntAsyncEnqueueRejectsLeaseExpiredDuringEval(t *testing.T) {
	t.Setenv("HACKME_HUNT_COVERAGE_ENGINE", "0")
	t.Setenv("HACKME_POOL_HUNT_REPLAY_ASYNC", "1")
	t.Setenv("HACKME_POOL_HUNT_REPLAY", "1")

	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "hunt-async-eval.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	cfg := map[string]any{
		"pool_distributed":     true,
		"work_kind":            "hunt_shard",
		"campaign_type":        "hunt",
		"upstream_target_id":   "jsmn",
		"harness_hash":         "abcdef0123456789",
		"iterations_per_shard": 2,
		"max_input_bytes":      256,
	}
	id := "hunt-async-eval"
	if err := svc.RegisterCampaign(ctx, Campaign{ID: id, CampaignType: "hunt", Status: "running", BudgetRuns: 1, Config: cfg}); err != nil {
		t.Fatal(err)
	}
	putTestHuntHarness(t, ctx, db, "abcdef0123456789")
	_ = svc.EnsureWorkItems(ctx, id, time.Now().Unix())
	w, ok, err := svc.Claim(ctx, "hunt-async-owner", time.Now().Unix())
	if err != nil || !ok {
		t.Fatalf("claim ok=%v err=%v", ok, err)
	}
	start := time.Now().Unix()
	if _, err := db.ExecContext(ctx, `UPDATE fuzz_work_items SET lease_until=? WHERE id=?`, start, w.ItemID); err != nil {
		t.Fatal(err)
	}
	prev := submitEvalHook
	t.Cleanup(func() { submitEvalHook = prev })
	submitEvalHook = func() { waitUntilUnixAfter(t, start) }

	_, err = svc.SubmitWithOutcome(ctx, SubmitRequest{
		WorkerID: "hunt-async-owner", CampaignID: w.CampaignID, ItemID: w.ItemID,
		InputN: w.InputN, ActualInput: w.ActualInput, InputBytes: w.InputBytes,
		CheckResult: 0, DurationMS: 1, SegmentExecDone: 2,
	})
	if err == nil || !strings.Contains(err.Error(), "lease expired") {
		t.Fatalf("want lease expired, got %v", err)
	}
	var st string
	_ = db.QueryRowContext(ctx, `SELECT status FROM fuzz_work_items WHERE id=?`, w.ItemID).Scan(&st)
	if st != "leased" {
		t.Fatalf("expired async enqueue must stay leased, got %q", st)
	}
	var queued int
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_hunt_replay_queue WHERE item_id=?`, w.ItemID).Scan(&queued)
	if queued != 0 {
		t.Fatalf("must not enqueue hunt replay after lease expired, queued=%d", queued)
	}
}

func TestHuntSyncFinalizeRejectsLeaseExpiredDuringEval(t *testing.T) {
	t.Setenv("HACKME_HUNT_COVERAGE_ENGINE", "0")
	t.Setenv("HACKME_POOL_HUNT_REPLAY_ASYNC", "0")
	t.Setenv("HACKME_POOL_HUNT_REPLAY", "0")

	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "hunt-sync-eval.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	cfg := map[string]any{
		"pool_distributed":     true,
		"work_kind":            "hunt_shard",
		"campaign_type":        "hunt",
		"upstream_target_id":   "jsmn",
		"harness_hash":         "abcdef0123456789",
		"iterations_per_shard": 2,
		"max_input_bytes":      256,
	}
	id := "hunt-sync-eval"
	if err := svc.RegisterCampaign(ctx, Campaign{ID: id, CampaignType: "hunt", Status: "running", BudgetRuns: 1, Config: cfg}); err != nil {
		t.Fatal(err)
	}
	putTestHuntHarness(t, ctx, db, "abcdef0123456789")
	if err := svc.EnsureWorkItems(ctx, id, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	w, ok, err := svc.Claim(ctx, "hunt-owner", time.Now().Unix())
	if err != nil || !ok {
		t.Fatalf("claim ok=%v err=%v", ok, err)
	}
	start := time.Now().Unix()
	if _, err := db.ExecContext(ctx, `UPDATE fuzz_work_items SET lease_until=? WHERE campaign_id=? AND id=?`, start, id, w.ItemID); err != nil {
		t.Fatal(err)
	}
	prev := submitEvalHook
	t.Cleanup(func() { submitEvalHook = prev })
	submitEvalHook = func() { waitUntilUnixAfter(t, start) }

	err = svc.Submit(ctx, SubmitRequest{
		WorkerID: "hunt-owner", CampaignID: w.CampaignID, ItemID: w.ItemID,
		InputN: w.InputN, ActualInput: w.ActualInput, InputBytes: w.InputBytes,
		CheckResult: 0, DurationMS: 1, SegmentExecDone: 2,
	})
	if err == nil || !strings.Contains(err.Error(), "lease expired") {
		t.Fatalf("want lease expired, got %v", err)
	}
	var st string
	_ = db.QueryRowContext(ctx, `SELECT status FROM fuzz_work_items WHERE campaign_id=? AND id=?`, id, w.ItemID).Scan(&st)
	if st != "leased" {
		t.Fatalf("hunt finalize must not complete after lease expired during eval, got %q", st)
	}
}
