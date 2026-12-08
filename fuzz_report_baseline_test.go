package main

import (
	"context"
	"path/filepath"
	"testing"

	"hackme/internal/store"
)

func TestBaselineUsesPreviousCampaignOnTheSameTarget(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "report.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	insert := func(id, owner, cfg string, created int64) {
		t.Helper()
		_, err := db.Exec(`INSERT INTO fuzz_campaigns (id, campaign_type, status, title, owner_ref, config_json, created_at)
			VALUES (?, 'property', 'completed', ?, ?, ?, ?)`, id, id, owner, cfg, created)
		if err != nil {
			t.Fatal(err)
		}
	}
	insertFinding := func(id, camp, kind, title, sha string) {
		t.Helper()
		_, err := db.Exec(`INSERT INTO fuzz_findings (id, campaign_id, finding_type, severity, title, input_sha256, created_at)
			VALUES (?, ?, ?, 'high', ?, ?, 1)`, id, camp, kind, title, sha)
		if err != nil {
			t.Fatal(err)
		}
	}
	wasm := `{"wasm_sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`
	insert("older", "HMC-owner", wasm, 100)
	insert("probe-same", "HMC-owner", wasm, 160)
	insert("head", "HMC-owner", wasm, 200)
	insert("other-owner", "HMC-other", wasm, 150)
	insert("other-target", "HMC-owner", `{"upstream_target_id":"other"}`, 180)
	insertFinding("f-old", "older", "crash", "old trap", "aa")
	insertFinding("f-new", "head", "crash", "new trap", "bb")
	insertFinding("f-other", "other-owner", "crash", "foreign", "cc")

	a := &app{db: db}
	diff := a.buildReportBaselineDiff(context.Background(), "head", map[string]any{
		"wasm_sha256": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	})
	if diff["available"] != true || diff["stub"] != false {
		t.Fatalf("diff=%v", diff)
	}
	if diff["base_campaign_id"] != "older" {
		t.Fatalf("base=%v", diff["base_campaign_id"])
	}
	if diff["matched_by"] != "wasm_sha256" {
		t.Fatalf("matched_by=%v", diff["matched_by"])
	}
	if diff["new_count"] != 1 || diff["closed_count"] != 1 {
		t.Fatalf("new=%v closed=%v", diff["new_count"], diff["closed_count"])
	}

	unnamed := a.buildReportBaselineDiff(context.Background(), "head", map[string]any{})
	// head's stored config still has the wasm hash, so the lookup uses the row,
	// not the empty cfg argument. Pass a campaign with no lineage by using a
	// freshly inserted row.
	insert("blank", "", `{}`, 300)
	blank := a.buildReportBaselineDiff(context.Background(), "blank", map[string]any{})
	if blank["available"] == true {
		t.Fatalf("empty owner must not borrow another campaign: %v", blank)
	}
	if unnamed["base_campaign_id"] != "older" {
		t.Fatalf("stored wasm still matches older, got %v", unnamed["base_campaign_id"])
	}
}
