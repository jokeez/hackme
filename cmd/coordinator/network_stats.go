package main

import (
	"time"

	"hackme/internal/lanpool"
)

// coordinatorPublicNetworkStats is GET /api/network/stats on the coordinator.
// Miner rows stay the LAN/peer board. The public GH/s headline is verified
// delivered share work, matching /api/work/stats and /api/pool/stats. Board
// and push_work declared GH/s stay on pool_hashrate_gh_s_device.
func coordinatorPublicNetworkStats(reg *lanpool.Registry, wm *workManager) lanpool.NetworkStatsResponse {
	resp := lanpool.RealNetworkStats(reg, "", lanpool.LocalMining{})
	applyCoordinatorDeliveredNetworkHashrate(&resp, reg, wm)
	return resp
}

func applyCoordinatorDeliveredNetworkHashrate(resp *lanpool.NetworkStatsResponse, reg *lanpool.Registry, wm *workManager) {
	if resp == nil {
		return
	}
	deviceGH := coordinatorDeviceHashrateGH(reg, wm)
	deliveredGH := 0.0
	deliveredOK := false
	if wm != nil {
		if delivered, ok := wm.deliveredPoolGH(time.Now().Unix()); ok {
			deliveredGH = delivered
			deliveredOK = true
		}
	}
	resp.PoolHashrateGHSDevice = deviceGH
	if deliveredOK {
		resp.PoolHashrateGHS = deliveredGH
		resp.PoolHashrateGHSDelivered = deliveredGH
		resp.PoolHashrateKind = "delivered_verified_shares_10m"
		resp.PoolHashrateNote = "verified share work over ~10m; board/device Σ is pool_hashrate_gh_s_device"
		resp.GlobalHashrateTHS = deliveredGH / 1000.0
		resp.Note = "Public pool hashrate is verified delivered share work. Board/device Σ is pool_hashrate_gh_s_device and is not the public headline."
		return
	}
	resp.PoolHashrateGHS = 0
	resp.PoolHashrateGHSDelivered = 0
	resp.PoolHashrateKind = "delivered_unavailable"
	resp.PoolHashrateNote = "delivered share window not ready; board/device Σ is pool_hashrate_gh_s_device and is not the public headline"
	resp.GlobalHashrateTHS = 0
	resp.Note = "Delivered share window not ready; public pool hashrate stays unavailable. Board/device Σ is pool_hashrate_gh_s_device."
}

func coordinatorDeviceHashrateGH(reg *lanpool.Registry, wm *workManager) float64 {
	const staleSec int64 = 120
	poolGH := 0.0
	if wm != nil {
		poolGH, _, _ = wm.poolOnlineSummary(staleSec)
	}
	if poolGH <= 0 && reg != nil {
		for _, m := range reg.ListOnline() {
			poolGH += m.HashrateGHS
		}
	}
	return poolGH
}
