package poolfuzz

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"hackme/internal/hunt"
	"hackme/internal/store"
)

func TestBindHuntSubmitEngineClosesLegacyPay(t *testing.T) {
	t.Setenv("HACKME_HUNT_COVERAGE_ENGINE", "1")
	t.Setenv("HACKME_HUNT_ENGINE_BYTE_FALLBACK", "0")
	db, err := store.Open(filepath.Join(t.TempDir(), "bind.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	id := "hunt-bind"
	cfg := map[string]any{
		"campaign_type": "hunt", "work_kind": "hunt_shard", "pool_distributed": true,
		"hunt_engine": "libfuzzer", "iterations_per_shard": 2,
	}
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "hunt", Title: "bind", Status: "running", BudgetRuns: 2, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if err := svc.EnsureWorkItems(ctx, id, now); err != nil {
		t.Fatal(err)
	}
	var item int64
	if err := db.QueryRowContext(ctx, `SELECT id FROM fuzz_work_items WHERE campaign_id=? LIMIT 1`, id).Scan(&item); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='leased', lease_owner='w1', lease_until=?, hunt_proven_engine='libfuzzer' WHERE id=?`,
		now+60, item); err != nil {
		t.Fatal(err)
	}

	omit := SubmitRequest{CampaignID: id, ItemID: item}
	if err := svc.bindHuntSubmitEngine(ctx, cfg, &omit); err != nil {
		t.Fatal(err)
	}
	if omit.HuntEngine != hunt.EngineLibFuzzer || !huntEngineSubmitMode(omit) {
		t.Fatalf("omitted engine must bind to the coverage lease, got %q", omit.HuntEngine)
	}
	if got := huntSubmitExecExpected(cfg, omit); got != 1 {
		t.Fatalf("bound coverage submit exec want 1 got %d", got)
	}

	byteReq := SubmitRequest{CampaignID: id, ItemID: item, HuntEngine: hunt.EngineByte}
	if err := svc.bindHuntSubmitEngine(ctx, cfg, &byteReq); err == nil {
		t.Fatal("byte submit on a coverage lease must be rejected")
	}

	if _, err := db.ExecContext(ctx, `UPDATE fuzz_work_items SET hunt_proven_engine='byte' WHERE id=?`, item); err != nil {
		t.Fatal(err)
	}
	downgrade := SubmitRequest{CampaignID: id, ItemID: item}
	if err := svc.bindHuntSubmitEngine(ctx, cfg, &downgrade); err != nil {
		t.Fatal(err)
	}
	if downgrade.HuntEngine != hunt.EngineLibFuzzer {
		t.Fatalf("corpus stamp must not downgrade coverage pay, got %q", downgrade.HuntEngine)
	}
}

func TestSubmitOmittedEngineCannotTakeLegacyHuntPay(t *testing.T) {
	t.Setenv("HACKME_HUNT_COVERAGE_ENGINE", "1")
	t.Setenv("HACKME_HUNT_ENGINE_BYTE_FALLBACK", "0")
	t.Setenv("HACKME_POOL_HUNT_REPLAY", "0")
	t.Setenv("HACKME_POOL_HUNT_REPLAY_ASYNC", "1")
	db, err := store.Open(filepath.Join(t.TempDir(), "omit-engine.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	id := "hunt-omit-engine"
	cfg := map[string]any{
		"pool_distributed": true, "work_kind": "hunt_shard", "campaign_type": "hunt",
		"upstream_target_id": "jsmn", "harness_hash": "abcdef0123456789",
		"iterations_per_shard": 2, "hunt_engine": "libfuzzer", "check_semantics": "native_crash",
	}
	if err := svc.RegisterCampaign(ctx, Campaign{ID: id, CampaignType: "hunt", Status: "running", BudgetRuns: 1, Config: cfg}); err != nil {
		t.Fatal(err)
	}
	putTestHuntHarness(t, ctx, db, "abcdef0123456789")
	_ = svc.EnsureWorkItems(ctx, id, time.Now().Unix())
	w, ok, err := svc.Claim(ctx, "omit-w1", time.Now().Unix())
	if err != nil || !ok {
		t.Fatalf("claim ok=%v err=%v", ok, err)
	}
	_, err = svc.SubmitWithOutcome(ctx, SubmitRequest{
		WorkerID: "omit-w1", WorkID: w.WorkID, CampaignID: w.CampaignID,
		ItemID: w.ItemID, InputN: w.InputN, ActualInput: w.ActualInput, InputBytes: w.InputBytes,
		CheckResult: 0, DurationMS: 3, SegmentExecDone: 2,
	})
	if err == nil {
		t.Fatal("omitted hunt_engine on a coverage lease must not take the legacy submit path")
	}
	_, err = svc.SubmitWithOutcome(ctx, SubmitRequest{
		WorkerID: "omit-w1", WorkID: w.WorkID, CampaignID: w.CampaignID,
		ItemID: w.ItemID, InputN: w.InputN, ActualInput: w.ActualInput, InputBytes: w.InputBytes,
		CheckResult: 0, DurationMS: 3, SegmentExecDone: 2, HuntEngine: "byte",
	})
	if err == nil {
		t.Fatal("byte hunt_engine on a coverage lease must be rejected")
	}
}

func TestBindHuntSubmitEngineAllowsStampedByteFallback(t *testing.T) {
	t.Setenv("HACKME_HUNT_COVERAGE_ENGINE", "1")
	t.Setenv("HACKME_HUNT_ENGINE_BYTE_FALLBACK", "1")
	db, err := store.Open(filepath.Join(t.TempDir(), "bind-byte.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	id := "hunt-bind-byte"
	cfg := map[string]any{
		"campaign_type": "hunt", "work_kind": "hunt_shard", "pool_distributed": true,
		"hunt_engine": "libfuzzer",
	}
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "hunt", Title: "bind", Status: "running", BudgetRuns: 1, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureWorkItems(ctx, id, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	var item int64
	if err := db.QueryRowContext(ctx, `SELECT id FROM fuzz_work_items WHERE campaign_id=? LIMIT 1`, id).Scan(&item); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE fuzz_work_items SET hunt_proven_engine='byte' WHERE id=?`, item); err != nil {
		t.Fatal(err)
	}
	req := SubmitRequest{CampaignID: id, ItemID: item}
	if err := svc.bindHuntSubmitEngine(ctx, cfg, &req); err != nil {
		t.Fatal(err)
	}
	if req.HuntEngine != hunt.EngineByte || huntEngineSubmitMode(req) {
		t.Fatalf("stamped byte fallback must stay legacy, got %q", req.HuntEngine)
	}
}
