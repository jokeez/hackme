package main

import (
	"encoding/hex"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/zeebo/blake3"

	"hackme/internal/netutil"
	"hackme/internal/poolsync"
)

func publicWorkerPseudoKey(workerID string) string {
	workerID = strings.TrimSpace(workerID)
	if workerID == "" {
		return ""
	}
	sum := blake3.Sum256([]byte("hackme-public-worker-v1|" + workerID))
	return hex.EncodeToString(sum[:8])
}

func stripDesktopWorkerFields(ws map[string]any) {
	if ws == nil {
		return
	}
	delete(ws, "desktop_worker_id")
	delete(ws, "desktop_worker_injected")
	delete(ws, "desktop_worker_on_coordinator")
}

// redactPublicActiveRigRows pseudonymizes active_rigs worker_id/name (same key as workers map);
// raw ids there would let anyone recompute and de-anonymize the workers pseudonyms.
func redactPublicActiveRigRows(ws map[string]any) {
	rows, ok := ws["active_rigs"].([]any)
	if !ok || len(rows) == 0 {
		return
	}
	red := make([]any, 0, len(rows))
	for _, r := range rows {
		row, ok := r.(map[string]any)
		if !ok {
			continue
		}
		id, _ := row["worker_id"].(string)
		key := publicWorkerPseudoKey(id)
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
	ws["active_rigs"] = red
}

// publicWorkStatsSensitiveKeys are operator / lease / PoH-modulus internals that
// must not ship on unauthenticated /api/work/stats. Honest miners receive
// share_mod + nonce range on the authenticated claim path.
var publicWorkStatsSensitiveKeys = []string{
	"source", // set separately to a public-safe label after redaction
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

// publicCoordinatorSourceLabel never returns a loopback/private coordinator URL
// on unauthenticated edges (recon). Public clients use the TLS pool proxy.
func publicCoordinatorSourceLabel(base string) string {
	base = strings.TrimSpace(base)
	if base == "" {
		return "pool"
	}
	if netutil.IsLoopbackURL(base) {
		return "pool"
	}
	if u, err := url.Parse(base); err == nil {
		host := strings.ToLower(strings.TrimSpace(u.Hostname()))
		if host == "127.0.0.1" || host == "localhost" || host == "::1" {
			return "pool"
		}
	}
	// Still avoid advertising raw internal upstreams; public path is the pool proxy.
	return "pool"
}

// redactInternalCoordinatorURLs replaces loopback/private coordinator and chain-base
// URLs in status maps so public HTTPS edges do not advertise 127.0.0.1 / 10.x topology.
func redactInternalCoordinatorURLs(m map[string]any) {
	if m == nil {
		return
	}
	for _, k := range []string{
		"pool_coordinator_url",
		"pool_coordinator_url_effective",
		"source",
		"canonical_chain_base_url",
		"public_authority_base",
	} {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" && netutil.IsNonPublicURL(v) {
			m[k] = publicCoordinatorSourceLabel(v)
		}
	}
	if ux, ok := m["miner_public_ux"].(map[string]any); ok {
		for _, k := range []string{"coordinator_url_effective", "canonical_chain_base"} {
			if v, ok := ux[k].(string); ok && netutil.IsNonPublicURL(v) {
				if k == "coordinator_url_effective" {
					ux[k] = defaultPublicStagingCoordinatorBase
				} else {
					ux[k] = publicCoordinatorSourceLabel(v)
				}
				ux["coordinator_url_redacted"] = true
			}
		}
	}
	// Nested internal topology (hub listen ports): nothing outside the host needs it.
	if ps, ok := m["pool_sync"].(map[string]any); ok {
		if v, ok := ps["coordinator_url_resolved"].(string); ok && netutil.IsNonPublicURL(v) {
			ps["coordinator_url_resolved"] = publicCoordinatorSourceLabel(v)
		}
	}
	if ns, ok := m["network_sync"].(map[string]any); ok {
		if v, ok := ns["bind_addr"].(string); ok && bindAddrIsInternal(v) {
			ns["bind_addr"] = "internal"
		}
	}
}

// bindAddrIsInternal reports whether a listen address (host:port) is loopback/private/link-local.
func bindAddrIsInternal(v string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(v))
	if err != nil {
		return false
	}
	return netutil.IsNonPublicHost(host)
}

// bindAddrIsLoopback kept for older call sites / tests.
func bindAddrIsLoopback(v string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(v))
	if err != nil {
		return false
	}
	return netutil.IsLoopbackHost(host)
}

// redactPublicWorkStats strips desktop id leakage, re-keys workers, and removes
// lease/PoH-modulus internals for unauthenticated callers.
func redactPublicWorkStats(ws map[string]any) {
	if ws == nil {
		return
	}
	// Capture public-safe board fields before stripping exact M / lease knobs.
	gh := parseAnyFloat(ws["pool_hashrate_gh_s"])
	if !(gh > 0) {
		gh = parseAnyFloat(ws["hashrate_hs"]) / 1e9
	}
	trackedN := asUint64(ws["workers_count"])
	onlineN := asUint64(ws["workers_online"])
	if onlineN == 0 {
		onlineN = asUint64(ws["miners"])
	}
	// Prefer live online for public boards — workers_count keeps stale offline map rows.
	workersN := onlineN
	if workersN == 0 {
		workersN = trackedN
	}
	baseReward := parseAnyFloat(ws["base_reward_hmc"])
	foundBonus := parseAnyFloat(ws["found_bonus_hmc"])
	shareStrict := ws["share_strict"] == true || ws["share_strict"] == 1 || ws["share_strict"] == "true"
	shareDiv := asUint64(ws["share_divisor"])
	if shareDiv == 0 {
		shareDiv = 1024
	}
	hashKind := ""
	if s, ok := ws["pool_hashrate_kind"].(string); ok {
		hashKind = s
	}

	stripDesktopWorkerFields(ws)
	redactPublicActiveRigRows(ws)
	for _, k := range publicWorkStatsSensitiveKeys {
		delete(ws, k)
	}
	// Public board lane: GH/s + rewards, never exact target_mod (claim path only).
	ws["pool_display"] = map[string]any{
		"mode":            "hashrate",
		"hashrate_gh_s":   gh,
		"hashrate_kind":   hashKind,
		"workers_count":   workersN,
		"workers_online":  onlineN,
		"workers_tracked": trackedN,
		"base_reward_hmc": baseReward,
		"found_bonus_hmc": foundBonus,
		"share_strict":    shareStrict,
		"share_divisor":   shareDiv,
		"note":            "exact target_mod on authenticated claim; public board uses hashrate",
	}
	if onlineN > 0 {
		ws["workers_online"] = onlineN
	}
	if gh > 0 {
		ws["pool_hashrate_gh_s"] = gh
	}
	// Keep transparency totals; drop nested anti-abuse / emit knobs that are not
	// needed for public pool boards.
	if pb, ok := ws["pool_budget"].(map[string]any); ok && pb != nil {
		ws["pool_budget"] = map[string]any{
			"enabled":           pb["enabled"],
			"daily_budget_hmc":  pb["daily_budget_hmc"],
			"accrued_today_hmc": pb["accrued_today_hmc"],
			"persisted":         pb["persisted"],
			"note":              pb["note"],
		}
	}
	if sp, ok := ws["sup_policy"].(map[string]any); ok && sp != nil {
		ws["sup_policy"] = map[string]any{
			"enabled":          sp["enabled"],
			"on_chain_settle":  sp["on_chain_settle"],
			"require_hybrid":   sp["require_hybrid"],
			"listing_note":     sp["listing_note"],
			"economics_v2":     sp["economics_v2"],
			"total_payout_sup": sp["total_payout_sup"],
		}
	}
	raw, ok := ws["workers"].(map[string]any)
	if !ok || len(raw) == 0 {
		ws["workers_keys"] = "pseudonym_v1"
		return
	}
	now := int64(parseAnyFloat(ws["now_unix"]))
	if now <= 0 {
		now = time.Now().Unix()
	}
	const publicOfflineSec int64 = 6 * 3600
	out := make(map[string]any, len(raw))
	hidden := 0
	for id, row := range raw {
		key := publicWorkerPseudoKey(id)
		if key == "" {
			continue
		}
		m, ok := row.(map[string]any)
		if !ok {
			out[key] = row
			continue
		}
		online := m["online"] == true || m["online"] == 1 || m["online"] == "true"
		if !online {
			seen := int64(parseAnyFloat(m["last_seen_unix"]))
			if poh := int64(parseAnyFloat(m["last_poh_seen_unix"])); poh > seen {
				seen = poh
			}
			if seen <= 0 || (now-seen) > publicOfflineSec {
				hidden++
				continue
			}
		}
		cp := make(map[string]any, len(m))
		for k, v := range m {
			switch k {
			case "last_client_ip", "client_ip", "ip", "payout_address", "last_tx_hash":
				continue
			default:
				cp[k] = v
			}
		}
		if prev, ok := out[key].(map[string]any); ok {
			for k, v := range cp {
				prev[k] = v
			}
			out[key] = prev
			continue
		}
		out[key] = cp
	}
	ws["workers"] = out
	ws["workers_count"] = uint64(len(out))
	if hidden > 0 {
		ws["workers_hidden_stale"] = hidden
	}
	ws["workers_keys"] = "pseudonym_v1"
}

// poolSyncFailureReasonCode maps a raw pool-sync error into a coarse, public-safe
// code. The raw strings carry operator detail (env var names, local harness
// hashes, coordinator hints) that unauthenticated callers must not see.
func poolSyncFailureReasonCode(err string) string {
	e := strings.ToLower(strings.TrimSpace(err))
	if e == "" {
		return ""
	}
	switch {
	case strings.Contains(e, "prepaid"):
		return "prepaid_attestation_required"
	case strings.Contains(e, "harness"):
		return "harness_sync_failed"
	case strings.Contains(e, "escrow") || strings.Contains(e, "budget"):
		return "escrow_gate_failed"
	case strings.Contains(e, "429") || strings.Contains(e, "rate limit"):
		return "coordinator_rate_limited"
	case strings.Contains(e, "401") || strings.Contains(e, "403") ||
		strings.Contains(e, "forbidden") || strings.Contains(e, "unauthorized") ||
		strings.Contains(e, "token"):
		return "coordinator_auth_failed"
	case strings.Contains(e, "timeout") || strings.Contains(e, "deadline") ||
		strings.Contains(e, "connection refused") || strings.Contains(e, "no such host") ||
		strings.Contains(e, "dial "):
		return "coordinator_unreachable"
	default:
		return "sync_failed"
	}
}

// redactPoolSyncFailureDetail keeps public /api/status honest about how many pool
// campaigns are stuck without publishing the per-campaign detail: campaign ids name
// operator-run bootstrap work, and the error text leaks local artifact hashes plus
// hub-only env/policy hints. Admin and loopback callers keep the full payload.
func redactPoolSyncFailureDetail(m map[string]any) {
	if m == nil {
		return
	}
	ps, ok := m["pool_sync"].(map[string]any)
	if !ok || ps == nil {
		return
	}
	if failed, ok := ps["failed_campaigns"].(map[string]string); ok {
		reasons := make(map[string]int, 4)
		for _, v := range failed {
			if code := poolSyncFailureReasonCode(v); code != "" {
				reasons[code]++
			}
		}
		delete(ps, "failed_campaigns")
		ps["failed_campaigns_count"] = len(failed)
		if len(reasons) > 0 {
			ps["failed_campaign_reasons"] = reasons
		}
	}
	if snap, ok := ps["metrics"].(poolsync.Metrics); ok {
		snap.LastError = poolSyncFailureReasonCode(snap.LastError)
		snap.LastCampaignID = ""
		ps["metrics"] = snap
	}
}

// redactPublicByWallet re-keys a coordinator /api/work/by-wallet body so the public
// node never forwards raw worker ids. Keys that are already 16-hex pseudonyms stay.
func redactPublicByWallet(out map[string]any) {
	if out == nil {
		return
	}
	raw, ok := out["workers"].(map[string]any)
	if !ok || len(raw) == 0 {
		out["workers_keys"] = "pseudonym_v1"
		return
	}
	rekeyed := make(map[string]any, len(raw))
	for id, row := range raw {
		key := id
		if !alreadyPublicWorkerKey(id) {
			key = publicWorkerPseudoKey(id)
		}
		if key == "" {
			continue
		}
		m, isMap := row.(map[string]any)
		if !isMap {
			rekeyed[key] = row
			continue
		}
		cp := make(map[string]any, len(m))
		for k, v := range m {
			switch k {
			case "last_client_ip", "client_ip", "ip", "worker_id":
				continue
			default:
				cp[k] = v
			}
		}
		rekeyed[key] = cp
	}
	out["workers"] = rekeyed
	out["workers_count"] = len(rekeyed)
	out["workers_keys"] = "pseudonym_v1"
}

func alreadyPublicWorkerKey(id string) bool {
	if len(id) != 16 {
		return false
	}
	for _, c := range id {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f':
		default:
			return false
		}
	}
	return true
}
