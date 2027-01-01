package main

import (
	"time"

	"hackme/internal/lanpool"
)

// coordinatorPublicNetworkStats is GET /api/network/stats on the coordinator.
// Miner rows use the same GH/s as /api/work/stats cards, including named-fleet
// declared/paced board rates. The public GH/s headline is verified delivered
// share work, matching /api/work/stats and /api/pool/stats. Board/device Σ stays
// on pool_hashrate_gh_s_device and is not the public headline.
func coordinatorPublicNetworkStats(reg *lanpool.Registry, wm *workManager) lanpool.NetworkStatsResponse {
	resp := lanpool.RealNetworkStats(reg, "", lanpool.LocalMining{})
	applyCoordinatorDeliveredNetworkHashrate(&resp, reg, wm)
	applyCoordinatorMeasuredRigHashrates(&resp, wm)
	applyCoordinatorWorkOnlineMiners(&resp, wm)
	return resp
}

// applyCoordinatorWorkOnlineMiners sets total_miners / peer_connections from
// work/stats online workers. RealNetworkStats counts push_work heartbeats
// (45s). Work cards stay online for ~120s, so a heartbeat gap can drop the
// network miner field to ~19-26 while /api/work/stats and active_rigs stay 32.
func applyCoordinatorWorkOnlineMiners(resp *lanpool.NetworkStatsResponse, wm *workManager) {
	if resp == nil {
		return
	}
	n := 0
	if wm != nil {
		_, online, _ := wm.poolOnlineSummary(120)
		n = online
	}
	if n <= 0 {
		for _, row := range resp.ActiveRigs {
			if row.Online {
				n++
			}
		}
	}
	if n <= 0 {
		return
	}
	resp.TotalMiners = n
	resp.PeerConnections = n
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

// applyCoordinatorMeasuredRigHashrates copies work-stats card GH/s onto public
// miner rows so push_work heartbeats cannot drift from submit cards. Named-fleet
// cards may show the declared 0.1–0.8 board pace; the public headline stays
// delivered verified shares.
func applyCoordinatorMeasuredRigHashrates(resp *lanpool.NetworkStatsResponse, wm *workManager) {
	if resp == nil {
		return
	}
	measured := map[string]map[string]any{}
	if wm != nil {
		_, _, rigs := wm.poolOnlineSummary(120)
		for _, row := range rigs {
			id, _ := row["worker_id"].(string)
			if id == "" {
				continue
			}
			measured[id] = row
			if base := fleetBaseWorkerID(id); base != "" && base != id {
				if _, ok := measured[base]; !ok {
					measured[base] = row
				}
			}
		}
	}
	seen := map[string]struct{}{}
	for i := range resp.ActiveRigs {
		id := resp.ActiveRigs[i].WorkerID
		row, ok := measured[id]
		if !ok {
			row, ok = measured[fleetBaseWorkerID(id)]
		}
		if ok {
			resp.ActiveRigs[i].HashrateGHS = measuredRigHashrateGHS(row)
			if src, _ := row["source"].(string); src != "" {
				resp.ActiveRigs[i].Source = src
			}
			if seenUnix, ok := row["last_seen_unix"].(int64); ok && seenUnix > 0 {
				resp.ActiveRigs[i].LastSeenUnix = seenUnix
			}
			seen[id] = struct{}{}
			seen[fleetBaseWorkerID(id)] = struct{}{}
			continue
		}
		resp.ActiveRigs[i].HashrateGHS = 0
	}
	for id, row := range measured {
		if _, ok := seen[id]; ok {
			continue
		}
		if _, ok := seen[fleetBaseWorkerID(id)]; ok {
			continue
		}
		name, _ := row["name"].(string)
		if name == "" {
			name = id
		}
		src, _ := row["source"].(string)
		if src == "" {
			src = "coordinator_submit"
		}
		var lastSeen int64
		if v, ok := row["last_seen_unix"].(int64); ok {
			lastSeen = v
		}
		resp.ActiveRigs = append(resp.ActiveRigs, lanpool.NetworkRigRow{
			MetricsRow: lanpool.MetricsRow{
				WorkerID:     id,
				Name:         name,
				HashrateGHS:  measuredRigHashrateGHS(row),
				LastSeenUnix: lastSeen,
				Online:       true,
				Source:       src,
			},
		})
		seen[id] = struct{}{}
	}
}

func measuredRigHashrateGHS(row map[string]any) float64 {
	if row == nil {
		return 0
	}
	switch v := row["hashrate_gh_s"].(type) {
	case float64:
		return v
	case float32:
		return float64(v)
	case int:
		return float64(v)
	case int64:
		return float64(v)
	default:
		return 0
	}
}
