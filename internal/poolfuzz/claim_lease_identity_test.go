package poolfuzz

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"hackme/internal/store"
)

func TestClaimReturnsTheShardJustLeased(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "claim-id.db"))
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
	id := "camp-claim-identity"
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "property", Status: "running",
		Title: "claim-identity", BudgetRuns: 4, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	var highID int64
	if err := db.QueryRowContext(ctx, `SELECT MAX(id) FROM fuzz_work_items WHERE campaign_id=?`, id).Scan(&highID); err != nil {
		t.Fatal(err)
	}
	// Same worker already holds a higher id touched in this second. The old
	// lookup returned that row and left the newly leased lower id stranded.
	if _, err := db.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='leased', lease_owner='w1', lease_until=?, updated_at=? WHERE id=?`,
		now+60, now, highID); err != nil {
		t.Fatal(err)
	}
	work, ok, err := svc.claimOnePendingInCampaign(ctx, "w1", id, now)
	if err != nil || !ok {
		t.Fatalf("claim ok=%v err=%v", ok, err)
	}
	if work.ItemID == highID {
		t.Fatalf("claim returned already-held item %d", highID)
	}
	var owner, status string
	if err := db.QueryRowContext(ctx,
		`SELECT lease_owner, status FROM fuzz_work_items WHERE id=?`, work.ItemID).Scan(&owner, &status); err != nil {
		t.Fatal(err)
	}
	if owner != "w1" || status != "leased" {
		t.Fatalf("claimed item %d owner=%s status=%s", work.ItemID, owner, status)
	}
	var leased int
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM fuzz_work_items WHERE campaign_id=? AND status='leased' AND lease_owner='w1'`,
		id).Scan(&leased); err != nil {
		t.Fatal(err)
	}
	if leased != 2 {
		t.Fatalf("leased=%d want 2", leased)
	}
}

func TestClaimPrefersOlderPendingAfterRequeue(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "claim-order.db"))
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
	id := "camp-claim-order"
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "property", Status: "running",
		Title: "claim-order", BudgetRuns: 3, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	var lowID, nextID int64
	if err := db.QueryRowContext(ctx, `SELECT MIN(id) FROM fuzz_work_items WHERE campaign_id=?`, id).Scan(&lowID); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx,
		`SELECT MIN(id) FROM fuzz_work_items WHERE campaign_id=? AND id>?`, id, lowID).Scan(&nextID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx,
		`UPDATE fuzz_work_items SET updated_at=?, last_error='lease_churn_requeued' WHERE id=?`,
		now+5, lowID); err != nil {
		t.Fatal(err)
	}
	work, ok, err := svc.claimOnePendingInCampaign(ctx, "w2", id, now+6)
	if err != nil || !ok {
		t.Fatalf("claim ok=%v err=%v", ok, err)
	}
	if work.ItemID != nextID {
		t.Fatalf("claimed %d want older pending %d; requeued low id must not starve the queue", work.ItemID, nextID)
	}
}
