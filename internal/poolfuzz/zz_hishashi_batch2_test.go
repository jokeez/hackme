package poolfuzz

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"hackme/internal/store"
)

func TestLeaseChurnDoesNotFinalizeShortBudgetAtBirth(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "churn.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := &Service{DB: db}
	ctx := context.Background()
	now := time.Now().Unix()
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: "scan-short", CampaignType: "property", Status: "running",
		OwnerRef: "customer:scan", BudgetRuns: 8, BudgetSeconds: 900,
		Config: map[string]any{"pool_distributed": true},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE fuzz_campaigns SET started_at=? WHERE id=?`, now, "scan-short"); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureWorkItems(ctx, "scan-short", now); err != nil {
		t.Fatal(err)
	}
	ok, err := svc.campaignLeaseChurnMayFinalize(ctx, "scan-short", now)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("short-budget campaign must not be force-completable at birth")
	}
}

func TestEnsureWorkItemsCapsQueueDepth(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "queue.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := &Service{DB: db}
	ctx := context.Background()
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: "deep-queue", CampaignType: "property", Status: "running",
		OwnerRef: "customer:q", BudgetRuns: 400,
		Config: map[string]any{"pool_distributed": true, "queue_depth": 10000},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM fuzz_work_items WHERE campaign_id=?`, "deep-queue"); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureWorkItems(ctx, "deep-queue", time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM fuzz_work_items WHERE campaign_id=?`, "deep-queue").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n > 128 {
		t.Fatalf("queue_depth planted 10000 created %d rows", n)
	}
}

func TestRegisterCampaignOverwritesSpoofedOwnerRef(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "owner.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := &Service{DB: db}
	ctx := context.Background()
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: "spoof-owner", CampaignType: "property", Status: "running",
		OwnerRef: "customer:attacker", BudgetRuns: 1,
		Config: map[string]any{"pool_distributed": true, "owner_ref": "customer:victim", "corpus_persist": true},
	}); err != nil {
		t.Fatal(err)
	}
	cfg, err := svc.CampaignConfig(ctx, "spoof-owner")
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg["owner_ref"]; got != "customer:attacker" {
		t.Fatalf("config owner_ref = %v", got)
	}
}

func TestNativePendingBlocksFinalize(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "native.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := &Service{DB: db}
	ctx := context.Background()
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: "native-camp", CampaignType: "property", Status: "running",
		OwnerRef: "customer:n", BudgetRuns: 1,
		Config: map[string]any{"pool_distributed": true, "bounty_requires_native": true},
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureWorkItems(ctx, "native-camp", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE fuzz_work_items SET status='done', settle_finding_status='native_pending' WHERE campaign_id=?`, "native-camp"); err != nil {
		t.Fatal(err)
	}
	ok, err := svc.escrowClearToFinalize(ctx, "native-camp")
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("native_pending finding must block escrow finalize")
	}
}
