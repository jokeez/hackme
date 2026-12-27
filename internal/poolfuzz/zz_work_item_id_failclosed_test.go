package poolfuzz

import (
	"context"
	"strconv"
	"testing"
)

func TestWorkItemIDFromFindingDoesNotUseWasmItemID(t *testing.T) {
	detail := `{"miner_address":"HMC-1111111111111111","item_id":99}`
	if got := workItemIDFromFinding("camp-a", "finding-legacy-1", detail); got != 0 {
		t.Fatalf("wasm item_id must not select a work item, got %d", got)
	}
	if got := workItemIDFromFinding("camp-a", "finding-pool-camp-a-7-1", detail); got != 7 {
		t.Fatalf("finding-pool id fallback=%d want 7", got)
	}
	withWork := `{"work_item_id":3,"item_id":99}`
	if got := workItemIDFromFinding("camp-a", "finding-legacy-1", withWork); got != 3 {
		t.Fatalf("work_item_id=%d want 3", got)
	}
}

func TestMinerAndItemFromFindingDetailIgnoresWasmItemID(t *testing.T) {
	miner, itemID := minerAndItemFromFindingDetail(`{"miner_address":"HMC-1111111111111111","item_id":99}`)
	if miner != "HMC-1111111111111111" {
		t.Fatalf("miner=%q", miner)
	}
	if itemID != 0 {
		t.Fatalf("item_id fallback must fail closed, got %d", itemID)
	}
}

func TestReplayBountyDoesNotPayWasmItemIDShard(t *testing.T) {
	svc, _ := nativePendingTestSvc(t, "wasm-item-pay")
	ctx := context.Background()
	rows, err := svc.DB.QueryContext(ctx, `SELECT id FROM fuzz_work_items WHERE campaign_id=? ORDER BY id`, "wasm-item-pay")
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
	if _, err := svc.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='done', miner_address=? WHERE campaign_id=? AND id=?`,
		"HMC-1111111111111111", "wasm-item-pay", finderItem); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='done', miner_address=? WHERE campaign_id=? AND id=?`,
		"HMC-2222222222222222", "wasm-item-pay", otherItem); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.ExecContext(ctx, `UPDATE fuzz_campaigns SET status='completed' WHERE id=?`, "wasm-item-pay"); err != nil {
		t.Fatal(err)
	}
	detail := `{"miner_address":"HMC-1111111111111111","item_id":` + strconv.FormatInt(otherItem, 10) + `}`
	if _, err := svc.DB.ExecContext(ctx,
		`INSERT INTO fuzz_findings (id, campaign_id, finding_type, severity, title, input_sha256, detail_json, created_at)
		 VALUES ('legacy-wasm-only', 'wasm-item-pay', 'crash', 'high', 't', 'cc', ?, 1)`, detail); err != nil {
		t.Fatal(err)
	}
	_, findings, _, err := svc.ReplayCampaignSettles(ctx, "wasm-item-pay")
	if err != nil {
		t.Fatal(err)
	}
	if findings != 0 {
		t.Fatalf("legacy wasm item_id paid %d findings, want fail-closed 0", findings)
	}
}
