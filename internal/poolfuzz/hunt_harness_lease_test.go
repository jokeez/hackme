package poolfuzz

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"hackme/internal/hunt"
	"hackme/internal/store"
)

func TestWorkerMayFetchHuntHarnessLeaseGate(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "lease-gate.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	hash := "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	id := "lease-gate-camp"
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "hunt", Status: "running", BudgetRuns: 1,
		Config: map[string]any{
			"pool_distributed": true, "work_kind": "hunt_shard", "campaign_type": "hunt",
			"hunt_source": "catalog", "upstream_target_id": "jsmn", "harness_hash": hash,
			"iterations_per_shard": 2, "max_input_bytes": 256,
		},
	}); err != nil {
		t.Fatal(err)
	}
	hunt.SetHarnessObjectDir("")
	t.Cleanup(func() { hunt.SetHarnessObjectDir("") })
	if err := hunt.PutHarnessArtifact(ctx, db, hash, []byte("gate-harness"), "catalog"); err != nil {
		t.Fatal(err)
	}
	_ = svc.EnsureWorkItems(ctx, id, time.Now().Unix())
	now := time.Now().Unix()
	ok, err := svc.WorkerMayFetchHuntHarness(ctx, "w1", id, 1, hash, now)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("fetch without lease must fail")
	}
	work, claimed, err := svc.Claim(ctx, "w1", now)
	if err != nil {
		t.Fatal(err)
	}
	if !claimed {
		t.Fatal("expected claim")
	}
	ok, err = svc.WorkerMayFetchHuntHarness(ctx, "w1", id, work.ItemID, hash, now)
	if err != nil || !ok {
		t.Fatalf("matching lease want allow ok=%v err=%v", ok, err)
	}
	ok, err = svc.WorkerMayFetchHuntHarness(ctx, "w1", id, work.ItemID, "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff", now)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("wrong hash must fail")
	}
	ok, err = svc.WorkerMayFetchHuntHarness(ctx, "other-worker", id, work.ItemID, hash, now)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("other worker must fail")
	}
	ok, err = svc.WorkerMayFetchHuntHarness(ctx, "w1", id, work.ItemID, hash, workLeaseUntil(t, svc, id, work.ItemID)+1)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("expired lease must fail")
	}
}

func workLeaseUntil(t *testing.T, svc *Service, campaignID string, itemID int64) int64 {
	t.Helper()
	var until int64
	if err := svc.DB.QueryRow(`SELECT lease_until FROM fuzz_work_items WHERE campaign_id=? AND id=?`, campaignID, itemID).Scan(&until); err != nil {
		t.Fatal(err)
	}
	return until
}

func TestLeaseBoundHarnessFetchURL(t *testing.T) {
	got := LeaseBoundHarnessFetchURL("/api/fuzz/pool/hunt/harness/abcd1234", "camp-1", "w1", 9)
	if got != "/api/fuzz/pool/hunt/harness/abcd1234?campaign_id=camp-1&item_id=9&worker_id=w1" &&
		got != "/api/fuzz/pool/hunt/harness/abcd1234?campaign_id=camp-1&worker_id=w1&item_id=9" {
		t.Fatalf("got %q", got)
	}
}
