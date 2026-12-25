package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRedactPublicActiveRigsPseudonymizesIDs(t *testing.T) {
	out := map[string]any{
		"active_rigs": []any{
			map[string]any{"worker_id": "worker-alice-laptop", "name": "worker-alice-laptop", "hashrate_gh_s": 1.5, "ip": "203.0.113.7", "payout_address": "HMC-abc"},
			map[string]any{"worker_id": "", "name": "x"},
		},
	}
	redactPublicActiveRigs(out)
	raw, _ := json.Marshal(out)
	s := string(raw)
	if strings.Contains(s, "alice") || strings.Contains(s, "203.0.113.7") || strings.Contains(s, "payout_address") {
		t.Fatalf("raw id, ip, or payout address leaked: %s", s)
	}
	rows := out["active_rigs"].([]any)
	if len(rows) != 1 {
		t.Fatalf("empty worker_id row must be dropped, got %d rows", len(rows))
	}
	row := rows[0].(map[string]any)
	want := publicWorkerKey("worker-alice-laptop")
	if row["worker_id"] != want || row["name"] != want {
		t.Fatalf("want pseudonym %s, got %v", want, row)
	}
	if row["hashrate_gh_s"] != 1.5 {
		t.Fatalf("non-identifying fields must stay: %v", row)
	}
}

func TestPublicCoordinatorStatsOmitsSignerAndModulus(t *testing.T) {
	out := map[string]any{
		"last_signed_miner_address": "HMC-0123456789abcdef",
		"target_mod":                uint64(99),
		"next_nonce":                uint64(7),
		"pool_hashrate_gh_s":        1.25,
		"workers_online":            3,
	}
	redactPublicCoordinatorWorkStats(out)
	if _, ok := out["last_signed_miner_address"]; ok {
		t.Fatal("public coordinator stats must not publish last_signed_miner_address")
	}
	if _, ok := out["target_mod"]; ok {
		t.Fatal("public coordinator stats must not publish target_mod")
	}
	if _, ok := out["next_nonce"]; ok {
		t.Fatal("public coordinator stats must not publish next_nonce")
	}
	if out["pool_hashrate_gh_s"] != 1.25 || out["workers_online"] != 3 {
		t.Fatalf("public board fields must stay: %#v", out)
	}
}
