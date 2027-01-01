package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNetworkStatsFromCoordinatorWorkUsesOnlineMiners(t *testing.T) {
	ws := map[string]any{
		"workers_online":               32,
		"miners":                       32,
		"workers_count":                40, // stale map size must not inflate online count
		"pool_hashrate_gh_s_delivered": 4.8,
		"active_rigs": []any{
			map[string]any{"worker_id": "a", "hashrate_gh_s": 0.003},
			map[string]any{"worker_id": "b", "hashrate_gh_s": 0.004},
		},
	}
	got, ok := networkStatsFromCoordinatorWork(ws)
	if !ok {
		t.Fatal("expected work stats to yield network miner count")
	}
	if got.TotalMiners != 32 {
		t.Fatalf("TotalMiners=%d want 32 online workers, not local fallback 1 or stale workers_count 40", got.TotalMiners)
	}
	if got.PeerConnections != 32 {
		t.Fatalf("PeerConnections=%d want 32", got.PeerConnections)
	}
	if got.GlobalHashrateTHS < 0.004 || got.GlobalHashrateTHS > 0.005 {
		t.Fatalf("GlobalHashrateTHS=%v want delivered 4.8 GH/s as TH/s", got.GlobalHashrateTHS)
	}
}

func TestNetworkStatsFromCoordinatorWorkDoesNotPublishDeviceHashrate(t *testing.T) {
	ws := map[string]any{
		"workers_online":            32,
		"miners":                    32,
		"workers_count":             40,
		"pool_hashrate_gh_s":        7.4,
		"pool_hashrate_gh_s_device": 7.4,
		"pool_hashrate_kind":        "delivered_unavailable",
		"active_rigs": []any{
			map[string]any{"worker_id": "gpu-a", "hashrate_gh_s": 6.5},
			map[string]any{"worker_id": "gpu-a", "hashrate_gh_s": 0.3},
			map[string]any{"worker_id": "gpu-b", "hashrate_gh_s": 0.3},
		},
	}
	got, ok := networkStatsFromCoordinatorWork(ws)
	if !ok {
		t.Fatal("expected work stats to yield network miner count")
	}
	if got.TotalMiners != 32 {
		t.Fatalf("TotalMiners=%d want 32 online workers, not device/rig rows", got.TotalMiners)
	}
	if got.GlobalHashrateTHS != 0 {
		t.Fatalf("GlobalHashrateTHS=%v want 0 while delivered window is unavailable, not board/device 7.4", got.GlobalHashrateTHS)
	}
}

func TestNetworkStatsFromCoordinatorWorkCountsUniqueRigsNotDevices(t *testing.T) {
	ws := map[string]any{
		"active_rigs": []any{
			map[string]any{"worker_id": "gpu-a"},
			map[string]any{"worker_id": "gpu-a"},
			map[string]any{"worker_id": "gpu-b"},
		},
	}
	got, ok := networkStatsFromCoordinatorWork(ws)
	if !ok {
		t.Fatal("expected unique worker ids to yield a miner count")
	}
	if got.TotalMiners != 2 {
		t.Fatalf("TotalMiners=%d want 2 unique workers, not 3 device rows", got.TotalMiners)
	}
}

func TestApplyWorkOnlineMinersToNetworkLiftsLocalFallback(t *testing.T) {
	network := map[string]any{
		"global_source":    "local_fallback",
		"total_miners":     1,
		"peer_connections": 0,
		"active_rigs":      []any{},
	}
	work := map[string]any{
		"ok":             true,
		"workers_online": 32,
		"miners":         32,
		"workers_count":  40,
	}
	applyWorkOnlineMinersToNetwork(network, work)
	if int(asUint64(network["total_miners"])) != 32 {
		t.Fatalf("total_miners=%v want 32 from work.workers_online", network["total_miners"])
	}
	if int(asUint64(network["peer_connections"])) != 32 {
		t.Fatalf("peer_connections=%v want 32", network["peer_connections"])
	}
}

func TestApplyWorkOnlineMinersIgnoresStaleWorkersCount(t *testing.T) {
	network := map[string]any{"total_miners": 1}
	work := map[string]any{"workers_count": 40}
	applyWorkOnlineMinersToNetwork(network, work)
	if int(asUint64(network["total_miners"])) != 1 {
		t.Fatalf("total_miners=%v must stay 1 when only stale workers_count is present", network["total_miners"])
	}
}

func TestFetchCoordinatorStatsFallsBackToWorkOnlineOnNetworkStats403(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/network/stats", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "403 Forbidden", http.StatusForbidden)
	})
	mux.HandleFunc("/api/work/stats", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                           true,
			"workers_online":               32,
			"miners":                       32,
			"workers_count":                40,
			"pool_hashrate_gh_s_delivered": 4.8,
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	got, err := fetchCoordinatorStats(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("fetchCoordinatorStats: %v", err)
	}
	if got.TotalMiners != 32 {
		t.Fatalf("TotalMiners=%d want 32 after /api/network/stats 403", got.TotalMiners)
	}
	if got.GlobalHashrateTHS < 0.004 || got.GlobalHashrateTHS > 0.005 {
		t.Fatalf("GlobalHashrateTHS=%v want delivered 4.8 GH/s as TH/s after 403 fallback", got.GlobalHashrateTHS)
	}
}

func TestFetchCoordinatorStats403FallbackDoesNotPublishDeviceHashrate(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/network/stats", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "403 Forbidden", http.StatusForbidden)
	})
	mux.HandleFunc("/api/work/stats", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                        true,
			"workers_online":            32,
			"miners":                    32,
			"workers_count":             40,
			"pool_hashrate_gh_s":        7.4,
			"pool_hashrate_gh_s_device": 7.4,
			"pool_hashrate_kind":        "delivered_unavailable",
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	got, err := fetchCoordinatorStats(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("fetchCoordinatorStats: %v", err)
	}
	if got.TotalMiners != 32 {
		t.Fatalf("TotalMiners=%d want 32 after /api/network/stats 403", got.TotalMiners)
	}
	if got.GlobalHashrateTHS != 0 {
		t.Fatalf("GlobalHashrateTHS=%v want 0 while delivered is unavailable, not device 7.4", got.GlobalHashrateTHS)
	}
}

func TestFetchCoordinatorStatsOverlaysDeliveredWhenNetworkStatsHeadlineDeviceSum(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/network/stats", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"total_miners":         32,
			"global_hashrate_th_s": 0.0114,
			"peer_connections":     32,
			"note":                 "Aggregated: LAN workers (POST /api/push_work) + local command-node PoH throughput.",
			"active_rigs": []any{
				map[string]any{"worker_id": "gpu-a", "hashrate_gh_s": 7.1},
				map[string]any{"worker_id": "gpu-b", "hashrate_gh_s": 4.3},
			},
		})
	})
	mux.HandleFunc("/api/work/stats", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                           true,
			"workers_online":               32,
			"miners":                       32,
			"pool_hashrate_gh_s":           4.6,
			"pool_hashrate_gh_s_delivered": 4.6,
			"pool_hashrate_gh_s_device":    7.2,
			"pool_hashrate_kind":           "delivered_verified_shares_10m",
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	got, err := fetchCoordinatorStats(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("fetchCoordinatorStats: %v", err)
	}
	if got.TotalMiners != 32 {
		t.Fatalf("TotalMiners=%d want 32", got.TotalMiners)
	}
	if got.GlobalHashrateTHS < 0.004 || got.GlobalHashrateTHS > 0.005 {
		t.Fatalf("GlobalHashrateTHS=%v want delivered 4.6 GH/s as TH/s, not coordinator device headline 11.4", got.GlobalHashrateTHS)
	}
	if got.PoolHashrateGHS < 4.5 || got.PoolHashrateGHS > 4.7 {
		t.Fatalf("pool_hashrate_gh_s=%v want delivered 4.6", got.PoolHashrateGHS)
	}
	if got.PoolHashrateGHSDevice < 7 {
		t.Fatalf("device Σ must stay on the device field, got %v", got.PoolHashrateGHSDevice)
	}
}

func TestFetchCoordinatorStatsLiftsFlappingTotalMinersToWorkOnline(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/network/stats", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"total_miners":                 21,
			"global_hashrate_th_s":         0.0057,
			"peer_connections":             21,
			"pool_hashrate_gh_s":           5.7,
			"pool_hashrate_gh_s_delivered": 5.7,
			"pool_hashrate_gh_s_device":    13.2,
			"pool_hashrate_kind":           "delivered_verified_shares_10m",
			"active_rigs": []any{
				map[string]any{"worker_id": "gpu-a", "hashrate_gh_s": 6.5, "online": true},
				map[string]any{"worker_id": "gpu-b", "hashrate_gh_s": 0.31, "online": true},
			},
		})
	})
	mux.HandleFunc("/api/work/stats", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                           true,
			"workers_online":               32,
			"miners":                       32,
			"workers_count":                40,
			"pool_hashrate_gh_s":           5.7,
			"pool_hashrate_gh_s_delivered": 5.7,
			"pool_hashrate_gh_s_device":    13.2,
			"pool_hashrate_kind":           "delivered_verified_shares_10m",
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	got, err := fetchCoordinatorStats(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("fetchCoordinatorStats: %v", err)
	}
	if got.TotalMiners != 32 {
		t.Fatalf("TotalMiners=%d want 32 workers_online, not flapping push_work 21 or tracked 40", got.TotalMiners)
	}
	if got.PeerConnections != 32 {
		t.Fatalf("PeerConnections=%d want 32", got.PeerConnections)
	}
}

func TestFetchCoordinatorStatsFollowsWorkStatsBoardCardsNotHeadline(t *testing.T) {
	mux := http.NewServeMux()
	declared := make([]any, 0, 31)
	measured := make([]any, 0, 31)
	declaredSum := 0.0
	for i := 0; i < 31; i++ {
		id := "named-" + string(rune('a'+i%26)) + string(rune('0'+i/26))
		declared = append(declared, map[string]any{"worker_id": id, "name": id, "hashrate_gh_s": 0.38, "source": "remote", "online": true})
		measured = append(measured, map[string]any{"worker_id": id, "name": id, "hashrate_gh_s": 0.35, "source": "coordinator_submit", "online": true})
		declaredSum += 0.38
	}

	mux.HandleFunc("/api/network/stats", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"total_miners":                 31,
			"global_hashrate_th_s":         0.0046,
			"peer_connections":             31,
			"pool_hashrate_gh_s":           4.6,
			"pool_hashrate_gh_s_delivered": 4.6,
			"pool_hashrate_gh_s_device":    6.67,
			"pool_hashrate_kind":           "delivered_verified_shares_10m",
			"active_rigs":                  declared,
		})
	})
	mux.HandleFunc("/api/work/stats", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                           true,
			"workers_online":               31,
			"miners":                       31,
			"pool_hashrate_gh_s":           4.6,
			"pool_hashrate_gh_s_delivered": 4.6,
			"pool_hashrate_gh_s_device":    6.67,
			"pool_hashrate_kind":           "delivered_verified_shares_10m",
			"active_rigs":                  measured,
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	got, err := fetchCoordinatorStats(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("fetchCoordinatorStats: %v", err)
	}
	if got.PoolHashrateGHS < 4.5 || got.PoolHashrateGHS > 4.7 {
		t.Fatalf("headline pool_hashrate_gh_s=%v want delivered 4.6, not rig-row sum", got.PoolHashrateGHS)
	}
	if declaredSum < 11.5 || declaredSum > 12.2 {
		t.Fatalf("fixture declared sum=%v want ~11.7", declaredSum)
	}
	rowSum := 0.0
	for _, row := range got.ActiveRigs {
		rowSum += row.HashrateGHS
		if row.HashrateGHS < 0.29 || row.HashrateGHS > 0.41 {
			t.Fatalf("%s hashrate_gh_s=%v want work-stats board ~0.35", row.WorkerID, row.HashrateGHS)
		}
	}
	if rowSum < 10.5 || rowSum > 11.2 {
		t.Fatalf("public rig-row sum=%v want named board cards ~10.85", rowSum)
	}
	if got.PoolHashrateGHS > 5 {
		t.Fatalf("headline pool_hashrate_gh_s=%v must stay delivered, not named-card sum %v", got.PoolHashrateGHS, rowSum)
	}
}
