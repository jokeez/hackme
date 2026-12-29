package main

import "testing"

func TestApplyPoolHashratePrefersDeliveredOverRigDisplaySum(t *testing.T) {
	network := map[string]any{
		"active_rigs": []any{
			map[string]any{"hashrate_gh_s": 6.5},
			map[string]any{"hashrate_gh_s": 0.3},
			map[string]any{"hashrate_gh_s": 0.3},
			map[string]any{"hashrate_gh_s": 0.3},
		},
	}
	work := map[string]any{
		"pool_hashrate_gh_s":           0.09,
		"pool_hashrate_gh_s_delivered": 0.09,
		"pool_hashrate_gh_s_device":    7.4,
		"pool_hashrate_kind":           "delivered_verified_shares_10m",
	}
	applyPoolHashrateToNetwork(network, work)
	gh := parseAnyFloat(network["pool_hashrate_gh_s"])
	if gh < 0.08 || gh > 0.1 {
		t.Fatalf("network pool_hashrate_gh_s=%v want delivered ~0.09, not rig/device display", gh)
	}
	if parseAnyFloat(network["pool_hashrate_gh_s_device"]) < 7 {
		t.Fatalf("device Σ must stay visible, got %v", network["pool_hashrate_gh_s_device"])
	}
	if parseAnyFloat(network["global_hashrate_th_s"]) > 0.001 {
		t.Fatalf("global_hashrate_th_s=%v inflated by board display", network["global_hashrate_th_s"])
	}
}

func TestApplyPoolHashrateDoesNotPublishDeviceOrRigSumWhenDeliveredUnavailable(t *testing.T) {
	network := map[string]any{
		"active_rigs": []any{
			map[string]any{"hashrate_gh_s": 6.5},
			map[string]any{"hashrate_gh_s": 0.3},
			map[string]any{"hashrate_gh_s": 0.3},
		},
	}
	work := map[string]any{
		"pool_hashrate_gh_s":        0.0,
		"pool_hashrate_gh_s_device": 7.4,
		"pool_hashrate_kind":        "delivered_unavailable",
	}
	applyPoolHashrateToNetwork(network, work)
	if gh := parseAnyFloat(network["pool_hashrate_gh_s"]); gh > 0 {
		t.Fatalf("network pool_hashrate_gh_s=%v want unavailable, not board/device or rig Σ", gh)
	}
	if parseAnyFloat(network["pool_hashrate_gh_s_device"]) < 7 {
		t.Fatalf("device Σ must stay visible, got %v", network["pool_hashrate_gh_s_device"])
	}
	if th := parseAnyFloat(network["global_hashrate_th_s"]); th > 0 {
		t.Fatalf("global_hashrate_th_s=%v must stay unavailable, not board display", th)
	}
}

func TestApplyPoolHashrateIgnoresBoardHeadlineWithoutDeliveredKind(t *testing.T) {
	network := map[string]any{
		"active_rigs": []any{
			map[string]any{"hashrate_gh_s": 6.5},
		},
	}
	work := map[string]any{
		"pool_hashrate_gh_s":        7.4,
		"pool_hashrate_gh_s_device": 7.4,
		"pool_hashrate_kind":        "board_device_sum",
	}
	applyPoolHashrateToNetwork(network, work)
	if gh := parseAnyFloat(network["pool_hashrate_gh_s"]); gh > 0 {
		t.Fatalf("network pool_hashrate_gh_s=%v must not follow board_device_sum headline", gh)
	}
}
