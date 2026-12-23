package poolfuzz

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"hackme/internal/store"
)

func TestWallClockCompleteWaitsForLeasedShard(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "wall.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	id := "hunt-wall-lease"
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "hunt", Title: "wall", Status: "running",
		BudgetRuns: 8, BudgetSeconds: 60,
		Config: map[string]any{"campaign_type": "hunt", "work_kind": "hunt_shard", "pool_distributed": true, "budget_hmc": 5.0},
	}); err != nil {
		t.Fatal(err)
	}
	started := time.Now().Unix() - 120
	if _, err := db.ExecContext(ctx, `UPDATE fuzz_campaigns SET started_at=? WHERE id=?`, started, id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='leased', lease_owner='worker-1', lease_until=? WHERE campaign_id=? AND input_n=1`,
		started+300, id); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	completed, err := svc.recomputeProgress(ctx, id, now)
	if err != nil {
		t.Fatal(err)
	}
	if completed {
		t.Fatal("wall clock completed while a shard was still leased")
	}
	var status, leased, pending string
	if err := db.QueryRowContext(ctx, `SELECT status FROM fuzz_campaigns WHERE id=?`, id).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "running" {
		t.Fatalf("status=%s, want running until the leased shard finishes", status)
	}
	if err := db.QueryRowContext(ctx, `SELECT status FROM fuzz_work_items WHERE campaign_id=? AND input_n=1`, id).Scan(&leased); err != nil {
		t.Fatal(err)
	}
	if leased != "leased" {
		t.Fatalf("leased shard status=%s", leased)
	}
	if err := db.QueryRowContext(ctx, `SELECT status FROM fuzz_work_items WHERE campaign_id=? AND input_n=2`, id).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != "cancelled" {
		t.Fatalf("unclaimed shard status=%s, want cancelled after the wall clock", pending)
	}
	if _, err := db.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='done', result_ok=1, lease_owner='', lease_until=0 WHERE campaign_id=? AND input_n=1`,
		id); err != nil {
		t.Fatal(err)
	}
	completed, err = svc.recomputeProgress(ctx, id, now+1)
	if err != nil {
		t.Fatal(err)
	}
	if !completed {
		t.Fatal("wall clock should complete after the leased shard finishes")
	}
}
