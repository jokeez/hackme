package poolfuzz

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hackme/internal/fuzzengine"
	"hackme/internal/hunt"
	"hackme/internal/store"
)

func TestAcceptResearchCorpusDeltaRejectsLeaseExpiredDuringReplay(t *testing.T) {
	svc, id, itemID := researchDeltaHuntCamp(t)
	ctx := context.Background()
	leaseWorkItemForTest(t, ctx, svc.DB, id, itemID, "w1")
	prev := researchCrashReplayer
	t.Cleanup(func() { researchCrashReplayer = prev })
	researchCrashReplayer = func(ctx context.Context, s *Service, campaignID string, cfg map[string]any, input []byte) (bool, string, error) {
		if _, err := s.DB.ExecContext(ctx, `UPDATE fuzz_work_items SET lease_until=? WHERE campaign_id=? AND id=?`, time.Now().Unix()-5, campaignID, itemID); err != nil {
			t.Fatal(err)
		}
		return true, "hunt_crash:heap-buffer-overflow", nil
	}
	_, err := svc.AcceptResearchCorpusDelta(ctx, ResearchCorpusDeltaRequest{
		WorkerID: "w1", CampaignID: id, ItemID: itemID, Namespace: "research:jsmn",
		MinerAddr: "HMC-test",
		Crashes:   [][]byte{[]byte("crash-input-expired")},
	})
	if err == nil || !strings.Contains(err.Error(), "active lease") {
		t.Fatalf("want active lease after replay, got %v", err)
	}
	var findings int
	_ = svc.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_findings WHERE campaign_id=?`, id).Scan(&findings)
	if findings != 0 {
		t.Fatalf("expired lease must not insert findings, got %d", findings)
	}
}

func TestAcceptResearchCorpusDeltaRejectsLeaseExpiredBeforeSeedPersist(t *testing.T) {
	svc, id, itemID := researchDeltaHuntCamp(t)
	ctx := context.Background()
	leaseWorkItemForTest(t, ctx, svc.DB, id, itemID, "w1")
	prev := researchWorkHook
	t.Cleanup(func() { researchWorkHook = prev })
	researchWorkHook = func() {
		if _, err := svc.DB.ExecContext(ctx, `UPDATE fuzz_work_items SET lease_until=? WHERE campaign_id=? AND id=?`, time.Now().Unix()-5, id, itemID); err != nil {
			t.Fatal(err)
		}
	}
	_, err := svc.AcceptResearchCorpusDelta(ctx, ResearchCorpusDeltaRequest{
		WorkerID: "w1", CampaignID: id, ItemID: itemID, Namespace: "research:jsmn",
		Seeds: []fuzzengine.PoolCorpusSeed{{InputBytes: []byte("late-unit"), Energy: 2}},
	})
	if err == nil || !strings.Contains(err.Error(), "active lease") {
		t.Fatalf("want active lease before seed persist, got %v", err)
	}
	campSeeds, lerr := svc.loadPoolCorpusSeeds(ctx, id, 64)
	if lerr != nil {
		t.Fatal(lerr)
	}
	if len(campSeeds) != 0 {
		t.Fatalf("expired lease must not write campaign corpus, got %d", len(campSeeds))
	}
}

func TestCatalogPublishRejectsLeaseExpiredBeforeWrite(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HACKME_REPO_ROOT", dir)
	db, err := store.Open(filepath.Join(dir, "catalog-lease.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	cfg := map[string]any{
		"campaign_type":      "hunt",
		"hunt_source":        "catalog",
		"upstream_target_id": "mpack",
		"pool_distributed":   true,
		"work_kind":          "hunt_shard",
	}
	if err := svc.RegisterCampaign(ctx, Campaign{ID: "cat-lease", CampaignType: "hunt", Status: "running", BudgetRuns: 1, Config: cfg}); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureWorkItems(ctx, "cat-lease", time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	var itemID int64
	if err := db.QueryRowContext(ctx, `SELECT id FROM fuzz_work_items WHERE campaign_id=?`, "cat-lease").Scan(&itemID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if _, err := db.ExecContext(ctx, `UPDATE fuzz_work_items SET status='leased', lease_owner=?, lease_until=? WHERE id=?`, "w1", now+60, itemID); err != nil {
		t.Fatal(err)
	}
	prev := researchWorkHook
	t.Cleanup(func() { researchWorkHook = prev })
	researchWorkHook = func() {
		if _, err := db.ExecContext(ctx, `UPDATE fuzz_work_items SET lease_until=? WHERE id=?`, time.Now().Unix()-5, itemID); err != nil {
			t.Fatal(err)
		}
	}
	_, err = svc.AccountCatalogLeaseSeeds(ctx, "w1", "cat-lease", itemID, []fuzzengine.PoolCorpusSeed{
		{InputBytes: []byte("grown-after-expiry"), Energy: 2},
	})
	if err == nil || !strings.Contains(err.Error(), "active lease") {
		t.Fatalf("want active lease before catalog write, got %v", err)
	}
}

func TestNoteLeaseProvenPersistRequiresUnexpiredLease(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "proven-exp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := &Service{DB: db}
	ctx := context.Background()
	cid := "camp-proven-exp"
	_, err = db.Exec(`INSERT INTO fuzz_campaigns(id, campaign_type, title, status, config_json, created_at)
		VALUES(?,?,?,?,?,1)`, cid, "hunt", "t", "running", `{"work_kind":"hunt_shard"}`)
	if err != nil {
		t.Fatal(err)
	}
	res, err := db.Exec(`INSERT INTO fuzz_work_items(campaign_id, input_n, status, lease_owner, lease_until, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?)`, cid, 1, "leased", "alice", time.Now().Unix()-5, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	itemID, _ := res.LastInsertId()
	svc.noteLeaseProvenPersist(ctx, cid, itemID, "alice", 3, 4, 1, hunt.EngineLibFuzzer, "libfuzzer")
	var edges, seeds, crashes int
	_ = db.QueryRow(`SELECT hunt_proven_edges, hunt_proven_seeds, hunt_proven_crashes FROM fuzz_work_items WHERE id=?`, itemID).
		Scan(&edges, &seeds, &crashes)
	if edges != 0 || seeds != 0 || crashes != 0 {
		t.Fatalf("expired lease must not stamp proven counters: edges=%d seeds=%d crashes=%d", edges, seeds, crashes)
	}
}
