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

func TestHuntSubmitRejectsExpiredLease(t *testing.T) {
	t.Setenv("HACKME_HUNT_COVERAGE_ENGINE", "0")
	t.Setenv("HACKME_POOL_HUNT_REPLAY_ASYNC", "0")
	t.Setenv("HACKME_POOL_HUNT_REPLAY", "0")

	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "hunt-lease-exp.db"))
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
	id := "hunt-lease-exp"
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
	if _, err := db.ExecContext(ctx, `UPDATE fuzz_work_items SET lease_until=? WHERE campaign_id=? AND id=?`, time.Now().Unix()-5, id, w.ItemID); err != nil {
		t.Fatal(err)
	}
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
		t.Fatalf("expired lease must stay leased, got %q", st)
	}
}

func TestHuntAsyncEnqueueRejectsExpiredLease(t *testing.T) {
	t.Setenv("HACKME_HUNT_COVERAGE_ENGINE", "0")
	t.Setenv("HACKME_POOL_HUNT_REPLAY_ASYNC", "1")
	t.Setenv("HACKME_POOL_HUNT_REPLAY", "1")

	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "hunt-async-exp.db"))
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
	id := "hunt-async-exp"
	if err := svc.RegisterCampaign(ctx, Campaign{ID: id, CampaignType: "hunt", Status: "running", BudgetRuns: 1, Config: cfg}); err != nil {
		t.Fatal(err)
	}
	putTestHuntHarness(t, ctx, db, "abcdef0123456789")
	_ = svc.EnsureWorkItems(ctx, id, time.Now().Unix())
	w, ok, err := svc.Claim(ctx, "hunt-async-owner", time.Now().Unix())
	if err != nil || !ok {
		t.Fatalf("claim ok=%v err=%v", ok, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE fuzz_work_items SET lease_until=? WHERE id=?`, time.Now().Unix()-5, w.ItemID); err != nil {
		t.Fatal(err)
	}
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
}

func TestHuntEngineWallRejectsExpiredLease(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "hunt-wall-exp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	now := time.Now().Unix()
	if _, err := db.ExecContext(ctx, `INSERT INTO fuzz_campaigns(id, campaign_type, title, status, config_json, created_at)
		VALUES(?,?,?,?,?,?)`, "wall-exp", "hunt", "t", "running", `{"work_kind":"hunt_shard"}`, now); err != nil {
		t.Fatal(err)
	}
	res, err := db.ExecContext(ctx, `INSERT INTO fuzz_work_items(campaign_id, input_n, status, lease_owner, lease_until, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?)`, "wall-exp", 1, "leased", "alice", now-5, now-30, now-30)
	if err != nil {
		t.Fatal(err)
	}
	itemID, _ := res.LastInsertId()
	if _, err := svc.huntEngineServerWallMS(ctx, "wall-exp", itemID, "alice", now); err == nil || !strings.Contains(err.Error(), "lease expired") {
		t.Fatalf("expired wall lookup must fail, got %v", err)
	}
	if _, err := svc.huntEngineServerWallMS(ctx, "wall-exp", itemID, "bob", now); err == nil {
		t.Fatal("foreign owner must not read coverage wall")
	}
}

func TestDigSubmitRejectsEvalWithoutLeaseOwner(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "dig-owner.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	cfg := fuzzengine.NormalizeCampaignConfig(map[string]any{
		"pool_distributed": true,
		"check_semantics":  "pow_gate",
		"wasm_check_hex":   sandbox.MinimalGateWasmHex,
	}, "property")
	id := "dig-owner"
	if err := svc.RegisterCampaign(ctx, Campaign{ID: id, CampaignType: "property", Status: "running", BudgetRuns: 1, Config: cfg}); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureWorkItems(ctx, id, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	leaseWorkItemForTest(t, ctx, db, id, 1, "owner-a")
	inN, actual := actualInputForWorkItem(t, ctx, svc, id, 1, cfg)
	err = svc.Submit(ctx, SubmitRequest{
		WorkerID: "thief", CampaignID: id, ItemID: 1, InputN: inN, ActualInput: actual, CheckResult: 1, DurationMS: 1,
	})
	if err == nil || !strings.Contains(err.Error(), "another worker") {
		t.Fatalf("want leased by another worker, got %v", err)
	}
	var st, owner string
	_ = db.QueryRowContext(ctx, `SELECT status, COALESCE(lease_owner,'') FROM fuzz_work_items WHERE campaign_id=? AND id=1`, id).Scan(&st, &owner)
	if st != "leased" || owner != "owner-a" {
		t.Fatalf("foreign submit must not complete: status=%q owner=%q", st, owner)
	}
}

func TestDigDoneRetryBindsOriginalMiner(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "dig-retry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	violation := uint64(0x4c | (521 << 8))
	cfg := fuzzengine.NormalizeCampaignConfig(map[string]any{
		"pool_distributed": true,
		"check_semantics":  "detector",
		"wasm_check_hex":   mustReadWasmHex(t, "../../tasks/artifacts/security/rust_script_push_bounds_guard.wasm"),
		"seed_corpus":      []any{violation},
		"mutation_rounds":  0,
	}, "property")
	id := "dig-retry"
	if err := svc.RegisterCampaign(ctx, Campaign{ID: id, CampaignType: "property", Status: "running", BudgetRuns: 1, Config: cfg}); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureWorkItems(ctx, id, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	inN, actual := actualInputForWorkItem(t, ctx, svc, id, 1, cfg)
	wasmHex := mustReadWasmHex(t, "../../tasks/artifacts/security/rust_script_push_bounds_guard.wasm")
	cr, _, trap, err := ExecuteLocally(ctx, wasmHex, actual, 800)
	if err != nil {
		t.Fatal(err)
	}
	leaseWorkItemForTest(t, ctx, db, id, 1, "owner-a")
	if err := svc.Submit(ctx, SubmitRequest{
		WorkerID: "owner-a", MinerAddress: "HMC-aaaaaaaaaaaaaaaa",
		CampaignID: id, ItemID: 1, InputN: inN, ActualInput: actual, CheckResult: cr, DurationMS: 1, Trap: trap,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM fuzz_findings WHERE campaign_id=?`, id); err != nil {
		t.Fatal(err)
	}
	if err := svc.Submit(ctx, SubmitRequest{
		WorkerID: "thief", MinerAddress: "HMC-bbbbbbbbbbbbbbbb",
		CampaignID: id, ItemID: 1, InputN: inN, ActualInput: actual, CheckResult: cr, DurationMS: 1, Trap: trap,
	}); err != nil {
		t.Fatal(err)
	}
	var findings int
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_findings WHERE campaign_id=?`, id).Scan(&findings)
	if findings != 0 {
		t.Fatalf("foreign done-retry must not insert a finding, got %d", findings)
	}
	if err := svc.Submit(ctx, SubmitRequest{
		WorkerID: "owner-a", MinerAddress: "HMC-aaaaaaaaaaaaaaaa",
		CampaignID: id, ItemID: 1, InputN: inN, ActualInput: actual, CheckResult: cr, DurationMS: 1, Trap: trap,
	}); err != nil {
		t.Fatal(err)
	}
	var miner string
	_ = db.QueryRowContext(ctx, `SELECT COALESCE(json_extract(detail_json,'$.miner_address'),'') FROM fuzz_findings WHERE campaign_id=? LIMIT 1`, id).Scan(&miner)
	if miner != "HMC-aaaaaaaaaaaaaaaa" {
		t.Fatalf("done-retry finding must bind original miner, got %q", miner)
	}
}

func TestHuntDoneRetryBindsOriginalMiner(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "hunt-retry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	spy := &failThenOKSettler{failUntil: 0}
	svc := &Service{DB: db, Settler: spy}
	ctx := context.Background()
	cfg := map[string]any{
		"pool_distributed": true, "work_kind": "hunt_shard", "campaign_type": "hunt",
		"check_semantics": "native_crash", "budget_hmc": 1.0,
	}
	id := "hunt-retry"
	if err := svc.RegisterCampaign(ctx, Campaign{ID: id, CampaignType: "hunt", Status: "running", BudgetRuns: 1, Config: cfg}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if err := svc.EnsureWorkItems(ctx, id, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='done', miner_address=?, lease_owner='', lease_until=0, updated_at=? WHERE campaign_id=? AND id=1`,
		"HMC-aaaaaaaaaaaaaaaa", now, id); err != nil {
		t.Fatal(err)
	}
	err = svc.finalizeHuntSubmit(ctx, finalizeHuntSubmitParams{
		req: SubmitRequest{
			WorkerID: "thief", MinerAddress: "HMC-bbbbbbbbbbbbbbbb",
			CampaignID: id, ItemID: 1, DurationMS: 1, Trap: "hunt_crash:heap-buffer-overflow", CheckResult: 1,
		},
		cfg: cfg, pass: false, recordFinding: true, findingU: 1, findingB: []byte("crash-bytes"),
		fromReplayPending: true, now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	var findings int
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_findings WHERE campaign_id=?`, id).Scan(&findings)
	if findings != 0 {
		t.Fatalf("foreign hunt done-retry must not insert a finding, got %d", findings)
	}
	err = svc.finalizeHuntSubmit(ctx, finalizeHuntSubmitParams{
		req: SubmitRequest{
			WorkerID: "owner-a", MinerAddress: "HMC-aaaaaaaaaaaaaaaa",
			CampaignID: id, ItemID: 1, DurationMS: 1, Trap: "hunt_crash:heap-buffer-overflow", CheckResult: 1,
		},
		cfg: cfg, pass: false, recordFinding: true, findingU: 1, findingB: []byte("crash-bytes"),
		fromReplayPending: true, now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	var miner string
	_ = db.QueryRowContext(ctx, `SELECT COALESCE(json_extract(detail_json,'$.miner_address'),'') FROM fuzz_findings WHERE campaign_id=? LIMIT 1`, id).Scan(&miner)
	if miner != "HMC-aaaaaaaaaaaaaaaa" {
		t.Fatalf("hunt done-retry finding must bind original miner, got %q", miner)
	}
}

func TestEscrowClearCountsRunningNativeWork(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "native-run.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := &Service{DB: db}
	ctx := context.Background()
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: "native-run", CampaignType: "property", Status: "running",
		OwnerRef: "customer:n", BudgetRuns: 1,
		Config: map[string]any{"pool_distributed": true},
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if _, err := db.ExecContext(ctx, `INSERT INTO fuzz_native_queue(finding_id, campaign_id, input_sha256, input_bytes, status, created_at, updated_at) VALUES ('1', ?, 'abc', x'00', 'running', ?, ?)`, "native-run", now, now); err != nil {
		t.Fatal(err)
	}
	ok, err := svc.escrowClearToFinalize(ctx, "native-run")
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("running native queue must block escrow finalize")
	}
}

func TestCorpusDeltaStampsNativePending(t *testing.T) {
	svc, id, itemID := researchDeltaHuntCamp(t)
	ctx := context.Background()
	if _, err := svc.DB.ExecContext(ctx, `UPDATE fuzz_campaigns SET config_json=? WHERE id=?`,
		`{"pool_distributed":true,"work_kind":"hunt_shard","campaign_type":"hunt","upstream_target_id":"jsmn","harness_hash":"abcdef0123456789","iterations_per_shard":2,"max_input_bytes":256,"native_repro_enabled":true,"depth_tier":"oss_cve"}`,
		id); err != nil {
		t.Fatal(err)
	}
	leaseWorkItemForTest(t, ctx, svc.DB, id, itemID, "w1")
	prev := researchCrashReplayer
	t.Cleanup(func() { researchCrashReplayer = prev })
	researchCrashReplayer = func(ctx context.Context, s *Service, campaignID string, cfg map[string]any, input []byte) (bool, string, error) {
		return true, "hunt_crash:heap-buffer-overflow", nil
	}
	out, err := svc.AcceptResearchCorpusDelta(ctx, ResearchCorpusDeltaRequest{
		WorkerID: "w1", CampaignID: id, ItemID: itemID, Namespace: "research:jsmn",
		MinerAddr: "HMC-test",
		Crashes:   [][]byte{[]byte("crash-input-native")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Findings != 1 {
		t.Fatalf("out=%+v", out)
	}
	var st string
	_ = svc.DB.QueryRowContext(ctx, `SELECT COALESCE(settle_finding_status,'') FROM fuzz_work_items WHERE campaign_id=? AND id=?`, id, itemID).Scan(&st)
	if st != "native_pending" {
		t.Fatalf("corpus_delta native queue must stamp native_pending, got %q", st)
	}
}
