package main

import (
	"context"
	"path/filepath"
	"testing"

	"hackme/internal/store"
)

func TestBaselineDiffRejectsForeignOwner(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "baseline-owner.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec(`INSERT INTO fuzz_campaigns (id, campaign_type, status, title, owner_ref, config_json, created_at)
		VALUES ('head-own', 'property', 'completed', 'head', 'owner-a', '{}', 20),
		       ('base-foreign', 'property', 'completed', 'base', 'owner-b', '{}', 10)`)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{db: db}
	diff := a.buildReportBaselineDiff(context.Background(), "head-own", map[string]any{
		"base_campaign_id": "base-foreign",
	})
	if diff["available"] == true {
		t.Fatalf("foreign baseline must not open: %v", diff)
	}
}
