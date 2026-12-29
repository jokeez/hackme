package poolfuzz

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hackme/internal/hunt"
	"hackme/internal/store"
)

func TestPrivateRepoHuntClaimOmitsPinAndSourceRel(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "priv-claim.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	hash := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	cfg := map[string]any{
		"pool_distributed":     true,
		"work_kind":            "hunt_shard",
		"campaign_type":        "hunt",
		"hunt_source":          "inventory",
		"hunt_private_repo":    true,
		"hunt_git_url":         "https://git.example.invalid/customer/private.git",
		"hunt_pin_path":        "/var/lib/hackme/hunt-repos/private-customer",
		"hunt_source_rel":      "fuzz/secret_target.c",
		"upstream_target_id":   "inv_private_target",
		"harness_hash":         hash,
		"iterations_per_shard": 2,
		"max_input_bytes":      256,
		"depth_tier":           "oss_cve",
		"check_semantics":      "native_crash",
	}
	id := "priv-claim-camp"
	if err := svc.RegisterCampaign(ctx, Campaign{ID: id, CampaignType: "hunt", Status: "running", BudgetRuns: 1, Config: cfg}); err != nil {
		t.Fatal(err)
	}
	hunt.SetHarnessObjectDir("")
	t.Cleanup(func() { hunt.SetHarnessObjectDir("") })
	if err := hunt.PutHarnessArtifact(ctx, db, hash, []byte("private-harness-blob"), "inventory"); err != nil {
		t.Fatal(err)
	}
	_ = svc.EnsureWorkItems(ctx, id, time.Now().Unix())
	work, ok, err := svc.Claim(ctx, "priv-worker", time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("expected claim")
	}
	if work.HuntPinPath != "" {
		t.Fatalf("private claim leaked pin path %q", work.HuntPinPath)
	}
	if work.HuntSourceRel != "" {
		t.Fatalf("private claim leaked source_rel %q", work.HuntSourceRel)
	}
	if work.HarnessHash != hash {
		t.Fatalf("harness hash=%q", work.HarnessHash)
	}
	stored, err := svc.CampaignConfig(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"hunt_pin_path", "hunt_git_url", "hunt_source_rel", "hunt_inventory_root", "hunt_inventory_path"} {
		if _, ok := stored[key]; ok {
			t.Fatalf("coordinator stored %s: %#v", key, stored[key])
		}
	}
}

func TestCatalogHuntClaimOmitsRepoPaths(t *testing.T) {
	cfg := map[string]any{"hunt_source": "catalog", "upstream_target_id": "jsmn"}
	if !hunt.WorkerClaimOmitsRepoPaths(cfg) {
		t.Fatal("catalog claim must omit repo paths")
	}
}

func TestInventoryHuntClaimOmitsPinGitAndSourceRel(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "inv-claim.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	hash := "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
	cfg := map[string]any{
		"pool_distributed":     true,
		"work_kind":            "hunt_shard",
		"campaign_type":        "hunt",
		"hunt_source":          "inventory",
		"hunt_git_url":         "https://git.example.invalid/customer/publicish.git",
		"hunt_pin_path":        "/var/lib/hackme/hunt-repos/inventory-customer",
		"hunt_source_rel":      "fuzz/target.c",
		"hunt_inventory_root":  "/var/lib/hackme/hunt-repos/inventory-customer",
		"upstream_target_id":   "inv_target",
		"harness_hash":         hash,
		"iterations_per_shard": 2,
		"max_input_bytes":      256,
		"depth_tier":           "oss_cve",
		"check_semantics":      "native_crash",
	}
	id := "inv-claim-camp"
	if err := svc.RegisterCampaign(ctx, Campaign{ID: id, CampaignType: "hunt", Status: "running", BudgetRuns: 1, Config: cfg}); err != nil {
		t.Fatal(err)
	}
	hunt.SetHarnessObjectDir("")
	t.Cleanup(func() { hunt.SetHarnessObjectDir("") })
	if err := hunt.PutHarnessArtifact(ctx, db, hash, []byte("inventory-harness-blob"), "inventory"); err != nil {
		t.Fatal(err)
	}
	_ = svc.EnsureWorkItems(ctx, id, time.Now().Unix())
	work, ok, err := svc.Claim(ctx, "inv-worker", time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("expected claim")
	}
	if work.HuntPinPath != "" || work.HuntSourceRel != "" {
		t.Fatalf("inventory claim leaked pin=%q source_rel=%q", work.HuntPinPath, work.HuntSourceRel)
	}
	if work.HarnessHash != hash {
		t.Fatalf("harness hash=%q", work.HarnessHash)
	}
}

func TestListPublicCampaignsHidesPrivateRepoHunt(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "priv-list.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	id := "campaign-private-listed"
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "hunt", Title: "Secret customer repo", Status: "running",
		BudgetRuns: 8, Config: map[string]any{
			"pool_distributed":  true,
			"budget_hmc":        20.0,
			"hunt_source":       "inventory",
			"hunt_private_repo": true,
			"hunt_git_url":      "https://git.example.invalid/customer/private.git",
			"harness_hash":      "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc",
		},
	}); err != nil {
		t.Fatal(err)
	}
	items, err := svc.ListPublicCampaigns(ctx, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if toStringAny(it["id"]) == id {
			t.Fatalf("private repo hunt listed: %+v", it)
		}
		for _, leak := range []string{"git.example.invalid", "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc", "Secret customer repo"} {
			if got, _ := it["title"].(string); got == leak {
				t.Fatalf("list leaked %q", leak)
			}
		}
	}
	if IsPublicProgressVisible("running", id, "Secret customer repo", "HMC-x", map[string]any{
		"pool_distributed": true, "hunt_source": "inventory",
	}) {
		t.Fatal("private repo progress must stay off the public filter")
	}
}

func TestListPublicCampaignsKeepsPublicBehindPrivateWindow(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "priv-window.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	now := time.Now().Unix()
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: "campaign-public-older", CampaignType: "hunt", Title: "Public catalog Hunt", Status: "running",
		BudgetRuns: 8, Config: map[string]any{
			"pool_distributed": true, "budget_hmc": 20.0, "hunt_source": "catalog",
			"upstream_target_id": "jsmn",
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE fuzz_campaigns SET created_at=? WHERE id=?`, now-10, "campaign-public-older"); err != nil {
		t.Fatal(err)
	}
	// limit*4 used to be 8 when asking for 2 public rows. Nine newer private
	// hunts would fill that window and hide the older public catalog campaign.
	for i := 0; i < 9; i++ {
		id := "campaign-private-newer-" + string(rune('a'+i))
		if err := svc.RegisterCampaign(ctx, Campaign{
			ID: id, CampaignType: "hunt", Title: "Secret customer repo", Status: "running",
			BudgetRuns: 8, Config: map[string]any{
				"pool_distributed": true, "budget_hmc": 20.0,
				"hunt_source": "inventory", "hunt_private_repo": true,
			},
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `UPDATE fuzz_campaigns SET created_at=? WHERE id=?`, now+int64(i), id); err != nil {
			t.Fatal(err)
		}
	}
	items, err := svc.ListPublicCampaigns(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, it := range items {
		if toStringAny(it["id"]) == "campaign-public-older" {
			found = true
		}
		if strings.Contains(toStringAny(it["id"]), "private-newer") {
			t.Fatalf("private hunt listed: %+v", it)
		}
	}
	if !found {
		t.Fatalf("older public catalog hunt missing behind private window: %+v", items)
	}
}

func TestHireHuntClaimOmitsPinGitAndSourceRel(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "hire-claim.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	hash := "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	cfg := map[string]any{
		"pool_distributed":     true,
		"work_kind":            "hunt_shard",
		"campaign_type":        "hunt",
		"hunt_package":         "hunt_harness",
		"hunt_hire":            true,
		"hunt_source":          "inventory",
		"hunt_private_repo":    true,
		"hunt_git_url":         "https://git.example.invalid/customer/private.git",
		"hunt_pin_path":        "/var/lib/hackme/hunt-repos/hire-customer",
		"hunt_source_rel":      "fuzz/secret_target.c",
		"hunt_inventory_root":  "/var/lib/hackme/hunt-repos/hire-customer",
		"hunt_target_desc":     "secret parser",
		"upstream_target_id":   "inv_hire_target",
		"harness_hash":         hash,
		"iterations_per_shard": 2,
		"max_input_bytes":      256,
		"depth_tier":           "oss_cve",
		"check_semantics":      "native_crash",
	}
	id := "hire-claim-camp"
	if err := svc.RegisterCampaign(ctx, Campaign{ID: id, CampaignType: "hunt", Status: "running", BudgetRuns: 1, Config: cfg}); err != nil {
		t.Fatal(err)
	}
	hunt.SetHarnessObjectDir("")
	t.Cleanup(func() { hunt.SetHarnessObjectDir("") })
	if err := hunt.PutHarnessArtifact(ctx, db, hash, []byte("hire-harness-blob"), "hire"); err != nil {
		t.Fatal(err)
	}
	_ = svc.EnsureWorkItems(ctx, id, time.Now().Unix())
	work, ok, err := svc.Claim(ctx, "hire-worker", time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("expected claim")
	}
	if work.HuntPinPath != "" || work.HuntSourceRel != "" {
		t.Fatalf("hire claim leaked pin=%q source_rel=%q", work.HuntPinPath, work.HuntSourceRel)
	}
	stored, err := svc.CampaignConfig(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"hunt_pin_path", "hunt_git_url", "hunt_source_rel", "hunt_inventory_root", "hunt_target_desc"} {
		if _, ok := stored[key]; ok {
			t.Fatalf("coordinator stored %s", key)
		}
	}
}
