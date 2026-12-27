package poolfuzz

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"hackme/internal/fuzzengine"
	"hackme/internal/store"
)

func nativePendingTestSvc(t *testing.T, id string) (*Service, *spySettler) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), id+".db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	spy := &spySettler{}
	svc := &Service{DB: db, Settler: spy}
	cfg := map[string]any{
		"pool_distributed": true, "escrow_split": "50_50",
		"bounty_requires_native": true, "native_repro_enabled": true,
		"budget_hmc": 10.0,
	}
	if err := svc.RegisterCampaign(context.Background(), Campaign{
		ID: id, CampaignType: "property", Status: "running", BudgetRuns: 2, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureWorkItems(context.Background(), id, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	return svc, spy
}

func TestInsertFindingStoresWorkItemIDSeparatelyFromWasmParts(t *testing.T) {
	svc, _ := nativePendingTestSvc(t, "stamp-item")
	ctx := context.Background()
	var itemID int64
	if err := svc.DB.QueryRowContext(ctx, `SELECT id FROM fuzz_work_items WHERE campaign_id=? ORDER BY id LIMIT 1`, "stamp-item").Scan(&itemID); err != nil {
		t.Fatal(err)
	}
	// Pack a Wasm item_id that cannot equal the work-item primary key.
	actual := uint64(1) | (uint64(0x1234) << 8) | (uint64(7) << 24)
	_, wasmItem, _ := fuzzengine.WasmCheckInputParts(actual)
	if int64(wasmItem) == itemID {
		t.Fatalf("fixture wasm item_id %d collided with work item %d", wasmItem, itemID)
	}
	fid, _, _, err := svc.insertFinding(ctx, SubmitRequest{
		WorkerID: "w1", MinerAddress: "HMC-1111111111111111", CampaignID: "stamp-item",
		ItemID: itemID, ActualInput: actual, CheckResult: 1, Trap: "unreachable",
	}, map[string]any{"pool_distributed": true, "native_repro_enabled": true}, fuzzengine.SemanticsDetector, true, time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	var detail string
	if err := svc.DB.QueryRowContext(ctx, `SELECT detail_json FROM fuzz_findings WHERE id=?`, fid).Scan(&detail); err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(detail), &m); err != nil {
		t.Fatal(err)
	}
	gotWork, _ := m["work_item_id"].(float64)
	if int64(gotWork) != itemID {
		t.Fatalf("detail.work_item_id=%v want work item %d (wasm item_id=%v)", m["work_item_id"], itemID, m["item_id"])
	}
	gotWasm, _ := m["item_id"].(float64)
	if int(gotWasm) != wasmItem {
		t.Fatalf("detail.item_id=%v want wasm part %d", m["item_id"], wasmItem)
	}
}

func TestRejectedNativeReproClearsNativePendingStamp(t *testing.T) {
	svc, _ := nativePendingTestSvc(t, "stamp-reject")
	ctx := context.Background()
	var itemID int64
	if err := svc.DB.QueryRowContext(ctx, `SELECT id FROM fuzz_work_items WHERE campaign_id=? ORDER BY id LIMIT 1`, "stamp-reject").Scan(&itemID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if _, err := svc.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='done', settle_finding_status='native_pending', miner_address=? WHERE campaign_id=? AND id=?`,
		"HMC-1111111111111111", "stamp-reject", itemID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.ExecContext(ctx,
		`INSERT INTO fuzz_findings (id, campaign_id, finding_type, severity, title, input_sha256, detail_json, created_at)
		 VALUES ('finding-pool-stamp-reject-`+strconv.FormatInt(itemID, 10)+`-1', 'stamp-reject', 'crash', 'high', 't', 'aa',
		 '{"miner_address":"HMC-1111111111111111","work_item_id":`+strconv.FormatInt(itemID, 10)+`,"item_id":4660}', ?)`, now); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.ExecContext(ctx,
		`INSERT INTO fuzz_native_queue (finding_id, campaign_id, status, created_at, updated_at)
		 VALUES (?, 'stamp-reject', 'rejected', ?, ?)`,
		"finding-pool-stamp-reject-"+strconv.FormatInt(itemID, 10)+"-1", now, now); err != nil {
		t.Fatal(err)
	}
	if err := svc.reconcileNativePendingStamps(ctx); err != nil {
		t.Fatal(err)
	}
	var st string
	if err := svc.DB.QueryRowContext(ctx, `SELECT COALESCE(settle_finding_status,'') FROM fuzz_work_items WHERE campaign_id=? AND id=?`, "stamp-reject", itemID).Scan(&st); err != nil {
		t.Fatal(err)
	}
	if st == "native_pending" {
		t.Fatal("rejected native repro must clear native_pending so escrow can close")
	}
	ok, err := svc.escrowClearToFinalize(ctx, "stamp-reject")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("escrow must be clear after a rejected native stamp is released")
	}
}

func TestFlushDeferredBountyUsesWorkItemIDNotWasmItemID(t *testing.T) {
	svc, spy := nativePendingTestSvc(t, "stamp-flush")
	ctx := context.Background()
	rows, err := svc.DB.QueryContext(ctx, `SELECT id FROM fuzz_work_items WHERE campaign_id=? ORDER BY id`, "stamp-flush")
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) < 2 {
		t.Fatalf("need two work items, got %d", len(ids))
	}
	finderItem, otherItem := ids[0], ids[1]
	now := time.Now().Unix()
	if _, err := svc.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='done', miner_address=?, settle_finding_status='native_pending' WHERE campaign_id=? AND id=?`,
		"HMC-1111111111111111", "stamp-flush", finderItem); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='done', miner_address=? WHERE campaign_id=? AND id=?`,
		"HMC-2222222222222222", "stamp-flush", otherItem); err != nil {
		t.Fatal(err)
	}
	// Wasm-decoded item_id points at the other worker's shard.
	detail := `{"miner_address":"HMC-1111111111111111","work_item_id":` + strconv.FormatInt(finderItem, 10) + `,"item_id":` + strconv.FormatInt(otherItem, 10) + `}`
	fid := "finding-pool-stamp-flush-" + strconv.FormatInt(finderItem, 10) + "-9"
	if _, err := svc.DB.ExecContext(ctx,
		`INSERT INTO fuzz_findings (id, campaign_id, finding_type, severity, title, input_sha256, detail_json, created_at)
		 VALUES (?, 'stamp-flush', 'crash', 'high', 't', 'bb', ?, ?)`, fid, detail, now); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.ExecContext(ctx,
		`INSERT INTO fuzz_native_queue (finding_id, campaign_id, status, created_at, updated_at)
		 VALUES (?, 'stamp-flush', 'confirmed', ?, ?)`, fid, now, now); err != nil {
		t.Fatal(err)
	}
	if err := svc.flushDeferredBounties(ctx); err != nil {
		t.Fatal(err)
	}
	var finderSt, otherSt, finderMiner string
	_ = svc.DB.QueryRowContext(ctx, `SELECT COALESCE(settle_finding_status,''), COALESCE(miner_address,'') FROM fuzz_work_items WHERE campaign_id=? AND id=?`, "stamp-flush", finderItem).Scan(&finderSt, &finderMiner)
	_ = svc.DB.QueryRowContext(ctx, `SELECT COALESCE(settle_finding_status,'') FROM fuzz_work_items WHERE campaign_id=? AND id=?`, "stamp-flush", otherItem).Scan(&otherSt)
	if finderSt == "native_pending" {
		t.Fatal("confirmed bounty must release the finding's own work-item stamp")
	}
	if otherSt == "pending" || otherSt == "queued" || otherSt == "paid" {
		t.Fatalf("wasm item_id must not settle another worker's shard, status=%s", otherSt)
	}
	spy.mu.Lock()
	paid := spy.findings
	spy.mu.Unlock()
	if paid != 1 {
		t.Fatalf("PayFinding calls=%d want 1", paid)
	}
}

func TestReconcileNativePendingDoesNotCompleteWhileStampOpen(t *testing.T) {
	svc, _ := nativePendingTestSvc(t, "stamp-complete")
	ctx := context.Background()
	now := time.Now().Unix()
	if _, err := svc.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='done', result_ok=1, settle_finding_status='native_pending' WHERE campaign_id=?`,
		"stamp-complete"); err != nil {
		t.Fatal(err)
	}
	if err := svc.reconcileActiveCampaignWork(ctx, "stamp-complete", now); err != nil {
		t.Fatal(err)
	}
	var st string
	if err := svc.DB.QueryRowContext(ctx, `SELECT status FROM fuzz_campaigns WHERE id=?`, "stamp-complete").Scan(&st); err != nil {
		t.Fatal(err)
	}
	if st == "completed" {
		t.Fatal("reconcile must not complete a campaign while native_pending is open")
	}
}
