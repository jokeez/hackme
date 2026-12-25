package main

import (
	"encoding/hex"
	"strings"

	"github.com/zeebo/blake3"
)

// publicWorkerKey returns a stable 8-byte hex pseudonym for a worker id (public APIs).
func publicWorkerKey(workerID string) string {
	workerID = strings.TrimSpace(workerID)
	if workerID == "" {
		return ""
	}
	sum := blake3.Sum256([]byte("hackme-public-worker-v1|" + workerID))
	return hex.EncodeToString(sum[:8])
}

// publicCoordinatorWorkStatsSensitiveKeys matches the hub public /api/work/stats
// strip list. The coordinator front is published on its own, so the same fields
// must not ship there either: last_signed_miner_address is a payout id, and
// target_mod / next_nonce / lease knobs are claim-path internals.
var publicCoordinatorWorkStatsSensitiveKeys = []string{
	"target_mod",
	"target_mod_updated_unix",
	"target_mod_min",
	"target_mod_max",
	"target_mod_load_hint",
	"target_mod_load_mode",
	"target_mod_load_capped",
	"share_divisor",
	"default_batch",
	"next_nonce",
	"issued_ranges",
	"reissued_ranges",
	"drop_reason_count",
	"claim_per_min",
	"submit_per_min",
	"ban_sec",
	"bad_strikes_to_ban",
	"max_claim_batch",
	"max_active_leases",
	"max_active_leases_per_worker",
	"max_dedup_entries",
	"max_workers",
	"attempt_recheck_budget",
	"attempt_recheck_pct",
	"attempt_recheck_rejects",
	"attempt_recheck_rolls",
	"last_signed_miner_address",
	"lease_sec",
	"lease_work_sec",
	"active_leases_count",
	"expired_leases",
	"ingress_q_len",
	"scheduler_transitions",
	"reward_per_m",
	"share_price_ema_per_hash_hmc",
	"share_price_instant_units",
	"share_price_samples",
	"share_rate_low_flags",
	"share_rate_low_rejects",
	"share_rate_min",
	"share_rate_min_expected",
	"share_rate_reject",
}

// redactPublicCoordinatorWorkStats drops payout identity and claim-path internals
// from an unauthenticated coordinator stats payload. Call after enrich, which
// writes target_mod back onto the map.
func redactPublicCoordinatorWorkStats(out map[string]any) {
	if out == nil {
		return
	}
	for _, k := range publicCoordinatorWorkStatsSensitiveKeys {
		delete(out, k)
	}
	// Same nested subset the hub already uses for unauthenticated callers.
	if pb, ok := out["pool_budget"].(map[string]any); ok && pb != nil {
		out["pool_budget"] = map[string]any{
			"enabled":           pb["enabled"],
			"daily_budget_hmc":  pb["daily_budget_hmc"],
			"accrued_today_hmc": pb["accrued_today_hmc"],
			"persisted":         pb["persisted"],
			"note":              pb["note"],
		}
	}
	if sp, ok := out["sup_policy"].(map[string]any); ok && sp != nil {
		out["sup_policy"] = map[string]any{
			"enabled":          sp["enabled"],
			"on_chain_settle":  sp["on_chain_settle"],
			"require_hybrid":   sp["require_hybrid"],
			"listing_note":     sp["listing_note"],
			"economics_v2":     sp["economics_v2"],
			"total_payout_sup": sp["total_payout_sup"],
		}
	}
}

// redactPublicActiveRigs pseudonymizes active_rigs rows on unauthenticated stats. Raw
// worker_id/name there would also let anyone recompute and de-anonymize the workers map keys.
func redactPublicActiveRigs(out map[string]any) {
	rows, ok := out["active_rigs"].([]any)
	if !ok || len(rows) == 0 {
		return
	}
	red := make([]any, 0, len(rows))
	for _, r := range rows {
		row, ok := r.(map[string]any)
		if !ok {
			continue
		}
		key := publicWorkerKey(asStringAny(row["worker_id"]))
		if key == "" {
			continue
		}
		cp := make(map[string]any, len(row))
		for k, v := range row {
			switch k {
			case "ip", "client_ip", "last_client_ip", "payout_address", "last_tx_hash":
				continue
			}
			cp[k] = v
		}
		cp["worker_id"] = key
		cp["name"] = key
		red = append(red, cp)
	}
	out["active_rigs"] = red
}

func asStringAny(v any) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

// workerDisplaySeenUnix is the freshest heartbeat used for public UI stale filters.
func workerDisplaySeenUnix(st workerPayoutStat) int64 {
	seen := st.LastSeenUnix
	if st.LastPoHSeenUnix > seen {
		seen = st.LastPoHSeenUnix
	}
	return seen
}

// filterPublicOfflineWorkers drops offline rows older than maxOfflineSec from the
// public workers map (dashboard / explorer). Online rows always stay.
func filterPublicOfflineWorkers(workers map[string]workerPayoutStat, now, maxOfflineSec int64) map[string]workerPayoutStat {
	if len(workers) == 0 {
		return workers
	}
	if maxOfflineSec < 300 {
		maxOfflineSec = 300
	}
	if now <= 0 {
		now = 0
	}
	out := make(map[string]workerPayoutStat, len(workers))
	for id, st := range workers {
		if st.Online {
			out[id] = st
			continue
		}
		seen := workerDisplaySeenUnix(st)
		if seen <= 0 {
			continue // never heartbeated — hide from public board
		}
		if now > 0 && (now-seen) > maxOfflineSec {
			continue
		}
		out[id] = st
	}
	return out
}

// publicWorkersMap re-keys workers under publicWorkerKey and drops raw hostname-like ids.
func publicWorkersMap(workers map[string]workerPayoutStat) map[string]workerPayoutStat {
	out := make(map[string]workerPayoutStat, len(workers))
	for id, st := range workers {
		key := publicWorkerKey(id)
		if key == "" {
			continue
		}
		st = redactPublicWorkerStat(st)
		if prev, ok := out[key]; ok {
			// Belt-and-suspenders: never blank a payable public row via address_conflict merge
			// (hash collision or future re-keying). Prefer keeping the higher-accrual non-conflict row.
			prevAddr := strings.TrimSpace(prev.PayoutAddress)
			stAddr := strings.TrimSpace(st.PayoutAddress)
			clash := prev.AddressConflict || st.AddressConflict ||
				(prevAddr != "" && stAddr != "" && !strings.EqualFold(prevAddr, stAddr))
			if clash {
				if !st.AddressConflict && (prev.AddressConflict || st.PayoutHMC > prev.PayoutHMC) {
					out[key] = st
				}
				continue
			}
			merged, _ := mergeWorkerStat(prev, st)
			out[key] = merged
			continue
		}
		out[key] = st
	}
	for key, st := range out {
		st.PayoutAddress = ""
		out[key] = st
	}
	return out
}
