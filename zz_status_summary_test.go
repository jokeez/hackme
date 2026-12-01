package main

import "testing"

func TestMergeCampaignStatusKeepsRunsDone(t *testing.T) {
	prev := map[string]any{"runs_done": 12, "edges": 4}
	got := mergeCampaignStatusSummary(prev, map[string]any{"note": "tick"}, "running")
	if got["runs_done"] != 12 || got["edges"] != 4 {
		t.Fatalf("running update wiped runtime: %#v", got)
	}
	if got["note"] != "tick" {
		t.Fatalf("overlay missing: %#v", got)
	}
	cancelled := mergeCampaignStatusSummary(prev, map[string]any{"runs_done": 1}, "cancelled")
	if cancelled["runs_done"] != 1 || cancelled["edges"] != nil {
		t.Fatalf("cancelled may replace the summary, got %#v", cancelled)
	}
}
