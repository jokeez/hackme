package poolfuzz

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hackme/internal/fuzzengine"
	"hackme/internal/store"
)

func TestReclaimExpiredLeasesIncrementsAttempts(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "co.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	now := time.Now().Unix()
	cfg := fuzzengine.NormalizeCampaignConfig(map[string]any{
		"pool_distributed": true,
		"check_semantics":  "detector",
		"wasm_check_hex":   "0061736d0100000001060160017e017f0302010007090105636865636b00000a0601040041010b",
	}, "property")
	id := "camp-reclaim-attempts"
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "property", Title: "reclaim", Status: "running",
		BudgetRuns: 1, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	_, _ = db.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='leased', lease_owner='w', lease_until=?, updated_at=?, attempts=2 WHERE campaign_id=?`,
		now-10, now, id)
	n, err := svc.ReclaimExpiredLeases(ctx, now)
	if err != nil || n != 1 {
		t.Fatalf("reclaim n=%d err=%v", n, err)
	}
	var st, errMsg string
	var attempts int
	_ = db.QueryRowContext(ctx,
		`SELECT status, attempts, last_error FROM fuzz_work_items WHERE campaign_id=?`, id).
		Scan(&st, &attempts, &errMsg)
	if st != "pending" || attempts != 3 || errMsg != "reclaimed_expired_lease" {
		t.Fatalf("status=%s attempts=%d err=%q", st, attempts, errMsg)
	}
}

func TestForceCompleteLeaseChurnItems(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "co.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	now := time.Now().Unix()
	cfg := fuzzengine.NormalizeCampaignConfig(map[string]any{
		"pool_distributed": true,
		"check_semantics":  "detector",
		"wasm_check_hex":   "0061736d0100000001060160017e017f0302010007090105636865636b00000a0601040041010b",
	}, "property")
	id := "camp-churn"
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "property", Title: "churn", Status: "running",
		BudgetRuns: 2, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	// One done, one pending with high attempts (lease churn).
	_, _ = db.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='done', result_ok=1, attempts=1, updated_at=?
		 WHERE campaign_id=? AND id=(SELECT MIN(id) FROM fuzz_work_items WHERE campaign_id=?)`,
		now, id, id)
	_, _ = db.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='pending', attempts=8, hunt_proven_crashes=3, updated_at=?
		 WHERE campaign_id=? AND status!='done'`,
		now, id)

	n, err := svc.ForceCompleteLeaseChurnItems(ctx, now, 20)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("force_done=%d want 1", n)
	}
	var st, lastErr string
	var ok, doneN int
	_ = db.QueryRowContext(ctx,
		`SELECT status, result_ok, last_error FROM fuzz_work_items WHERE campaign_id=? AND last_error='lease_churn_exhausted'`,
		id).Scan(&st, &ok, &lastErr)
	if st != "done" || ok != 1 {
		t.Fatalf("item status=%s ok=%d err=%s", st, ok, lastErr)
	}
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_work_items WHERE campaign_id=? AND status='done'`, id).Scan(&doneN)
	if doneN != 2 {
		t.Fatalf("done=%d want 2", doneN)
	}
	var campSt string
	_ = db.QueryRowContext(ctx, `SELECT status FROM fuzz_campaigns WHERE id=?`, id).Scan(&campSt)
	if campSt != "completed" {
		t.Fatalf("campaign status=%s want completed", campSt)
	}
}

func TestForceCompleteStalledNearDoneCampaigns(t *testing.T) {
	t.Setenv("HACKME_POOL_STALLED_NEAR_DONE_SEC", "600")
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "co.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	now := time.Now().Unix()
	cfg := fuzzengine.NormalizeCampaignConfig(map[string]any{
		"pool_distributed": true,
		"check_semantics":  "detector",
		"wasm_check_hex":   "0061736d0100000001060160017e017f0302010007090105636865636b00000a0601040041010b",
	}, "property")
	id := "camp-stalled-31of32"
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "property", Title: "stalled", Status: "running",
		BudgetRuns: 3, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	// Ensure 3 work items exist.
	if err := svc.EnsureWorkItems(ctx, id, now); err != nil {
		t.Fatal(err)
	}
	_, _ = db.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='done', result_ok=1, updated_at=? WHERE campaign_id=? AND id IN (
		   SELECT id FROM fuzz_work_items WHERE campaign_id=? ORDER BY id LIMIT 2)`,
		now-3600, id, id)
	_, _ = db.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='leased', lease_owner='zombie', lease_until=?, attempts=0, hunt_proven_crashes=12, updated_at=?
		 WHERE campaign_id=? AND status!='done'`,
		now+60, now, id)

	n, err := svc.ForceCompleteStalledNearDoneCampaigns(ctx, now, 20)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("force_done=%d want 1", n)
	}
	var campSt, lastErr string
	_ = db.QueryRowContext(ctx, `SELECT status FROM fuzz_campaigns WHERE id=?`, id).Scan(&campSt)
	if campSt != "completed" {
		t.Fatalf("campaign=%s want completed", campSt)
	}
	_ = db.QueryRowContext(ctx,
		`SELECT last_error FROM fuzz_work_items WHERE campaign_id=? AND last_error='stalled_near_done_force_complete'`,
		id).Scan(&lastErr)
	if lastErr != "stalled_near_done_force_complete" {
		t.Fatalf("last_error=%q", lastErr)
	}
}

func TestLeaseSecondsForConfigCoverageEngineHas2xWall(t *testing.T) {
	t.Setenv("HACKME_HUNT_ENGINE", "")
	t.Setenv("HACKME_HUNT_COVERAGE_ENGINE", "1")
	cfg := map[string]any{
		"campaign_type":    "hunt",
		"work_kind":        "hunt_shard",
		"hunt_engine":      "libfuzzer",
		"engine_lease_sec": 90,
	}
	sec := leaseSecondsForConfig(cfg)
	// eng=90 → max(180, 210)=210
	if sec != 210 {
		t.Fatalf("lease_sec=%d want 210", sec)
	}
}

func TestLeaseChurnRequeuesWhileCampaignStillHasWork(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "co.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	now := time.Now().Unix()
	cfg := fuzzengine.NormalizeCampaignConfig(map[string]any{
		"pool_distributed": true,
		"check_semantics":  "detector",
		"wasm_check_hex":   "0061736d0100000001060160017e017f0302010007090105636865636b00000a0601040041010b",
	}, "property")
	id := "camp-churn-requeue"
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "property", Title: "churn-requeue", Status: "running",
		BudgetRuns: 8, BudgetSeconds: 86400, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	_, _ = db.ExecContext(ctx, `UPDATE fuzz_campaigns SET started_at=? WHERE id=?`, now-60, id)
	_, _ = db.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='done', result_ok=1, attempts=1, updated_at=?
		 WHERE campaign_id=? AND id=(SELECT MIN(id) FROM fuzz_work_items WHERE campaign_id=?)`,
		now, id, id)
	_, _ = db.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='leased', attempts=8, lease_owner='lost-worker', lease_until=?, updated_at=?
		 WHERE campaign_id=? AND id=(SELECT MIN(id) FROM fuzz_work_items WHERE campaign_id=? AND status!='done')`,
		now+30, now, id, id)

	n, err := svc.ForceCompleteLeaseChurnItems(ctx, now, 20)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("requeued=%d want 1", n)
	}
	var st, owner, lastErr, campSt string
	var attempts, doneN int
	_ = db.QueryRowContext(ctx,
		`SELECT status, attempts, lease_owner, last_error FROM fuzz_work_items
		 WHERE campaign_id=? AND last_error='lease_churn_requeued'`,
		id).Scan(&st, &attempts, &owner, &lastErr)
	if st != "pending" || attempts != 0 || owner != "" || lastErr != "lease_churn_requeued" {
		t.Fatalf("status=%s attempts=%d owner=%q err=%q", st, attempts, owner, lastErr)
	}
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_work_items WHERE campaign_id=? AND status='done'`, id).Scan(&doneN)
	if doneN != 1 {
		t.Fatalf("done=%d want 1; churn must not fill the budget", doneN)
	}
	_ = db.QueryRowContext(ctx, `SELECT status FROM fuzz_campaigns WHERE id=?`, id).Scan(&campSt)
	if campSt != "running" {
		t.Fatalf("campaign status=%s want running", campSt)
	}
}

func TestLeaseChurnLeavesReplayPending(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "co.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	now := time.Now().Unix()
	cfg := fuzzengine.NormalizeCampaignConfig(map[string]any{
		"pool_distributed": true,
		"check_semantics":  "detector",
		"wasm_check_hex":   "0061736d0100000001060160017e017f0302010007090105636865636b00000a0601040041010b",
	}, "property")
	id := "camp-churn-replay"
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "property", Title: "churn-replay", Status: "running",
		BudgetRuns: 8, BudgetSeconds: 86400, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	_, _ = db.ExecContext(ctx, `UPDATE fuzz_campaigns SET started_at=? WHERE id=?`, now-60, id)
	_, _ = db.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='replay_pending', attempts=8, updated_at=?
		 WHERE campaign_id=? AND id=(SELECT MIN(id) FROM fuzz_work_items WHERE campaign_id=?)`,
		now, id, id)
	n, err := svc.ForceCompleteLeaseChurnItems(ctx, now, 20)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("touched=%d want 0; replay_pending stays with the prover", n)
	}
	var st string
	if err := db.QueryRowContext(ctx,
		`SELECT status FROM fuzz_work_items WHERE campaign_id=? AND id=(SELECT MIN(id) FROM fuzz_work_items WHERE campaign_id=?)`,
		id, id).Scan(&st); err != nil {
		t.Fatal(err)
	}
	if st != "replay_pending" {
		t.Fatalf("status=%s want replay_pending", st)
	}
}

func TestLeaseChurnPagesPastReplayPending(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "co.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	now := time.Now().Unix()
	cfg := fuzzengine.NormalizeCampaignConfig(map[string]any{
		"pool_distributed": true,
		"check_semantics":  "detector",
		"wasm_check_hex":   "0061736d0100000001060160017e017f0302010007090105636865636b00000a0601040041010b",
	}, "property")
	id := "camp-churn-page"
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "property", Title: "churn-page", Status: "running",
		BudgetRuns: 8, BudgetSeconds: 86400, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	_, _ = db.ExecContext(ctx, `UPDATE fuzz_campaigns SET started_at=? WHERE id=?`, now-60, id)
	_, _ = db.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='replay_pending', attempts=8, updated_at=?
		 WHERE campaign_id=? AND id IN (SELECT id FROM fuzz_work_items WHERE campaign_id=? ORDER BY id ASC LIMIT 3)`,
		now-30, id, id)
	var leasedID int64
	if err := db.QueryRowContext(ctx,
		`SELECT id FROM fuzz_work_items WHERE campaign_id=? AND status='pending' ORDER BY id ASC LIMIT 1`, id).Scan(&leasedID); err != nil {
		t.Fatal(err)
	}
	_, _ = db.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='leased', attempts=8, lease_owner='lost', lease_until=?, updated_at=? WHERE id=?`,
		now+30, now, leasedID)
	n, err := svc.ForceCompleteLeaseChurnItems(ctx, now, 2)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("requeued=%d want 1; replay prefix must not hide the leased shard", n)
	}
	var st string
	if err := db.QueryRowContext(ctx, `SELECT status FROM fuzz_work_items WHERE id=?`, leasedID).Scan(&st); err != nil {
		t.Fatal(err)
	}
	if st != "pending" {
		t.Fatalf("leased shard status=%s want pending", st)
	}
}

func TestForceCompleteLeaseChurnItemsProvenEdgesOK(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "co.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	now := time.Now().Unix()
	cfg := fuzzengine.NormalizeCampaignConfig(map[string]any{
		"pool_distributed": true,
		"check_semantics":  "detector",
		"wasm_check_hex":   "0061736d0100000001060160017e017f0302010007090105636865636b00000a0601040041010b",
	}, "property")
	id := "camp-churn-edges"
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "property", Title: "churn-edges", Status: "running",
		BudgetRuns: 1, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	_, _ = db.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='pending', attempts=8, hunt_proven_crashes=0, hunt_proven_edges=4, updated_at=?
		 WHERE campaign_id=?`,
		now, id)

	n, err := svc.ForceCompleteLeaseChurnItems(ctx, now, 20)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("force_done=%d want 1", n)
	}
	var st string
	var ok int
	_ = db.QueryRowContext(ctx,
		`SELECT status, result_ok FROM fuzz_work_items WHERE campaign_id=? AND last_error='lease_churn_exhausted'`,
		id).Scan(&st, &ok)
	if st != "done" || ok != 1 {
		t.Fatalf("status=%s ok=%d want done/1 (proven edges count as work)", st, ok)
	}
}

// enqueueOnlySettler leaves settle intents unpaid (Applied=false → queued_floor)
// so tryFinalizeEscrow must skip escrow close.
type enqueueOnlySettler struct{ spySettler }

func (s *enqueueOnlySettler) PayRunFloor(ctx context.Context, campaignID, miner string, itemID, reuse int64) (SettleResult, error) {
	_, _ = s.spySettler.PayRunFloor(ctx, campaignID, miner, itemID, reuse)
	return SettleResult{Applied: false, OutboxID: 42}, nil
}
func (s *enqueueOnlySettler) PayRun(ctx context.Context, campaignID, miner string, itemID, reuse int64) (SettleResult, error) {
	_, _ = s.spySettler.PayRun(ctx, campaignID, miner, itemID, reuse)
	return SettleResult{Applied: false, OutboxID: 42}, nil
}

func TestForceCompleteSkipsFinalizeWhileUnpaidFloor(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "fc-unpaid.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	now := time.Now().Unix()
	spy := &enqueueOnlySettler{}
	svc := &Service{DB: db, Settler: spy}
	cfg := fuzzengine.NormalizeCampaignConfig(map[string]any{
		"pool_distributed": true,
		"budget_hmc":       10.0,
		"escrow_split":     "50_50",
		"check_semantics":  "detector",
		"wasm_check_hex":   "0061736d0100000001060160017e017f0302010007090105636865636b00000a0601040041010b",
	}, "property")
	id := "camp-fc-unpaid-floor"
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "property", Title: "fc-unpaid", Status: "running",
		BudgetRuns: 1, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	var itemID int64
	if err := db.QueryRowContext(ctx, `SELECT id FROM fuzz_work_items WHERE campaign_id=?`, id).Scan(&itemID); err != nil {
		t.Fatal(err)
	}
	_, _ = db.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='leased', lease_owner='zombie', lease_until=?, attempts=9,
		     miner_address=?, settle_run_status='pending_floor', hunt_proven_edges=2, updated_at=?
		 WHERE campaign_id=? AND id=?`,
		now+60, "HMC-1234567890123456", now, id, itemID)

	if err := svc.forceCompleteWorkItem(ctx, id, itemID, true, "lease_churn_exhausted", now); err != nil {
		t.Fatal(err)
	}
	if spy.finalize != 0 {
		t.Fatalf("Finalize called %d times with unpaid queued_floor — want 0 (tryFinalizeEscrow gate)", spy.finalize)
	}
	var runSt string
	_ = db.QueryRowContext(ctx,
		`SELECT settle_run_status FROM fuzz_work_items WHERE campaign_id=?`, id).Scan(&runSt)
	if runSt != "queued_floor" {
		t.Fatalf("settle_run_status=%q want queued_floor after enqueue-only flush", runSt)
	}
}

// A force-completed item must not throw away a pending crash confirmation.
//
// forceCompleteWorkItem drops the item's hunt replay row so an async worker
// cannot resurrect the shard. It used to drop every row, including one carrying
// a worker_trap — the pending native confirmation of a real crash, and the thing
// that releases the bounty. A campaign could therefore find a genuine bug and
// still refund the bounty, because the evidence was failed a moment before it
// was read. Measured on the hub: 76 rows failed this way, 2 of them carrying a
// crash signature.
func TestForceCompleteKeepsReplayRowCarryingTrap(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "co.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	now := time.Now().Unix()
	cfg := fuzzengine.NormalizeCampaignConfig(map[string]any{
		"pool_distributed": true,
		"check_semantics":  "detector",
		"wasm_check_hex":   "0061736d0100000001060160017e017f0302010007090105636865636b00000a0601040041010b",
	}, "property")

	for _, tc := range []struct {
		name     string
		trap     string
		wantKept bool
	}{
		{"carries a sanitizer trap", "hunt_sanitizer:ubsan/misaligned-pointer", true},
		{"no trap, routine verification", "", false},
		{"whitespace only is not a trap", "   ", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := "camp-trap-" + strings.ReplaceAll(tc.name, " ", "-")
			if err := svc.RegisterCampaign(ctx, Campaign{
				ID: id, CampaignType: "property", Title: "trap", Status: "running",
				BudgetRuns: 1, Config: cfg,
			}); err != nil {
				t.Fatal(err)
			}
			var itemID int64
			if err := db.QueryRowContext(ctx,
				`SELECT id FROM fuzz_work_items WHERE campaign_id=? LIMIT 1`, id).Scan(&itemID); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx,
				`INSERT INTO fuzz_hunt_replay_queue
				   (campaign_id, item_id, worker_id, miner_address, worker_check_result, worker_trap, status, created_at, updated_at)
				 VALUES (?,?,?,?,?,?,'pending',?,?)`,
				id, itemID, "w1", "HMC-test", 1, tc.trap, now, now); err != nil {
				t.Fatal(err)
			}

			if err := svc.forceCompleteWorkItem(ctx, id, itemID, false, "lease churn", now); err != nil {
				t.Fatalf("forceComplete: %v", err)
			}

			var status string
			if err := db.QueryRowContext(ctx,
				`SELECT status FROM fuzz_hunt_replay_queue WHERE campaign_id=? AND item_id=?`,
				id, itemID).Scan(&status); err != nil {
				t.Fatal(err)
			}
			if tc.wantKept && status != "pending" {
				t.Fatalf("replay row carrying a trap was dropped: status=%q, want pending — the bounty would refund instead of paying", status)
			}
			if !tc.wantKept && status != "failed" {
				t.Fatalf("replay row without a trap should be dropped so the shard is not resurrected: status=%q, want failed", status)
			}
			// The work item itself must be terminal either way.
			var workStatus string
			if err := db.QueryRowContext(ctx,
				`SELECT status FROM fuzz_work_items WHERE id=? AND campaign_id=?`, itemID, id).Scan(&workStatus); err != nil {
				t.Fatal(err)
			}
			if workStatus != "done" {
				t.Fatalf("work item status=%q, want done", workStatus)
			}
		})
	}
}

func TestLeaseChurnRequeueDoesNotClearNewerLease(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "co.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	now := time.Now().Unix()
	cfg := fuzzengine.NormalizeCampaignConfig(map[string]any{
		"pool_distributed": true,
		"check_semantics":  "detector",
		"wasm_check_hex":   "0061736d0100000001060160017e017f0302010007090105636865636b00000a0601040041010b",
	}, "property")
	id := "camp-churn-fence"
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "property", Title: "churn-fence", Status: "running",
		BudgetRuns: 8, BudgetSeconds: 86400, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	_, _ = db.ExecContext(ctx, `UPDATE fuzz_campaigns SET started_at=? WHERE id=?`, now-60, id)
	var itemID int64
	if err := db.QueryRowContext(ctx,
		`SELECT id FROM fuzz_work_items WHERE campaign_id=? ORDER BY id ASC LIMIT 1`, id).Scan(&itemID); err != nil {
		t.Fatal(err)
	}
	_, _ = db.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='leased', attempts=8, lease_owner='old', lease_until=?, updated_at=? WHERE id=?`,
		now+30, now, itemID)
	hits, err := svc.listLeaseChurnHits(ctx, 8, 10, false)
	if err != nil || len(hits) != 1 {
		t.Fatalf("hits=%d err=%v", len(hits), err)
	}
	_, _ = db.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='leased', attempts=0, lease_owner='new', lease_until=?, last_error='', updated_at=? WHERE id=?`,
		now+60, now+1, itemID)
	changed, err := svc.requeueOrHoldLeaseChurnItem(ctx, hits[0], 8, now+2)
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Fatal("stale requeue cleared a newer lease")
	}
	var owner, status string
	if err := db.QueryRowContext(ctx, `SELECT lease_owner, status FROM fuzz_work_items WHERE id=?`, itemID).Scan(&owner, &status); err != nil {
		t.Fatal(err)
	}
	if owner != "new" || status != "leased" {
		t.Fatalf("owner=%q status=%s", owner, status)
	}
}

func TestLeaseChurnHoldsAfterRequeueCap(t *testing.T) {
	t.Setenv("HACKME_POOL_LEASE_CHURN_MAX_ATTEMPTS", "2")
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "co.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	now := time.Now().Unix()
	cfg := fuzzengine.NormalizeCampaignConfig(map[string]any{
		"pool_distributed": true,
		"check_semantics":  "detector",
		"wasm_check_hex":   "0061736d0100000001060160017e017f0302010007090105636865636b00000a0601040041010b",
	}, "property")
	id := "camp-churn-hold"
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "property", Title: "churn-hold", Status: "running",
		BudgetRuns: 8, BudgetSeconds: 86400, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	_, _ = db.ExecContext(ctx, `UPDATE fuzz_campaigns SET started_at=? WHERE id=?`, now-60, id)
	var itemID int64
	if err := db.QueryRowContext(ctx,
		`SELECT id FROM fuzz_work_items WHERE campaign_id=? ORDER BY id ASC LIMIT 1`, id).Scan(&itemID); err != nil {
		t.Fatal(err)
	}
	for round := 0; round < 2; round++ {
		_, _ = db.ExecContext(ctx,
			`UPDATE fuzz_work_items SET status='leased', attempts=2, lease_owner='lost', lease_until=?, updated_at=? WHERE id=?`,
			now+30, now+int64(round), itemID)
		n, err := svc.ForceCompleteLeaseChurnItems(ctx, now+int64(round), 20)
		if err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("round %d requeued=%d", round, n)
		}
	}
	_, _ = db.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='leased', attempts=2, lease_owner='lost', lease_until=?, updated_at=? WHERE id=?`,
		now+30, now+3, itemID)
	n, err := svc.ForceCompleteLeaseChurnItems(ctx, now+3, 20)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("hold touched=%d want 1", n)
	}
	var status, lastErr string
	var doneN int
	if err := db.QueryRowContext(ctx, `SELECT status, last_error FROM fuzz_work_items WHERE id=?`, itemID).Scan(&status, &lastErr); err != nil {
		t.Fatal(err)
	}
	if status != "pending" || lastErr != "lease_churn_held" {
		t.Fatalf("status=%s err=%q", status, lastErr)
	}
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_work_items WHERE campaign_id=? AND status='done'`, id).Scan(&doneN)
	if doneN != 0 {
		t.Fatalf("held shard counted as done: %d", doneN)
	}
	claimed, ok, err := svc.Claim(ctx, "worker-hold", now+4)
	if err != nil {
		t.Fatal(err)
	}
	if ok && claimed.ItemID == itemID {
		t.Fatal("held shard was claimed again")
	}
}
