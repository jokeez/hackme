package main

import "testing"

func TestRedactPublicGlobalNetworkPart(t *testing.T) {
	part := map[string]any{
		"active_rigs": []any{
			map[string]any{"worker_id": "rig-secret", "name": "office", "ip": "203.0.113.9", "hashrate_gh_s": 1.2},
		},
		"top_miners": []string{"HMC-rig-secret"},
	}
	redactPublicGlobalNetworkPart(part)
	if part["top_miners"] != nil {
		t.Fatalf("top_miners = %#v", part["top_miners"])
	}
	if part["workers_keys"] != "pseudonym_v1" {
		t.Fatalf("workers_keys = %#v", part["workers_keys"])
	}
	rows := part["active_rigs"].([]any)
	row := rows[0].(map[string]any)
	if row["ip"] != "" {
		t.Fatalf("ip leaked: %#v", row["ip"])
	}
	if row["worker_id"] == "rig-secret" || row["name"] == "office" {
		t.Fatalf("raw rig identity leaked: %#v", row)
	}
}
