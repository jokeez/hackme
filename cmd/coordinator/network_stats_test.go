package main

import (
	"testing"
	"time"

	"hackme/internal/lanpool"
)

func TestCoordinatorPublicNetworkStatsHeadlinesDeliveredNotDeviceSum(t *testing.T) {
	reg := lanpool.NewRegistry()
	_ = reg.Upsert("10.0.0.1:1", lanpool.PushWorkBody{WorkerID: "gpu-a", Name: "gpu-a", HashrateGHS: 7.1})
	_ = reg.Upsert("10.0.0.2:1", lanpool.PushWorkBody{WorkerID: "gpu-b", Name: "gpu-b", HashrateGHS: 5.2})

	now := time.Now().Unix()
	wm := &workManager{
		worker: map[string]workerPayoutStat{
			"gpu-a": {LastSeenUnix: now, LastPoHSeenUnix: now, LastHashrateGHS: 7.1, PeakHashrateGHS: 7.1},
			"gpu-b": {LastSeenUnix: now, LastPoHSeenUnix: now, LastHashrateGHS: 5.2, PeakHashrateGHS: 5.2},
		},
		shareWorkSamples: []shareWorkSample{
			{unix: now - 600, work: 0},
			{unix: now, work: 4.8e9 * 600},
		},
		shareWorkTotal: 4.8e9 * 600,
	}

	got := coordinatorPublicNetworkStats(reg, wm)
	if got.TotalMiners != 2 {
		t.Fatalf("TotalMiners=%d want 2", got.TotalMiners)
	}
	if got.GlobalHashrateTHS < 0.004 || got.GlobalHashrateTHS > 0.006 {
		t.Fatalf("GlobalHashrateTHS=%v want delivered ~4.8 GH/s as TH/s, not board/device Σ", got.GlobalHashrateTHS)
	}
	if got.PoolHashrateGHS < 4.5 || got.PoolHashrateGHS > 5.1 {
		t.Fatalf("pool_hashrate_gh_s=%v want delivered ~4.8", got.PoolHashrateGHS)
	}
	if got.PoolHashrateGHSDelivered < 4.5 || got.PoolHashrateGHSDelivered > 5.1 {
		t.Fatalf("delivered=%v want ~4.8", got.PoolHashrateGHSDelivered)
	}
	if got.PoolHashrateGHSDevice < 12 {
		t.Fatalf("device Σ must stay on the device field, got %v", got.PoolHashrateGHSDevice)
	}
	if got.PoolHashrateKind != "delivered_verified_shares_10m" {
		t.Fatalf("kind=%q", got.PoolHashrateKind)
	}
}

func TestCoordinatorPublicNetworkStatsDoesNotHeadlineDeviceWhenDeliveredUnavailable(t *testing.T) {
	reg := lanpool.NewRegistry()
	_ = reg.Upsert("10.0.0.1:1", lanpool.PushWorkBody{WorkerID: "gpu-a", Name: "gpu-a", HashrateGHS: 11.4})

	got := coordinatorPublicNetworkStats(reg, &workManager{})
	if got.GlobalHashrateTHS != 0 {
		t.Fatalf("GlobalHashrateTHS=%v want 0 while delivered window is unavailable, not device 11.4", got.GlobalHashrateTHS)
	}
	if got.PoolHashrateGHS != 0 {
		t.Fatalf("pool_hashrate_gh_s=%v want unavailable, not board/device Σ", got.PoolHashrateGHS)
	}
	if got.PoolHashrateGHSDevice < 11 {
		t.Fatalf("device Σ must stay visible, got %v", got.PoolHashrateGHSDevice)
	}
	if got.PoolHashrateKind != "delivered_unavailable" {
		t.Fatalf("kind=%q", got.PoolHashrateKind)
	}
}

func TestCoordinatorPublicNetworkStatsRigRowsFollowBoardCardsNotHeadline(t *testing.T) {
	reg := lanpool.NewRegistry()
	now := time.Now().Unix()
	workers := map[string]workerPayoutStat{}
	declaredSum := 0.0
	for i := 0; i < 31; i++ {
		id := "named-fleet-" + string(rune('a'+i%26)) + string(rune('0'+i/26))
		if err := reg.Upsert("10.0.0.1:1", lanpool.PushWorkBody{WorkerID: id, Name: id, HashrateGHS: 0.38}); err != nil {
			t.Fatalf("upsert %s: %v", id, err)
		}
		declaredSum += 0.38
		workers[id] = workerPayoutStat{LastSeenUnix: now, LastPoHSeenUnix: now, LastHashrateGHS: 0.35, PeakHashrateGHS: 0.35}
	}

	wm := &workManager{
		shareStrict: true,
		worker:      workers,
		shareWorkSamples: []shareWorkSample{
			{unix: now - 600, work: 0},
			{unix: now, work: 4.6e9 * 600},
		},
		shareWorkTotal: 4.6e9 * 600,
	}

	got := coordinatorPublicNetworkStats(reg, wm)
	if got.PoolHashrateGHS < 4.4 || got.PoolHashrateGHS > 4.8 {
		t.Fatalf("headline pool_hashrate_gh_s=%v want delivered ~4.6, not inflated by rig rows", got.PoolHashrateGHS)
	}
	if declaredSum < 11.5 || declaredSum > 12.2 {
		t.Fatalf("fixture declared sum=%v want ~11.7", declaredSum)
	}

	rowSum := 0.0
	named := 0
	for _, row := range got.ActiveRigs {
		rowSum += row.HashrateGHS
		named++
		if row.HashrateGHS < 0.29 || row.HashrateGHS > 0.41 {
			t.Fatalf("%s hashrate_gh_s=%v want named-fleet board ~0.35", row.WorkerID, row.HashrateGHS)
		}
	}
	if named != 31 {
		t.Fatalf("named fleet rows=%d want 31", named)
	}
	if rowSum < 10.5 || rowSum > 11.2 {
		t.Fatalf("public rig-row sum=%v want named board cards ~10.85", rowSum)
	}
	if got.PoolHashrateGHS > 5 {
		t.Fatalf("headline pool_hashrate_gh_s=%v must stay delivered, not named-card sum %v", got.PoolHashrateGHS, rowSum)
	}
}

func TestCoordinatorPublicNetworkStatsCountsWorkOnlineWhenPushWorkFlaps(t *testing.T) {
	reg := lanpool.NewRegistry()
	now := time.Now().Unix()
	workers := map[string]workerPayoutStat{}
	for i := 0; i < 32; i++ {
		id := "pool-worker-" + string(rune('a'+i%26)) + string(rune('0'+i/26))
		workers[id] = workerPayoutStat{LastSeenUnix: now, LastPoHSeenUnix: now, LastHashrateGHS: 0.31, PeakHashrateGHS: 0.31}
		if i < 21 {
			if err := reg.Upsert("10.0.0.1:1", lanpool.PushWorkBody{WorkerID: id, Name: id, HashrateGHS: 0.31}); err != nil {
				t.Fatalf("upsert %s: %v", id, err)
			}
		}
	}
	got := coordinatorPublicNetworkStats(reg, &workManager{worker: workers})
	if got.TotalMiners != 32 {
		t.Fatalf("TotalMiners=%d want 32 work/stats online workers, not 21 push_work heartbeats", got.TotalMiners)
	}
	if got.PeerConnections != 32 {
		t.Fatalf("PeerConnections=%d want 32", got.PeerConnections)
	}
	if len(got.ActiveRigs) != 32 {
		t.Fatalf("active_rigs=%d want 32", len(got.ActiveRigs))
	}
}
