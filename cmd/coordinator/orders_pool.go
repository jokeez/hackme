package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"hackme/internal/chain"
	"hackme/internal/netutil"
	"hackme/internal/sandbox"
)

const maxOrderWasmClaimBytes = 512 * 1024

type activeOrderSnap struct {
	ID        string
	RewardHMC float64
	WasmHex   string
	ChainMod  uint64
	FetchedAt int64
}

// orderManifestWasmReward extracts wasm_check_hex + reward_hmc from tasks.manifest_json
// whether the API decoded it as a JSON object or left it as a JSON string.
func orderManifestWasmReward(raw any) (wasmHex string, rewardHMC float64) {
	var mf struct {
		WasmCheckHex string  `json:"wasm_check_hex"`
		RewardHMC    float64 `json:"reward_hmc"`
	}
	switch v := raw.(type) {
	case nil:
		return "", 0
	case string:
		s := strings.TrimSpace(v)
		if s == "" || s == "<nil>" {
			return "", 0
		}
		if err := json.Unmarshal([]byte(s), &mf); err != nil {
			return "", 0
		}
	case map[string]any:
		b, err := json.Marshal(v)
		if err != nil {
			return "", 0
		}
		if err := json.Unmarshal(b, &mf); err != nil {
			return "", 0
		}
	case json.RawMessage:
		if len(v) == 0 {
			return "", 0
		}
		if err := json.Unmarshal(v, &mf); err != nil {
			return "", 0
		}
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return "", 0
		}
		if err := json.Unmarshal(b, &mf); err != nil {
			return "", 0
		}
	}
	return strings.TrimSpace(mf.WasmCheckHex), mf.RewardHMC
}

func (m *workManager) ordersAdminToken() string {
	for _, key := range []string{
		"HACKME_COORDINATOR_ORDERS_ADMIN_TOKEN",
		"HACKME_COORDINATOR_CHAIN_ADMIN_TOKEN",
		"HACKME_COORDINATOR_ADMIN_TOKEN",
	} {
		if t := strings.TrimSpace(os.Getenv(key)); t != "" {
			return t
		}
	}
	return ""
}

// liveChainMetricsFromNode returns mining_target_mod + tip from one metrics fetch
// (status merge for older nodes). Used before D1 baseline relay to avoid stale M/tip.
func (m *workManager) liveChainMetricsFromNode() chainMetricsSnap {
	base := strings.TrimRight(strings.TrimSpace(m.ordersProbeURL), "/")
	if base == "" {
		base = strings.TrimRight(strings.TrimSpace(m.targetURL), "/")
	}
	if base == "" {
		return chainMetricsSnap{}
	}
	snap := fetchChainMetricsFromNode(base)
	mergeTipFromStatus(base, &snap)
	return snap
}

// liveChainPoHModFromNode returns canonical mining_target_mod from the chain node metrics API.
func (m *workManager) liveChainPoHModFromNode() uint64 {
	snap := m.liveChainMetricsFromNode()
	if snap.HasMod && snap.Mod > 0 {
		return snap.Mod
	}
	return 0
}

// parseJSONUint64 reads a positive integer from common JSON number encodings.
func parseJSONUint64(v any) (uint64, bool) {
	switch t := v.(type) {
	case float64:
		if t > 0 {
			return uint64(t), true
		}
	case json.Number:
		if x, err := t.Int64(); err == nil && x > 0 {
			return uint64(x), true
		}
	case int:
		if t > 0 {
			return uint64(t), true
		}
	case int64:
		if t > 0 {
			return uint64(t), true
		}
	case uint64:
		if t > 0 {
			return t, true
		}
	}
	return 0, false
}

func nodeProbeBaseURL(m *workManager) string {
	base := strings.TrimRight(strings.TrimSpace(m.ordersProbeURL), "/")
	if base == "" {
		base = strings.TrimRight(strings.TrimSpace(m.targetURL), "/")
	}
	return base
}

// escrowFeeTipHeight is the tip used for Economics v2 prepaid/admin escrow coverage.
// Prefers the cached PoH tip; falls back to a live node probe so tipHeight==0 does not
// under-cover pre-fork (or invent activation height).
func (m *workManager) escrowFeeTipHeight() uint64 {
	if m == nil {
		return 0
	}
	if m.tipHeight > 0 {
		return m.tipHeight
	}
	if h, ok := m.liveCanonicalTipHeightFromNode(); ok {
		return h
	}
	return 0
}

// liveCanonicalTipHeightFromNode returns canonical chain tip height from the linked hackme-node.
func (m *workManager) liveCanonicalTipHeightFromNode() (uint64, bool) {
	base := nodeProbeBaseURL(m)
	if base == "" {
		return 0, false
	}
	cl := netutil.HTTPClientNoRedirect(2 * time.Second)
	tok := m.ordersAdminToken()

	fetch := func(path string) (uint64, bool) {
		req, err := http.NewRequest(http.MethodGet, base+path, nil)
		if err != nil {
			return 0, false
		}
		if tok != "" {
			req.Header.Set("X-Hackme-Admin-Token", tok)
		}
		resp, err := cl.Do(req)
		if err != nil {
			return 0, false
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return 0, false
		}
		var body map[string]any
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
			return 0, false
		}
		for _, key := range []string{"tip_height", "block_height", "canonical_tip_height"} {
			if h, ok := parseJSONUint64(body[key]); ok {
				return h, true
			}
		}
		return 0, false
	}

	if h, ok := fetch("/api/status"); ok {
		return h, true
	}
	return fetch("/api/metrics")
}

func (m *workManager) ordersSolveEnabled() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_COORDINATOR_ORDERS_SOLVE_RELAY")))
	if v == "" {
		return strings.TrimSpace(m.ordersProbeURL) != ""
	}
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

// baselineRelayMode returns off | dry | on | blocked for HACKME_POOL_BASELINE_RELAY.
// dry: count would-mint without POST (safe soak while hub local PoH still on).
// on/1/true: live POST /api/poh/solve-baseline — refused (→ blocked) if the hub
// still has local PoH (live /api/status signal, else mirrored env) unless the lab
// escape hatch HACKME_POOL_BASELINE_RELAY_ALLOW_LOCAL_POH=1 is set (refused in prod).
// Default off.
func (m *workManager) baselineRelayMode() string {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_POOL_BASELINE_RELAY")))
	switch v {
	case "1", "true", "yes", "on":
		if m.hubLocalPoHEnabled() && !baselineRelayAllowLocalPoH() {
			return "blocked"
		}
		return "on"
	case "dry", "shadow", "observe":
		return "dry"
	default:
		return "off"
	}
}

func chainLeaderLocalPoHEnabled() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_CHAIN_LEADER_LOCAL_POH")))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

// hubLocalPoHEnabled prefers a live hub /api/status signal over the coordinator's
// mirrored HACKME_CHAIN_LEADER_LOCAL_POH env (dual-mint gate must track the minting node).
func (m *workManager) hubLocalPoHEnabled() bool {
	if m != nil {
		if on, ok := m.probeHubLocalPoH(); ok {
			return on
		}
	}
	return chainLeaderLocalPoHEnabled()
}

func (m *workManager) probeHubLocalPoH() (enabled bool, ok bool) {
	base := strings.TrimRight(strings.TrimSpace(m.ordersProbeURL), "/")
	if base == "" {
		return false, false
	}
	cl := netutil.HTTPClientNoRedirect(2 * time.Second)
	req, err := http.NewRequest(http.MethodGet, base+"/api/status?lite=1", nil)
	if err != nil {
		return false, false
	}
	if tok := m.ordersAdminToken(); tok != "" {
		req.Header.Set("X-Hackme-Admin-Token", tok)
	}
	resp, err := cl.Do(req)
	if err != nil {
		return false, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, false
	}
	var body map[string]any
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		return false, false
	}
	for _, key := range []string{"chain_leader_local_poh", "local_solo_allowed"} {
		switch v := body[key].(type) {
		case bool:
			return v, true
		case string:
			s := strings.TrimSpace(strings.ToLower(v))
			if s == "1" || s == "true" || s == "yes" || s == "on" {
				return true, true
			}
			if s == "0" || s == "false" || s == "no" || s == "off" || s == "" {
				return false, true
			}
		}
	}
	return false, false
}

func baselineRelayAllowLocalPoH() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_POOL_BASELINE_RELAY_ALLOW_LOCAL_POH")))
	allowed := v == "1" || v == "true" || v == "yes" || v == "on"
	if !allowed {
		return false
	}
	// Production path: refuse dual-mint escape hatch even if env is set.
	if baselineRelayProductionPath() {
		log.Printf("ALARM: HACKME_POOL_BASELINE_RELAY_ALLOW_LOCAL_POH ignored on production path (refusing dual mint with RELAY=on)")
		return false
	}
	return true
}

// baselineRelayProductionPath is true outside desktop/lab (network mode or non-loopback orders URL).
func baselineRelayProductionPath() bool {
	if v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_DESKTOP_MODE"))); v == "1" || v == "true" || v == "yes" || v == "on" {
		return false
	}
	if v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_NETWORK_MODE"))); v == "1" || v == "true" || v == "yes" || v == "on" {
		return true
	}
	orders := strings.TrimSpace(os.Getenv("HACKME_COORDINATOR_ORDERS_URL"))
	if orders != "" && netutil.LooksRemoteCoordinatorURL(orders) {
		return true
	}
	return false
}

// baselineRelayEnabled is true for dry or on (enter found→baseline path).
func (m *workManager) baselineRelayEnabled() bool {
	mode := m.baselineRelayMode()
	return mode == "dry" || mode == "on"
}

func (m *workManager) relayBaselineSolve(minerAddress string, foundNonce, targetMod uint64) orderSolveRelayResult {
	out := orderSolveRelayResult{Reason: "baseline_relay_disabled"}
	mode := m.baselineRelayMode()
	if mode == "off" || mode == "blocked" {
		if mode == "blocked" {
			out.Reason = "baseline_relay_blocked_local_poh"
		}
		return out
	}
	if mode == "dry" {
		// Accept the submit path without minting — ops watch baseline_relay_would.
		out.OK = true
		out.Reason = "baseline_relay_dry"
		return out
	}
	base := strings.TrimRight(strings.TrimSpace(m.ordersProbeURL), "/")
	if base == "" || strings.TrimSpace(minerAddress) == "" {
		out.Reason = "baseline_url_or_fields_missing"
		return out
	}
	tok := m.ordersAdminToken()
	if tok == "" {
		out.Reason = "baseline_admin_token_missing"
		return out
	}
	body, _ := json.Marshal(map[string]any{
		"miner_address": minerAddress,
		"found_nonce":   foundNonce,
		"target_mod":    targetMod,
	})
	req, err := http.NewRequest(http.MethodPost, base+"/api/poh/solve-baseline", bytes.NewReader(body))
	if err != nil {
		out.Reason = "relay_build_failed"
		return out
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", tok)
	cl := netutil.HTTPClientNoRedirect(15 * time.Second)
	resp, err := cl.Do(req)
	if err != nil {
		out.Reason = "relay_http_error"
		return out
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var decoded map[string]any
	_ = json.Unmarshal(raw, &decoded)
	if resp.StatusCode != http.StatusOK {
		if r, _ := decoded["error"].(string); r != "" {
			out.Reason = r
		} else {
			out.Reason = fmt.Sprintf("relay_http_%d", resp.StatusCode)
		}
		return out
	}
	out.OK = true
	out.BlockHash, _ = decoded["block_hash"].(string)
	out.Reason = ""
	return out
}

func (m *workManager) storeChainPoHMod(mod uint64) {
	if mod == 0 {
		return
	}
	m.schedulerMu.Lock()
	m.chainPoHMod = mod
	m.schedulerMu.Unlock()
}

// chainPoHModUnlocked reads chainPoHMod/targetMod; caller must hold schedulerMu.
func (m *workManager) chainPoHModUnlocked() uint64 {
	if m.chainPoHMod > 0 {
		return m.chainPoHMod
	}
	return m.targetMod
}

func (m *workManager) activeOrderSnapshot() activeOrderSnap {
	snap, _ := m.activeOrderSnapshotStatus()
	return snap
}

// activeOrderSnapshotStatus returns the active open WASM order and whether the
// orders probe succeeded (or was skipped / served from TTL cache). probeOK=false
// means the live GET failed — callers that must not fall open to baseline mint
// should reject rather than treat the empty snap as "no order".
func (m *workManager) activeOrderSnapshotStatus() (activeOrderSnap, bool) {
	m.schedulerMu.Lock()
	defer m.schedulerMu.Unlock()
	return m.refreshActiveOrderLockedStatus()
}

// verifyOrderWasmGate re-runs the order WASM check on the coordinator; worker wasm_gate_pass is not trusted alone.
func (m *workManager) verifyOrderWasmGate(snap activeOrderSnap, nonce uint64) (bool, string) {
	if snap.ID == "" || strings.TrimSpace(snap.WasmHex) == "" {
		return true, ""
	}
	raw, err := hex.DecodeString(strings.TrimSpace(snap.WasmHex))
	if err != nil || len(raw) == 0 {
		return false, "wasm_gate_invalid_hex"
	}
	if err := sandbox.ValidateCheckWasm(context.Background(), raw); err != nil {
		return false, "wasm_gate_server_reject"
	}
	ok, execErr := sandbox.InvokeCheck(context.Background(), raw, nonce)
	if execErr != nil || !ok {
		return false, "wasm_gate_server_reject"
	}
	return true, ""
}

func (m *workManager) refreshActiveOrderLocked() activeOrderSnap {
	snap, _ := m.refreshActiveOrderLockedStatus()
	return snap
}

func (m *workManager) refreshActiveOrderLockedStatus() (activeOrderSnap, bool) {
	if strings.TrimSpace(m.ordersProbeURL) == "" {
		return m.activeOrder, true
	}
	now := time.Now().Unix()
	if m.activeOrder.ID != "" && now-m.activeOrder.FetchedAt < m.ordersProbeEverySec {
		return m.activeOrder, true
	}
	cl := netutil.HTTPClientNoRedirect(3 * time.Second)
	req, err := http.NewRequest(http.MethodGet, m.ordersProbeURL+"/api/tasks", nil)
	if err != nil {
		return activeOrderSnap{}, false
	}
	if tok := m.ordersAdminToken(); tok != "" {
		req.Header.Set("X-Hackme-Admin-Token", tok)
	}
	resp, err := cl.Do(req)
	if err != nil {
		return activeOrderSnap{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return activeOrderSnap{}, false
	}
	var body struct {
		Tasks []map[string]any `json:"tasks"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&body); err != nil {
		return activeOrderSnap{}, false
	}
	var pick map[string]any
	var pickCreated float64
	for _, row := range body.Tasks {
		if !strings.EqualFold(strings.TrimSpace(fmt.Sprintf("%v", row["status"])), "open") {
			continue
		}
		cr, _ := row["created_at"].(float64)
		// Oldest open order first — fair FIFO for paying customers.
		if pick == nil || cr < pickCreated {
			pick, pickCreated = row, cr
		}
	}
	if pick == nil {
		m.activeOrder = activeOrderSnap{}
		return activeOrderSnap{}, true
	}
	id := strings.TrimSpace(fmt.Sprintf("%v", pick["id"]))
	// API may return manifest_json as a JSON object (map) or as a JSON string.
	// fmt.Sprintf("%v", map) is NOT valid JSON — that used to drop wasm and leave
	// scheduler_mode=orders with leases but no order_task_id on claims (progress stuck at 0).
	wasmHex, mfReward := orderManifestWasmReward(pick["manifest_json"])
	// Open paid order on hub but unclaimable WASM: fail closed for baseline mint
	// (probeOK=false) so D1 cannot divert subsidy while customers still have open tasks.
	if wasmHex == "" {
		m.activeOrder = activeOrderSnap{}
		return activeOrderSnap{}, false
	}
	raw, err := hex.DecodeString(wasmHex)
	if err != nil || len(raw) == 0 || len(raw) > maxOrderWasmClaimBytes {
		m.activeOrder = activeOrderSnap{}
		return activeOrderSnap{}, false
	}
	if err := sandbox.ValidateCheckWasm(context.Background(), raw); err != nil {
		m.activeOrder = activeOrderSnap{}
		return activeOrderSnap{}, false
	}
	reward, _ := pick["reward"].(float64)
	if reward <= 0 {
		reward = mfReward
	}
	// Order solves are validated on-chain against PoHTargetMod (see chain.SubmitOrderPoHSolve).
	// Issuing pool-retarget M here made fleet finds fail with
	// "invalid poh solution for submitted target_mod" while scheduler_mode=orders.
	if live := m.liveChainPoHModFromNode(); live > 0 {
		m.chainPoHMod = live
	}
	orderMod := m.chainPoHModUnlocked()
	if orderMod == 0 {
		orderMod = m.clampTargetMod(m.targetMod)
	}
	snap := activeOrderSnap{
		ID:        id,
		RewardHMC: reward,
		WasmHex:   wasmHex,
		ChainMod:  orderMod,
		FetchedAt: now,
	}
	m.activeOrder = snap
	return snap, true
}

type orderSolveRelayResult struct {
	OK        bool
	BlockHash string
	Reason    string
}

func (m *workManager) relayOrderSolve(minerAddress string, foundNonce, targetMod uint64, orderTaskID string) orderSolveRelayResult {
	out := orderSolveRelayResult{Reason: "orders_solve_disabled"}
	if !m.ordersSolveEnabled() {
		return out
	}
	base := strings.TrimRight(strings.TrimSpace(m.ordersProbeURL), "/")
	if base == "" || strings.TrimSpace(orderTaskID) == "" || strings.TrimSpace(minerAddress) == "" {
		out.Reason = "orders_url_or_fields_missing"
		return out
	}
	tok := m.ordersAdminToken()
	if tok == "" {
		out.Reason = "orders_admin_token_missing"
		return out
	}
	body, _ := json.Marshal(map[string]any{
		"miner_address": minerAddress,
		"found_nonce":   foundNonce,
		"target_mod":    targetMod,
		"order_task_id": orderTaskID,
	})
	req, err := http.NewRequest(http.MethodPost, base+"/api/poh/solve-order", bytes.NewReader(body))
	if err != nil {
		out.Reason = "relay_build_failed"
		return out
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", tok)
	cl := netutil.HTTPClientNoRedirect(15 * time.Second)
	resp, err := cl.Do(req)
	if err != nil {
		out.Reason = "relay_http_error"
		return out
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var decoded map[string]any
	_ = json.Unmarshal(raw, &decoded)
	if resp.StatusCode != http.StatusOK {
		if r, _ := decoded["error"].(string); r != "" {
			out.Reason = r
		} else {
			out.Reason = fmt.Sprintf("relay_http_%d", resp.StatusCode)
		}
		return out
	}
	out.OK = true
	out.BlockHash, _ = decoded["block_hash"].(string)
	out.Reason = ""
	return out
}

func configTruthy(cfg map[string]any, keys ...string) bool {
	if cfg == nil {
		return false
	}
	for _, k := range keys {
		v, ok := cfg[k]
		if !ok || v == nil {
			continue
		}
		switch t := v.(type) {
		case bool:
			if t {
				return true
			}
		case string:
			s := strings.TrimSpace(strings.ToLower(t))
			if s == "1" || s == "true" || s == "yes" || s == "on" {
				return true
			}
		case float64:
			if t != 0 {
				return true
			}
		case int:
			if t != 0 {
				return true
			}
		case json.Number:
			if x, err := t.Float64(); err == nil && x != 0 {
				return true
			}
		}
	}
	return false
}

func configString(cfg map[string]any, keys ...string) string {
	if cfg == nil {
		return ""
	}
	for _, k := range keys {
		v, ok := cfg[k]
		if !ok || v == nil {
			continue
		}
		switch t := v.(type) {
		case string:
			if s := strings.TrimSpace(t); s != "" {
				return s
			}
		}
	}
	return ""
}

func configFloat(cfg map[string]any, keys ...string) float64 {
	if cfg == nil {
		return 0
	}
	for _, k := range keys {
		v, ok := cfg[k]
		if !ok || v == nil {
			continue
		}
		switch t := v.(type) {
		case float64:
			return t
		case int:
			return float64(t)
		case json.Number:
			if x, err := t.Float64(); err == nil {
				return x
			}
		case string:
			if x, err := strconv.ParseFloat(strings.TrimSpace(t), 64); err == nil {
				return x
			}
		}
	}
	return 0
}

func configInt(cfg map[string]any, keys ...string) int {
	if cfg == nil {
		return 0
	}
	for _, k := range keys {
		v, ok := cfg[k]
		if !ok || v == nil {
			continue
		}
		switch t := v.(type) {
		case float64:
			return int(t)
		case int:
			return t
		case json.Number:
			if x, err := t.Int64(); err == nil {
				return int(x)
			}
		case string:
			if x, err := strconv.Atoi(strings.TrimSpace(t)); err == nil {
				return x
			}
		}
	}
	return 0
}

func (m *workManager) attachPoHOrderEnabled() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_COORDINATOR_ATTACH_POH_ORDER")))
	if v == "0" || v == "false" || v == "no" || v == "off" {
		return false
	}
	return true
}

// attachPoHOrderFromFuzzConfig creates a chain PoH order on ORDERS_URL when a
// pool-distributed campaign asks for create_poh_order/attach_poh_order.
// Workerpoh fleets then auto-switch into scheduler_mode=orders — no workerfuzz needed for that rail.
func (m *workManager) attachPoHOrderFromFuzzConfig(campaignID string, cfg map[string]any) map[string]any {
	out := map[string]any{"ok": false, "skipped": true}
	if m == nil || !m.attachPoHOrderEnabled() {
		out["reason"] = "attach_disabled"
		return out
	}
	if !configTruthy(cfg, "attach_poh_order", "create_poh_order") {
		out["reason"] = "flag_off"
		return out
	}
	base := strings.TrimRight(strings.TrimSpace(m.ordersProbeURL), "/")
	if base == "" {
		out["reason"] = "orders_url_missing"
		out["skipped"] = false
		return out
	}
	tok := m.ordersAdminToken()
	if tok == "" {
		out["reason"] = "orders_admin_token_missing"
		out["skipped"] = false
		return out
	}
	wasmHex, wasmSource := sandbox.ResolvePoHOrderGateWasmHex(cfg)
	if wasmHex == "" {
		out["reason"] = "wasm_missing"
		out["skipped"] = false
		return out
	}
	raw, err := hex.DecodeString(wasmHex)
	if err != nil || len(raw) == 0 || len(raw) > maxOrderWasmClaimBytes {
		out["reason"] = "wasm_invalid"
		out["skipped"] = false
		return out
	}
	if err := sandbox.ValidateCheckWasm(context.Background(), raw); err != nil {
		out["reason"] = "wasm_validation_failed"
		out["skipped"] = false
		return out
	}
	orderID := configString(cfg, "poh_order_id", "order_id")
	if orderID == "" {
		cid := strings.TrimSpace(campaignID)
		if cid == "" {
			out["reason"] = "order_id_missing"
			out["skipped"] = false
			return out
		}
		orderID = "order-pool-" + cid
	}
	reward := configFloat(cfg, "poh_reward_hmc", "reward_hmc")
	if reward <= 0 {
		reward = 0.05
	}
	target := configInt(cfg, "poh_target_solves", "target_solves")
	if target < 1 {
		target = 1
	}
	charged := configFloat(cfg, "poh_customer_charged_hmc")
	needUnits := chain.HMCToUnits(reward) * uint64(target)
	chargedUnits := chain.HMCToUnits(charged)
	// Publish-scoped register never reaches this attach. A customer campaign
	// that did must show a prepaid stamp that covers reward × target in units.
	// An admin register with no stamp is operator-funded from the hub wallet.
	if configTruthy(cfg, "orders_publish") && (chargedUnits == 0 || needUnits > chargedUnits) {
		out["reason"] = "poh_reward_unpaid"
		out["skipped"] = false
		return out
	}
	if chargedUnits > 0 && needUnits > chargedUnits {
		out["reason"] = "poh_reward_unpaid"
		out["skipped"] = false
		return out
	}
	diff := configInt(cfg, "poh_difficulty_score", "difficulty_score")
	if diff < 1 {
		diff = 10
	}
	payer := configString(cfg, "poh_payer_ref", "payer_ref")
	if payer == "" {
		payer = "pool-attach:" + strings.TrimSpace(campaignID)
	}
	manifest := map[string]any{
		"id":               orderID,
		"kind":             "synthetic_poh_v1",
		"reward_hmc":       reward,
		"difficulty_score": diff,
		"target_solves":    target,
		"payer_ref":        payer,
		"wasm_check_hex":   wasmHex,
	}
	body, _ := json.Marshal(manifest)
	req, err := http.NewRequest(http.MethodPost, base+"/api/tasks", bytes.NewReader(body))
	if err != nil {
		out["reason"] = "build_failed"
		out["skipped"] = false
		return out
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", tok)
	cl := netutil.HTTPClientNoRedirect(20 * time.Second)
	resp, err := cl.Do(req)
	if err != nil {
		out["reason"] = "http_error"
		out["skipped"] = false
		out["detail"] = err.Error()
		return out
	}
	defer resp.Body.Close()
	rawBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var decoded map[string]any
	_ = json.Unmarshal(rawBody, &decoded)
	errText, _ := decoded["error"].(string)
	if resp.StatusCode == http.StatusOK {
		out["ok"] = true
		out["skipped"] = false
		out["order_id"] = orderID
		out["prepaid_hmc"] = decoded["prepaid_hmc"]
		out["total_debit_hmc"] = decoded["total_debit_hmc"]
		out["poh_wasm_source"] = wasmSource
		m.mu.Lock()
		m.activeOrder = activeOrderSnap{} // force refresh on next claim
		m.mu.Unlock()
		return out
	}
	if resp.StatusCode == http.StatusBadRequest && strings.Contains(strings.ToLower(errText), "already exists") {
		out["ok"] = true
		out["skipped"] = false
		out["order_id"] = orderID
		out["reason"] = "already_exists"
		m.mu.Lock()
		m.activeOrder = activeOrderSnap{}
		m.mu.Unlock()
		return out
	}
	out["skipped"] = false
	if errText != "" {
		out["reason"] = errText
	} else {
		out["reason"] = fmt.Sprintf("http_%d", resp.StatusCode)
	}
	out["order_id"] = orderID
	return out
}
