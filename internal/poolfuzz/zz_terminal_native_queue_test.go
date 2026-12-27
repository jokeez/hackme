package poolfuzz

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"hackme/internal/store"
)

func TestTerminalCampaignIgnoresLeftoverNativeQueueRows(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "term-native.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db, Settler: &spySettler{}}
	ctx := context.Background()
	id := "term-native"
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "property", Status: "completed", BudgetRuns: 1,
		Config: map[string]any{"pool_distributed": true, "escrow_split": "50_50"},
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if _, err := db.ExecContext(ctx,
		`INSERT INTO fuzz_native_queue(finding_id, campaign_id, input_sha256, input_bytes, status, created_at, updated_at)
		 VALUES ('f-term', ?, 'abc', x'00', 'pending', ?, ?)`, id, now, now); err != nil {
		t.Fatal(err)
	}
	n, err := svc.countOpenNativeWork(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("terminal campaign counted leftover native queue rows: %d", n)
	}
	prog, err := svc.CampaignProgress(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := prog["native_pending"].(int); got != 0 {
		t.Fatalf("progress native_pending=%v want 0 on terminal campaign", prog["native_pending"])
	}
	ok, err := svc.escrowClearToFinalize(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("leftover native queue rows on a completed campaign must not block escrow finalize")
	}
}

func TestRunningCampaignStillCountsNativeQueue(t *testing.T) {
	svc, _ := nativePendingTestSvc(t, "live-native")
	ctx := context.Background()
	now := time.Now().Unix()
	if _, err := svc.DB.ExecContext(ctx,
		`INSERT INTO fuzz_native_queue(finding_id, campaign_id, input_sha256, input_bytes, status, created_at, updated_at)
		 VALUES ('f-live', 'live-native', 'abc', x'00', 'pending', ?, ?)`, now, now); err != nil {
		t.Fatal(err)
	}
	n, err := svc.countOpenNativeWork(ctx, "live-native")
	if err != nil {
		t.Fatal(err)
	}
	if n < 1 {
		t.Fatal("running campaign must still count pending native queue rows")
	}
}
