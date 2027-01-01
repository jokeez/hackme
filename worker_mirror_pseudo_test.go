package main

import "testing"

func TestCoordinatorWorkerRowFromStatsFindsPublicPseudonym(t *testing.T) {
	wid := "worker-kapa-pc"
	key := publicWorkerPseudoKey(wid)
	if key == "" || key == wid {
		t.Fatalf("pseudo key=%q", key)
	}
	ws := map[string]any{
		"workers_keys": "pseudonym_v1",
		"workers": map[string]any{
			key: map[string]any{
				"hashrate_gh_s":  6.54,
				"last_seen_unix": float64(1_800_000_000),
				"online":         true,
			},
		},
	}
	row, ok := coordinatorWorkerRowFromStats(ws, wid)
	if !ok {
		t.Fatal("local worker-kapa-pc must resolve to the public work/stats card")
	}
	if parseAnyFloat(row["hashrate_gh_s"]) < 6.5 {
		t.Fatalf("hashrate_gh_s=%v want coordinator card ~6.54, not a miss that falls back to local measured", row["hashrate_gh_s"])
	}
}
