package poolfuzz

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"hackme/internal/store"
)

func TestRegisterRunningKeepsRunsDone(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	cfg := map[string]any{"pool_distributed": true}
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: "camp-keep", CampaignType: "property", Status: "running",
		Title: "keep", BudgetRuns: 8, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE fuzz_campaigns SET summary_json=? WHERE id=?`,
		`{"runs_done":12,"edges":4}`, "camp-keep"); err != nil {
		t.Fatal(err)
	}
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: "camp-keep", CampaignType: "property", Status: "running",
		Title: "keep-again", BudgetRuns: 8, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	var summary, status string
	if err := db.QueryRowContext(ctx, `SELECT status, summary_json FROM fuzz_campaigns WHERE id=?`, "camp-keep").Scan(&status, &summary); err != nil {
		t.Fatal(err)
	}
	if status != "running" {
		t.Fatalf("status=%s", status)
	}
	if !containsAll(summary, `"runs_done":12`, `"edges":4`) {
		t.Fatalf("summary wiped: %s", summary)
	}
	if _, err := db.ExecContext(ctx, `UPDATE fuzz_campaigns SET status='cancelled', summary_json=? WHERE id=?`,
		`{"runs_done":12}`, "camp-keep"); err != nil {
		t.Fatal(err)
	}
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: "camp-keep", CampaignType: "property", Status: "running",
		Title: "reopen", BudgetRuns: 8, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT status FROM fuzz_campaigns WHERE id=?`, "camp-keep").Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "running" {
		t.Fatalf("cancelled must stay reopenable, status=%s", status)
	}
}

func TestReleaseKeepsProvedCrashes(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "lease.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	cfg := map[string]any{
		"pool_distributed": true,
		"check_semantics":  "detector",
		"wasm_check_hex":   "0061736d0100000001060160017e017f0302010007090105636865636b00000a0601040041010b",
	}
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: "camp-proof", CampaignType: "property", Status: "running",
		Title: "proof", BudgetRuns: 4, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	work, ok, err := svc.Claim(ctx, "worker-a", now)
	if err != nil || !ok {
		t.Fatalf("claim ok=%v err=%v", ok, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE fuzz_work_items SET hunt_proven_crashes=3 WHERE campaign_id=? AND id=?`,
		work.CampaignID, work.ItemID); err != nil {
		t.Fatal(err)
	}
	released, err := svc.ReleaseWorkLease(ctx, work.CampaignID, work.ItemID, "worker-a")
	if err != nil || !released {
		t.Fatalf("release released=%v err=%v", released, err)
	}
	var crashes int
	var status string
	if err := db.QueryRowContext(ctx, `SELECT status, COALESCE(hunt_proven_crashes,0) FROM fuzz_work_items WHERE campaign_id=? AND id=?`,
		work.CampaignID, work.ItemID).Scan(&status, &crashes); err != nil {
		t.Fatal(err)
	}
	if status != "pending" || crashes != 3 {
		t.Fatalf("after release status=%s crashes=%d", status, crashes)
	}
	if _, err := db.ExecContext(ctx, `UPDATE fuzz_work_items SET lease_until=?, status='leased', lease_owner='worker-a' WHERE campaign_id=? AND id=?`,
		now-10, work.CampaignID, work.ItemID); err != nil {
		t.Fatal(err)
	}
	n, err := svc.ReclaimExpiredLeases(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("reclaim n=%d", n)
	}
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(hunt_proven_crashes,0) FROM fuzz_work_items WHERE campaign_id=? AND id=?`,
		work.CampaignID, work.ItemID).Scan(&crashes); err != nil {
		t.Fatal(err)
	}
	if crashes != 3 {
		t.Fatalf("reclaim wiped crashes=%d", crashes)
	}
}

func containsAll(s string, parts ...string) bool {
	for _, p := range parts {
		if !stringsContains(s, p) {
			return false
		}
	}
	return true
}

func stringsContains(s, part string) bool {
	return len(part) == 0 || (len(s) >= len(part) && (s == part || len(s) > 0 && indexOf(s, part) >= 0))
}

func indexOf(s, part string) int {
	for i := 0; i+len(part) <= len(s); i++ {
		if s[i:i+len(part)] == part {
			return i
		}
	}
	return -1
}
