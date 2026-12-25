package poolfuzz

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"hackme/internal/store"
)

func TestPublicCampaignProgressHidesTitleAndFindings(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "progress-public.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	const id = "campaign-public-progress"
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "property", Title: "customer secret title", Status: "running",
		BudgetRuns: 4, Config: map[string]any{"pool_distributed": true},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO fuzz_findings (id, campaign_id, finding_type, severity, title, input_sha256, created_at)
		 VALUES ('f1', ?, 'native_crash', 'high', 'crash', 'aa', ?)`, id, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	pub, err := svc.CampaignProgress(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if pub["title"] == "customer secret title" {
		t.Fatalf("public progress leaked title: %v", pub["title"])
	}
	if _, ok := pub["findings"]; ok {
		t.Fatalf("public progress leaked findings: %v", pub["findings"])
	}
	owner, err := svc.CampaignProgressOwner(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if owner["title"] != "customer secret title" {
		t.Fatalf("owner progress title=%v", owner["title"])
	}
}
