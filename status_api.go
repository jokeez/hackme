package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"hackme/internal/chain"
	"hackme/internal/p2p"
	"hackme/internal/poolauth"
	"hackme/internal/sandbox"
	"hackme/internal/store"
)

// mergeCanonicalEconomicsIntoStatus overlays economics and policy JSON from the canonical
// node's /api/status when a remote canonical base is configured. Keeps follower/worker
// dashboards and release gates aligned with canon without implying local ledger economics.
func (a *app) mergeCanonicalEconomicsIntoStatus(ctx context.Context, statusBody map[string]any) {
	if a.miner.Running() {
		return
	}
	base := strings.TrimRight(strings.TrimSpace(a.canonicalChainBaseURL()), "/")
	if base == "" || a.canonicalBaseIsSelfNode(base) {
		return
	}
	u, err := url.Parse(base)
	if err != nil {
		return
	}
	host := strings.ToLower(strings.TrimSpace(u.Host))
	if host == "127.0.0.1:8080" || host == "localhost:8080" {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, canonicalPeerStatusURL(base), nil)
	if err != nil {
		return
	}
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Do(req)
	if err != nil || resp == nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}
	var remote map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&remote); err != nil {
		return
	}
	if v, ok := remote["economics"]; ok {
		statusBody["economics"] = v
	}
	if v, ok := remote["economics_v2"]; ok {
		statusBody["economics_v2"] = v
	}
	if v, ok := remote["crypto_policy"]; ok {
		statusBody["crypto_policy"] = v
	}
	if v, ok := remote["consensus_policy"]; ok {
		statusBody["consensus_policy"] = v
	}
}

func statusQueryLite(r *http.Request) bool {
	q := strings.TrimSpace(r.URL.Query().Get("lite"))
	return q == "1" || strings.EqualFold(q, "true")
}

// economicsV2StatusPayload publishes the pending/locked Economics v2 switch for
// dashboards and the activation announce (RFC_ECONOMICS_V2, ECON_V2_LAUNCH):
// the first v2 block height (locked chain meta > env > compiled announce default),
// the announcement wall-clock kept as meta, and whether the tip has crossed it.
// The schedule constants are compile-time public values, so miners, aggregators
// and desktops can render the announced numbers without parsing release notes.
// Read-only: no DB reads, no locks, no consensus surface. activation_height 0
// means v2 is not scheduled and v1 continues.
func economicsV2StatusPayload(tipHeight uint64) map[string]any {
	return map[string]any{
		"activation_height":              chain.EconomicsV2ActivationHeight(),
		"active_at_tip":                  chain.EconomicsV2ActiveForIndex(tipHeight),
		"announce_unix":                  chain.EconomicsV2AnnounceUnix(),
		"initial_base_reward_hmc":        chain.V2InitialBaseRewardHMC,
		"reward_halving_interval_blocks": chain.V2RewardHalvingIntervalBlocks,
		"order_burn_rate":                chain.V2OrderBurnRate,
		"order_platform_fee_rate":        chain.V2OrderPlatformFeeRate,
		"sup_initial_reward":             chain.V2SUPInitialReward,
		"sup_max_supply":                 chain.V2SUPMaxSupply,
		"activation_buffer_hmc":          chain.V2ActivationBufferHMC,
	}
}

// buildStatusLite serves fast polls for desktop dashboards: no coordinator fan-out,
// no remote economics merge, minimal SQLite reads.
func (a *app) buildStatusLite(ctx context.Context) map[string]any {
	networkModeActive := a.networkModeActive()
	localSoloAllowed := envBool("HACKME_CHAIN_LEADER_LOCAL_POH", false)
	poolCoordURL := strings.TrimSpace(os.Getenv("HACKME_POOL_COORDINATOR_URL"))
	coordEff := strings.TrimRight(strings.TrimSpace(a.coordinatorBaseURL()), "/")
	canonBase := strings.TrimRight(strings.TrimSpace(a.canonicalChainBaseURL()), "/")
	body := map[string]any{
		"chain_id":                       a.chain.NetworkChainID(ctx),
		"tx_chain_id":                    a.chain.TxChainIDForNextBlock(ctx), // sign transfers with this ("" before v2)
		"version":                        Version,
		"commit":                         Commit,
		"build_date":                     BuildDate,
		"has_genesis":                    false,
		"tip_height":                     uint64(0),
		"tip_hash":                       "",
		"mining":                         a.miner.Running(),
		"node_address":                   a.nodeID,
		"network_mode_active":            networkModeActive,
		"local_solo_allowed":             localSoloAllowed,
		"chain_leader_local_poh":         localSoloAllowed,
		"chain_minting_hub":              envBool("HACKME_CHAIN_MINTING_HUB", false) || localSoloAllowed,
		"pool_coordinator_url":           poolCoordURL,
		"pool_coordinator_url_effective": coordEff,
		"desktop_mode":                   envBool("HACKME_DESKTOP_MODE", false),
		"desktop_profile":                desktopProfile(),
		"orders_pool_escrow":             a.ordersPoolEscrowStatus(),
		"orders_hub_forward":             ordersHubURL() != "" && !envBool("HACKME_CHAIN_MINTING_HUB", false),
		"status_lite":                    true,
		"admin_auth_enabled":             adminAuthEnabled(),
		"sandbox_policy":                 sandbox.Policy(),
		"tip_sync_source":                "local_ledger",
	}
	has, h, tip, tipStale := a.chainTipForStatus(ctx)
	body["has_genesis"] = has
	body["tip_height"] = h
	body["tip_hash"] = tip
	if tipStale {
		body["tip_read_stale"] = true
	}
	a.applyFollowerCanonicalTipSnapshot(ctx, body, 700*time.Millisecond)
	if ct := asUint64(body["canonical_tip_height"]); ct > 0 && has {
		lag := int64(ct) - int64(h)
		if lag < 0 {
			lag = 0
		}
		body["network_sync"] = map[string]any{
			"canonical_ledger_lag_blocks": uint64(lag),
			"public_authority_base":       strings.TrimSpace(os.Getenv("HACKME_PUBLIC_AUTHORITY_BASE")),
		}
	}
	applyDisplayTipHeight(body)
	// Use display tip (canonical on followers) so economics_v2.active_at_tip is not stuck false at local tip 0.
	body["economics_v2"] = economicsV2StatusPayload(asUint64(body["display_tip_height"]))
	if ct := asUint64(body["canonical_tip_height"]); ct > 0 && a.chain != nil {
		a.chain.SetNetworkTipHeight(ct)
	}
	if canonBase != "" {
		body["canonical_chain_base_url"] = canonBase
	}
	if pub := strings.TrimSpace(os.Getenv("HACKME_PUBLIC_AUTHORITY_BASE")); pub != "" {
		body["public_authority_base"] = pub
	}
	a.attachPoolLaneCached(body)
	if strings.TrimSpace(a.coordinatorBaseURL()) != "" {
		a.warmWorkStatsCacheAsync(a.coordinatorBaseURL(), false)
	}
	econCtx, econCancel := context.WithTimeout(ctx, 250*time.Millisecond)
	if ec, err := a.chain.Economics(econCtx); err == nil {
		body["economics"] = ec
	}
	econCancel()
	body["pool_sync"] = a.poolSyncStatusPayload()
	body["hms"] = a.hmsStatusPayload(ctx)
	redactInternalCoordinatorURLs(body)
	return body
}

func (a *app) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// fimasw 2026-11-21: public GET fans out to the canonical peer and the HMS
	// coordinator (blocking, seconds per request). Same amplifier class as
	// global/metrics / work/by-wallet / wallet_get — rate-limit before any
	// outbound dial. Every sibling of this route family is already gated; the
	// parent status route was missed.
	if !a.allowRate("status_get:"+clientIP(r), allowRatePublicOrLoopback(r, 20, 240)) {
		writeAPIError(w, http.StatusTooManyRequests, "rate_limited", "rate limited", nil)
		return
	}
	if statusQueryLite(r) {
		lite := a.buildStatusLite(r.Context())
		if !statusCallerSeesInternalDetail(r) {
			redactPoolSyncFailureDetail(lite)
			redactPublicStatusNetworkDetail(lite)
		}
		writeJSON(w, lite)
		return
	}
	ctx := r.Context()
	// Keep /api/status responsive even under transient DB contention.
	statusCtx, cancelStatus := context.WithTimeout(ctx, 3*time.Second)
	defer cancelStatus()
	networkModeActive := a.networkModeActive()
	// Only chain command nodes may HTTP-start local WASM PoH; followers use worker/coordinator.
	localSoloAllowed := envBool("HACKME_CHAIN_LEADER_LOCAL_POH", false)
	sv := 0
	economics := any(nil)
	schemaCtx, schemaCancel := context.WithTimeout(statusCtx, 200*time.Millisecond)
	if v, err := a.chain.SchemaVersion(schemaCtx); err == nil {
		sv = v
	}
	schemaCancel()
	has, h, tip, tipStale := a.chainTipForStatus(statusCtx)
	econCtx, econCancel := context.WithTimeout(statusCtx, 350*time.Millisecond)
	if ec, err := a.chain.Economics(econCtx); err == nil {
		economics = ec
	}
	econCancel()
	poolCoordURL := strings.TrimSpace(os.Getenv("HACKME_POOL_COORDINATOR_URL"))
	statusBody := map[string]any{
		"chain_id":               a.chain.NetworkChainID(ctx),
		"tx_chain_id":            a.chain.TxChainIDForNextBlock(ctx),
		"version":                Version,
		"commit":                 Commit,
		"build_date":             BuildDate,
		"has_genesis":            has,
		"tip_height":             h,
		"tip_hash":               tip,
		"mining":                 a.miner.Running(),
		"node_address":           a.nodeID,
		"schema_version":         sv,
		"schema_expected":        store.CurrentSchemaVersion,
		"admin_auth_enabled":     adminAuthEnabled(),
		"network_mode_active":    networkModeActive,
		"local_solo_allowed":     localSoloAllowed,
		"chain_leader_local_poh": localSoloAllowed,
		"chain_minting_hub":      envBool("HACKME_CHAIN_MINTING_HUB", false) || localSoloAllowed,
		"pool_coordinator_url":   poolCoordURL,
		"desktop_mode":           envBool("HACKME_DESKTOP_MODE", false),
		"desktop_profile":        desktopProfile(),
		"orders_pool_escrow":     a.ordersPoolEscrowStatus(),
		"orders_hub_forward":     ordersHubURL() != "" && !envBool("HACKME_CHAIN_MINTING_HUB", false),
		"economics":              economics,
		"sandbox_policy":         sandbox.Policy(),
		"p2p_policy": map[string]any{
			"ingress_allow_cidrs_count": len(a.p2pIngress.allowCIDRs),
			"ingress_deny_cidrs_count":  len(a.p2pIngress.denyCIDRs),
			"max_peers_per_24":          a.p2pIngress.maxPeersPer24,
			"token_fail_ban_sec":        a.p2pIngress.tokenBanSec,
			"sync_heavy_limit":          cap(a.p2pSyncHeavySem),
			"sync_heavy_inflight":       len(a.p2pSyncHeavySem),
		},
		"crypto_policy": map[string]any{
			"block_sig_algs_supported":    []string{chain.TransferSigAlgEd25519},
			"transfer_sig_algs_supported": []string{chain.TransferSigAlgEd25519},
			"pq_ready_wire_versioning":    true,
			"pq_note":                     "wire fields are versioned for future post-quantum signature rollout",
		},
		"consensus_policy": map[string]any{
			"simultaneous_block_rule": "first_valid_block_on_canonical_node_wins",
			"fork_resolution":         "no_reorg_v1_fail_closed",
			"fork_action":             "followers_stop_mining_and_reseed_from_canonical",
			"hybrid_signer_enabled":   poolauth.HybridSignerEnabled(),
		},
		"pool_sync": a.poolSyncStatusPayload(),
		"hms":       a.hmsStatusPayload(statusCtx),
	}
	if tipStale {
		statusBody["tip_read_stale"] = true
	}
	// Desktop pool followers often mine via local miner while SQLite tip stays 0 — still overlay canonical tip.
	if networkModeActive && (!a.miner.Running() || envBool("HACKME_DESKTOP_MODE", false)) {
		a.applyFollowerCanonicalTipSnapshot(statusCtx, statusBody, 900*time.Millisecond)
	}
	a.mergeCanonicalEconomicsIntoStatus(statusCtx, statusBody)
	if (!a.miner.Running() && !networkModeActive) || (envBool("HACKME_DESKTOP_MODE", false) && networkModeActive) {
		if !networkModeActive {
			a.applyCanonicalChainTipToStatusMap(statusCtx, statusBody)
		}
		if ct := asUint64(statusBody["canonical_tip_height"]); ct > 0 && strings.TrimSpace(asString(statusBody["canonical_tip_hash"])) != "" {
			hasG, _ := statusBody["canonical_tip_has_genesis"].(bool)
			a.cacheCanonicalTip(hasG, ct, asString(statusBody["canonical_tip_hash"]))
		}
	}

	coordEff := strings.TrimRight(strings.TrimSpace(a.coordinatorBaseURL()), "/")
	canonBase := strings.TrimRight(strings.TrimSpace(a.canonicalChainBaseURL()), "/")
	p2pConfigured := strings.TrimSpace(os.Getenv("HACKME_P2P_PEERS")) != ""
	canonConfigured := canonBase != "" && walletCanonicalBaseUsable(canonBase)
	canonDisplayHost := ""
	if canonConfigured {
		if u, err := url.Parse(canonBase); err == nil {
			canonDisplayHost = strings.TrimSpace(u.Host)
		}
	}
	remoteCanon := false
	if tipOk, _ := statusBody["canonical_tip_ok"].(bool); tipOk && canonConfigured {
		remoteCanon = true
	}
	if !remoteCanon && canonConfigured && !a.miner.Running() {
		probeCtx, probeCancel := context.WithTimeout(statusCtx, 800*time.Millisecond)
		_, _, _, remoteCanon = a.fetchCanonicalStatusTip(probeCtx)
		probeCancel()
	}
	if !remoteCanon && canonConfigured {
		if u, err := url.Parse(canonBase); err == nil {
			h := strings.ToLower(strings.TrimSpace(u.Host))
			remoteCanon = h != "" && h != "127.0.0.1:8080" && h != "localhost:8080"
		}
	}
	hints := make([]string, 0, 6)
	stagingJoin := PublicStagingJoinEnvExport()
	pubAuth := strings.TrimSpace(os.Getenv("HACKME_PUBLIC_AUTHORITY_BASE")) != ""
	if !networkModeActive {
		hints = append(hints, "Standalone: local SQLite only. Public pool: network mode + Copy env snippet + restart + Mining → Start worker.")
	}
	if networkModeActive && coordEff == "" {
		hints = append(hints, "Set HACKME_POOL_COORDINATOR_URL or start the worker once so a coordinator URL is stored.")
	}
	if networkModeActive && canonBase == "" {
		hints = append(hints, "Set HACKME_CANONICAL_CHAIN_URL or HACKME_P2P_PEERS so tip/balance match the pool.")
	}
	if networkModeActive && !p2pConfigured && remoteCanon {
		if pubAuth {
			hints = append(hints, "HACKME_PUBLIC_AUTHORITY_BASE pins pool + canonical; add HACKME_P2P_PEERS only to sync local SQLite block height.")
		} else {
			hints = append(hints, "Optional HACKME_P2P_PEERS keeps local SQLite height closer to the network.")
		}
	}
	if len(hints) == 0 && networkModeActive && coordEff != "" && remoteCanon {
		hints = append(hints, "Pool path ready — Mining → Start worker.")
	}

	// Open-network sync diagnostics (fast path: in-memory P2P peer heights, no extra HTTP).
	netSync := map[string]any{
		"p2p_enabled":                  a.p2p != nil && a.p2p.Enabled(),
		"state_replay_enabled":         envBool("HACKME_P2P_SYNC_STATE_REPLAY_ENABLED", false),
		"background_sync_interval_sec": p2pBackgroundSyncIntervalSec(),
		"bind_addr":                    strings.TrimSpace(os.Getenv("HACKME_BIND_ADDR")),
		"http_cors_configured":         strings.TrimSpace(os.Getenv("HACKME_HTTP_CORS_ALLOW_ORIGIN")) != "",
		"public_authority_base":        strings.TrimSpace(os.Getenv("HACKME_PUBLIC_AUTHORITY_BASE")),
	}
	if a.p2p != nil && a.p2p.Enabled() {
		ph := a.p2p.BuildSyncHint(h, tip)
		netSync["p2p_sync_hint"] = ph
		if ph.LagBlocks > 0 {
			replayOn := envBool("HACKME_P2P_SYNC_STATE_REPLAY_ENABLED", false)
			leaders := strings.TrimSpace(os.Getenv("HACKME_P2P_LEADER_PUBKEYS"))
			switch {
			case replayOn && leaders == "":
				hints = append(hints, fmt.Sprintf("P2P: local height %d lags healthy peer by %d blocks (best peer %s). Replay is ON but HACKME_P2P_LEADER_PUBKEYS is empty — sync apply fails closed until leader miner pubkeys are set.",
					ph.LocalHeight, ph.LagBlocks, strings.TrimSpace(ph.BestPeerURL)))
			case !replayOn:
				hints = append(hints, fmt.Sprintf("P2P: local height %d lags healthy peer by %d blocks (best peer %s). On followers set HACKME_P2P_SYNC_STATE_REPLAY_ENABLED=1 and HACKME_P2P_LEADER_PUBKEYS=<leader miner pubkey hex>, optional HACKME_P2P_BACKGROUND_SYNC_SEC=30, or POST /api/p2p/sync/run with admin token.",
					ph.LocalHeight, ph.LagBlocks, strings.TrimSpace(ph.BestPeerURL)))
			default:
				hints = append(hints, fmt.Sprintf("P2P: local height %d lags healthy peer by %d blocks (best peer %s). Replay+leader allowlist configured — check sync run / peer health.",
					ph.LocalHeight, ph.LagBlocks, strings.TrimSpace(ph.BestPeerURL)))
			}
		}
	}
	if ct := asUint64(statusBody["canonical_tip_height"]); ct > 0 && has {
		lag := int64(ct) - int64(h)
		if lag < 0 {
			lag = 0
		}
		netSync["canonical_ledger_lag_blocks"] = uint64(lag)
		if lag > 0 && networkModeActive {
			hints = append(hints, fmt.Sprintf("SQLite is %d blocks behind public tip — expected until P2P/bootstrap catches up (same policy_hash).", uint64(lag)))
		}
	} else {
		netSync["canonical_ledger_lag_blocks"] = 0
	}
	statusBody["network_sync"] = netSync

	// tip_height / tip_hash are always local SQLite; explorer badges use this + canonical_tip_*.
	statusBody["tip_sync_source"] = "local_ledger"
	statusBody["pool_coordinator_url_effective"] = coordEff
	statusBody["miner_public_ux"] = map[string]any{
		"coordinator_url_effective":  coordEff,
		"canonical_chain_base":       canonBase,
		"canonical_chain_configured": canonConfigured,
		"canonical_display_host":     canonDisplayHost,
		"canonical_remote_reachable": remoteCanon,
		"p2p_peers_configured":       p2pConfigured,
		"worker_subprocess_running":  a.workerProcessRunning(),
		"hints_en":                   hints,
		"staging_command_base":       defaultPublicStagingCommandBase,
		"staging_coordinator_base":   defaultPublicStagingCoordinatorBase,
		"staging_join_env_export":    stagingJoin,
	}

	a.attachPoolLaneCached(statusBody)
	if coord := strings.TrimRight(strings.TrimSpace(a.coordinatorBaseURL()), "/"); coord != "" {
		a.warmWorkStatsCacheAsync(coord, false)
	}
	applyDisplayTipHeight(statusBody)
	statusBody["economics_v2"] = economicsV2StatusPayload(asUint64(statusBody["display_tip_height"]))
	if ct := asUint64(statusBody["canonical_tip_height"]); ct > 0 && a.chain != nil {
		a.chain.SetNetworkTipHeight(ct)
	}
	redactInternalCoordinatorURLs(statusBody)
	// fimasw-class info disclosure: pool_sync.failed_campaigns published internal
	// campaign ids, local harness hashes and hub-only env hints to anyone polling
	// public /api/status. Operators keep the detail; the public sees counts.
	if !statusCallerSeesInternalDetail(r) {
		redactPoolSyncFailureDetail(statusBody)
		redactPublicStatusNetworkDetail(statusBody)
	}

	writeJSON(w, statusBody)
}

// desktopProfile is the launcher profile (orders / miner / ""), so the dashboard does not
// tell an Orders node — which never mines by design — to "Start pool worker".
func desktopProfile() string {
	return strings.ToLower(strings.TrimSpace(os.Getenv("DESKTOP_PROFILE")))
}

// redactPublicStatusNetworkDetail strips bind addresses and peer URLs from the
// public /api/status view. Lag counts stay so explorers can still see sync state.
func redactPublicStatusNetworkDetail(statusBody map[string]any) {
	if statusBody == nil {
		return
	}
	if ns, ok := statusBody["network_sync"].(map[string]any); ok {
		delete(ns, "bind_addr")
		if hint, ok := ns["p2p_sync_hint"].(map[string]any); ok {
			delete(hint, "best_peer_url")
			delete(hint, "best_peer_node")
		} else if hint, ok := ns["p2p_sync_hint"].(p2p.SyncHint); ok {
			hint.BestPeerURL = ""
			hint.BestPeerNode = ""
			ns["p2p_sync_hint"] = hint
		}
	}
	if ux, ok := statusBody["miner_public_ux"].(map[string]any); ok {
		if hints, ok := ux["hints_en"].([]string); ok {
			clean := make([]string, 0, len(hints))
			for _, h := range hints {
				if strings.Contains(h, "http://") || strings.Contains(h, "https://") || strings.Contains(h, "best peer") {
					clean = append(clean, "P2P sync is behind a healthy peer.")
					continue
				}
				clean = append(clean, h)
			}
			ux["hints_en"] = clean
		}
	}
}

// statusCallerSeesInternalDetail reports whether this /api/status caller may read
// operator-only fields (admin token or loopback/desktop owner).
func statusCallerSeesInternalDetail(r *http.Request) bool {
	if r == nil {
		return false
	}
	// Fail closed when no admin token is configured: adminRequestAuthed fail-opens
	// in that case (same trap as the paid network/stats finding), so a token-less
	// public node would otherwise publish the operator detail to everyone.
	if adminAuthEnabled() && adminRequestAuthed(r) {
		return true
	}
	return requestFromLoopback(r) && requestHostIsLoopbackLiteral(r)
}
