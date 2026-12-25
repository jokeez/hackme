package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"hackme/internal/netutil"
	"hackme/internal/poolauth"
	"hackme/internal/workerid"
)

type workerSettlementStateEntry struct {
	SettledHMC float64 `json:"settled_hmc"`
	SettledSUP float64 `json:"settled_sup,omitempty"`
	// SessionAnchor* floors unpaid after a coordinator accrual reset (settler rebase).
	SessionAnchorHMC float64 `json:"session_anchor_hmc,omitempty"`
	SessionAnchorSUP float64 `json:"session_anchor_sup,omitempty"`
	PayoutAddress    string  `json:"payout_address,omitempty"`
	LastTxHash       string  `json:"last_tx_hash,omitempty"`
	LastSettleUnix   int64   `json:"last_settle_unix,omitempty"`
	// PendingSettle is the payout script's anti-double-pay marker. It must
	// survive any Go round-trip of this file (report #13).
	PendingSettle json.RawMessage `json:"pending_settle,omitempty"`
}

// settlementUnpaidHMC matches workersettle.ComputeAccrualDelta (float display path):
//   - accrued >= settled → lifetime watermark (settled); ignore stale session_anchor
//   - settled > accrued  → coordinator rebase; unpaid is growth above session_anchor
func settlementUnpaidHMC(accrued float64, ent workerSettlementStateEntry) float64 {
	if accrued < 0 {
		accrued = 0
	}
	settled := ent.SettledHMC
	if settled < 0 {
		settled = 0
	}
	anchor := ent.SessionAnchorHMC
	if anchor < 0 {
		anchor = 0
	}
	var baseline float64
	if settled > accrued {
		baseline = anchor
		if baseline == 0 || accrued < baseline {
			baseline = accrued
		}
	} else {
		baseline = settled
	}
	unpaid := accrued - baseline
	if unpaid < 0 {
		return 0
	}
	return unpaid
}

func settlementUnpaidSUP(accrued float64, ent workerSettlementStateEntry) float64 {
	if accrued < 0 {
		accrued = 0
	}
	settled := ent.SettledSUP
	if settled < 0 {
		settled = 0
	}
	anchor := ent.SessionAnchorSUP
	if anchor < 0 {
		anchor = 0
	}
	var baseline float64
	if settled > accrued {
		baseline = anchor
		if baseline == 0 || accrued < baseline {
			baseline = accrued
		}
	} else {
		baseline = settled
	}
	unpaid := accrued - baseline
	if unpaid < 0 {
		return 0
	}
	return unpaid
}

type workerSettlementMeta struct {
	LastForceUnix int64 `json:"last_force_unix,omitempty"`
}

type workerSettlementState struct {
	Workers map[string]workerSettlementStateEntry `json:"workers"`
	Meta    workerSettlementMeta                  `json:"meta,omitempty"`
}

func workerPayoutMapFromEnv() map[string]string {
	raw := poolauth.WorkerPayoutMapRaw()
	out := map[string]string{}
	for _, part := range strings.Split(raw, ",") {
		p := strings.TrimSpace(part)
		if p == "" || !strings.Contains(p, "=") {
			continue
		}
		k, v, _ := strings.Cut(p, "=")
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if k != "" && v != "" {
			out[k] = v
		}
	}
	return out
}

func canonicalSettlementStateURL() string {
	if u := strings.TrimSpace(os.Getenv("HACKME_SETTLEMENT_CANONICAL_URL")); u != "" {
		return u
	}
	return "https://hackme.tech/api/settlement/canonical.json"
}

func canonicalSettlementStateFile() string {
	for _, key := range []string{"HACKME_SETTLEMENT_CANONICAL_FILE", "SETTLEMENT_CANONICAL_JSON"} {
		if p := strings.TrimSpace(os.Getenv(key)); p != "" {
			return p
		}
	}
	for _, candidate := range []string{
		filepath.Join(filepath.Dir(workerSettlementStatePath()), "settlement_canonical_public.json"),
		func() string {
			if dd := strings.TrimSpace(os.Getenv("HACKME_DATA_DIR")); dd != "" {
				return filepath.Join(dd, "settlement_canonical_public.json")
			}
			return ""
		}(),
		filepath.Join("data", "settlement_canonical_public.json"),
	} {
		if candidate == "" || candidate == "." {
			continue
		}
		if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
			return candidate
		}
	}
	return ""
}

func readCanonicalSettlementStateFile(path string) (workerSettlementState, error) {
	var out workerSettlementState
	raw, err := os.ReadFile(path)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, err
	}
	if out.Workers == nil {
		out.Workers = map[string]workerSettlementStateEntry{}
	}
	return out, nil
}

var settlementCanonicalHTTPOnce sync.Once
var settlementCanonicalHTTP *http.Client

func settlementCanonicalHTTPClient() *http.Client {
	settlementCanonicalHTTPOnce.Do(func() {
		// Same floor as wallet/curl: never follow redirects (token-less but still SSRF).
		c := netutil.HTTPClientNoRedirect(2 * time.Second)
		c.Transport = &http.Transport{
			Proxy:                 nil,
			ForceAttemptHTTP2:     false,
			TLSHandshakeTimeout:   3 * time.Second,
			ResponseHeaderTimeout: 2 * time.Second,
		}
		settlementCanonicalHTTP = c
	})
	return settlementCanonicalHTTP
}

func fetchCanonicalSettlementStateHTTP(ctx context.Context) (workerSettlementState, error) {
	var out workerSettlementState
	url := canonicalSettlementStateURL()
	if !netutil.SafeHTTPURLForEgressAllowLab(url) {
		return out, fmt.Errorf("canonical settlement url not safe for egress")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return out, err
	}
	req.Header.Set("User-Agent", "HackMe-node-settlement/1")
	resp, err := settlementCanonicalHTTPClient().Do(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return out, fmt.Errorf("canonical settlement http %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, err
	}
	if out.Workers == nil {
		out.Workers = map[string]workerSettlementStateEntry{}
	}
	return out, nil
}

// fetchCanonicalSettlementState returns live canonical HTTP only.
// A stale on-disk settlement_canonical_public.json must NOT be treated as live
// canonical for merge: when /api/settlement/canonical.json is 404/unreachable,
// merging that snapshot re-poisons settled_hmc upward, repair clamps it to
// accrued, and the wallet UI shows permanent 0 pending while settled tracks
// payout forever.
func fetchCanonicalSettlementState(ctx context.Context) (workerSettlementState, error) {
	remote, remoteErr := fetchCanonicalSettlementStateHTTP(ctx)
	if remoteErr != nil {
		return workerSettlementState{}, remoteErr
	}
	go persistCanonicalSettlementSnapshot(remote)
	return remote, nil
}

// remapCanonicalPseudonymKeys restores raw worker ids on a public canonical
// response so desktop merge still finds the local settlement row.
func remapCanonicalPseudonymKeys(remote workerSettlementState, local map[string]workerSettlementStateEntry, workers map[string]any) workerSettlementState {
	if len(remote.Workers) == 0 {
		return remote
	}
	out := workerSettlementState{Workers: map[string]workerSettlementStateEntry{}, Meta: remote.Meta}
	pseudoToRaw := map[string]string{}
	for id := range local {
		if p := publicWorkerPseudoKey(id); p != "" {
			pseudoToRaw[p] = id
		}
	}
	for id := range workers {
		if p := publicWorkerPseudoKey(id); p != "" {
			if _, ok := pseudoToRaw[p]; !ok {
				pseudoToRaw[p] = id
			}
		}
	}
	for wid, ent := range remote.Workers {
		key := wid
		if raw, ok := pseudoToRaw[wid]; ok {
			key = raw
		}
		out.Workers[key] = ent
	}
	return out
}

// mergeCanonicalSettlementState applies VPS-published settlement rows into local state.
// Returns true when any settled/sup/meta field advanced (caller should persist).
func mergeCanonicalSettlementState(local *workerSettlementState, remote workerSettlementState) bool {
	if local == nil {
		return false
	}
	if local.Workers == nil {
		local.Workers = map[string]workerSettlementStateEntry{}
	}
	changed := false
	for wid, ent := range remote.Workers {
		cur := local.Workers[wid]
		rowChanged := false
		// Fresher VPS settle is authoritative — may lower settled after a poisoned
		// local snapshot previously clamped settled up to accrued.
		if ent.LastSettleUnix > cur.LastSettleUnix {
			if ent.SettledHMC != cur.SettledHMC {
				cur.SettledHMC = ent.SettledHMC
				rowChanged = true
			}
			if ent.SettledSUP != cur.SettledSUP {
				cur.SettledSUP = ent.SettledSUP
				rowChanged = true
			}
			if ent.SessionAnchorHMC > 0 && ent.SessionAnchorHMC != cur.SessionAnchorHMC {
				cur.SessionAnchorHMC = ent.SessionAnchorHMC
				rowChanged = true
			}
			if ent.SessionAnchorSUP > 0 && ent.SessionAnchorSUP != cur.SessionAnchorSUP {
				cur.SessionAnchorSUP = ent.SessionAnchorSUP
				rowChanged = true
			}
			if strings.TrimSpace(ent.PayoutAddress) != "" {
				cur.PayoutAddress = ent.PayoutAddress
			}
			if strings.TrimSpace(ent.LastTxHash) != "" {
				cur.LastTxHash = ent.LastTxHash
			}
			cur.LastSettleUnix = ent.LastSettleUnix
			rowChanged = true
		} else if cur.LastSettleUnix == 0 && ent.LastSettleUnix > 0 && ent.SettledHMC > cur.SettledHMC {
			// Bootstrap only: local never settled; require remote timestamp (H7 — no unsigned raise).
			cur.SettledHMC = ent.SettledHMC
			if ent.SettledSUP > cur.SettledSUP {
				cur.SettledSUP = ent.SettledSUP
			}
			if strings.TrimSpace(ent.PayoutAddress) != "" {
				cur.PayoutAddress = ent.PayoutAddress
			}
			if strings.TrimSpace(ent.LastTxHash) != "" {
				cur.LastTxHash = ent.LastTxHash
			}
			cur.LastSettleUnix = ent.LastSettleUnix
			rowChanged = true
		} else if cur.LastSettleUnix == 0 && ent.LastSettleUnix > 0 && ent.SettledSUP > cur.SettledSUP {
			cur.SettledSUP = ent.SettledSUP
			if strings.TrimSpace(ent.PayoutAddress) != "" {
				cur.PayoutAddress = ent.PayoutAddress
			}
			if strings.TrimSpace(ent.LastTxHash) != "" {
				cur.LastTxHash = ent.LastTxHash
			}
			cur.LastSettleUnix = ent.LastSettleUnix
			rowChanged = true
		}
		if rowChanged {
			local.Workers[wid] = cur
			changed = true
		}
	}
	if remote.Meta.LastForceUnix > local.Meta.LastForceUnix {
		local.Meta.LastForceUnix = remote.Meta.LastForceUnix
		changed = true
	}
	return changed
}

func persistWorkerSettlementState(path string, state workerSettlementState) {
	if strings.TrimSpace(path) == "" {
		return
	}
	if err := withSettlementStateLock(path, func() error {
		b, err := json.MarshalIndent(state, "", "  ")
		if err != nil {
			return err
		}
		return atomicWriteFile(path, b, 0o600)
	}); err != nil {
		log.Printf("settlement: persist worker state failed path=%s: %v", path, err)
	}
}

func persistCanonicalSettlementSnapshot(st workerSettlementState) {
	p := canonicalSettlementStateFile()
	if p == "" {
		return
	}
	if err := withSettlementStateLock(p, func() error {
		b, err := json.MarshalIndent(st, "", "  ")
		if err != nil {
			return err
		}
		return atomicWriteFile(p, b, 0o600)
	}); err != nil {
		log.Printf("settlement: persist canonical snapshot failed path=%s: %v", p, err)
	}
}

// atomicWriteFile writes via temp+rename so concurrent readers never see a
// truncate-then-write hole (Windows settlement display corruption class).
func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("empty path")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp.*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	_ = os.Chmod(tmpName, perm)
	if err := replaceFileAtomic(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func parseAnyFloat(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case float32:
		return float64(t)
	case int:
		return float64(t)
	case int64:
		return float64(t)
	case int32:
		return float64(t)
	case uint64:
		return float64(t)
	case uint32:
		return float64(t)
	case json.Number:
		f, _ := t.Float64()
		return f
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(t), 64)
		return f
	default:
		return 0
	}
}

func workerSettlementStatePath() string {
	if p := strings.TrimSpace(os.Getenv("HACKME_WORKER_SETTLEMENT_STATE_FILE")); p != "" {
		return p
	}
	if p := strings.TrimSpace(os.Getenv("WORKER_SETTLEMENT_STATE_FILE")); p != "" {
		return p
	}
	if dd := strings.TrimSpace(os.Getenv("HACKME_DATA_DIR")); dd != "" {
		return filepath.Join(dd, "worker_settlement_state.json")
	}
	return filepath.Join("data", "worker_settlement_state.json")
}

func settlementWindowConfigNow() (minSettleHMC float64, dailyForceIntervalSec int64, dailyMinSettleHMC float64) {
	minSettleHMC = 0.01
	if v := strings.TrimSpace(os.Getenv("MIN_SETTLE_HMC")); v != "" {
		if n, err := strconv.ParseFloat(v, 64); err == nil && n > 0 {
			minSettleHMC = n
		}
	}
	dailyForceIntervalSec = 86400
	if v := strings.TrimSpace(os.Getenv("DAILY_FORCE_INTERVAL_SEC")); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			dailyForceIntervalSec = n
		}
	}
	dailyMinSettleHMC = 0.0001
	if v := strings.TrimSpace(os.Getenv("DAILY_MIN_SETTLE_HMC")); v != "" {
		if n, err := strconv.ParseFloat(v, 64); err == nil && n > 0 {
			dailyMinSettleHMC = n
		}
	}
	return minSettleHMC, dailyForceIntervalSec, dailyMinSettleHMC
}

// workerSettlementExposeSensitive gates real worker ids / breakdown / local paths.
func workerSettlementExposeSensitive(r *http.Request) bool {
	return hasValidAdminAuth(r) || (requestFromLoopback(r) && requestHostIsLoopbackLiteral(r))
}

// resolveDesktopSettlementWorkerID picks the coordinator worker row for this PC.
// Autostart / external workerpoh often use worker-<host>-pc while DefaultDesktop()
// is only worker-<host> — exact-key miss made #wallet pending settlement show 0.
func (a *app) resolveDesktopSettlementWorkerID(workers map[string]any, configuredID string) string {
	logRoot := filepath.Join(resolveWorkerRepoRoot(strings.TrimSpace(a.dataDir)), "logs")
	fromLog := workerIDFromLatestWorkerpohLog(logRoot)
	def := workerid.DefaultDesktop()
	candidates := make([]string, 0, 4)
	for _, c := range []string{configuredID, fromLog, def} {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		dup := false
		for _, e := range candidates {
			if e == c {
				dup = true
				break
			}
		}
		if !dup {
			candidates = append(candidates, c)
		}
	}
	for _, c := range candidates {
		if _, ok := workers[c]; ok {
			return c
		}
	}
	// Prefix soft-match: worker-kapa ↔ worker-kapa-pc
	best := ""
	bestPay := -1.0
	for _, c := range candidates {
		for id, v := range workers {
			if id != c && !strings.HasPrefix(id, c+"-") && !strings.HasPrefix(c, id+"-") {
				continue
			}
			pay := parseAnyFloat(mapFromAny(v)["payout_hmc"])
			if best == "" || pay > bestPay {
				best = id
				bestPay = pay
			}
		}
		if best != "" {
			return best
		}
	}
	nodeAddr := strings.TrimSpace(a.nodeID)
	if nodeAddr != "" {
		best = ""
		bestPay = -1.0
		for id, v := range workers {
			row := mapFromAny(v)
			if !strings.EqualFold(strings.TrimSpace(asString(row["payout_address"])), nodeAddr) {
				continue
			}
			pay := parseAnyFloat(row["payout_hmc"])
			if best == "" || pay > bestPay {
				best = id
				bestPay = pay
			}
		}
		if best != "" {
			return best
		}
	}
	if configuredID != "" {
		return configuredID
	}
	if fromLog != "" {
		return fromLog
	}
	return def
}

func (a *app) handleWorkerSettlement(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !a.allowRate("worker_settlement:"+clientIP(r), 20) {
		http.Error(w, "rate limit", http.StatusTooManyRequests)
		return
	}
	lite := strings.TrimSpace(r.URL.Query().Get("lite")) == "1"
	base := a.coordinatorBaseURL()
	if base == "" {
		writeJSON(w, map[string]any{
			"ok":     false,
			"reason": "coordinator_not_configured",
		})
		return
	}
	fetchTimeout := 8 * time.Second
	if lite {
		fetchTimeout = 2 * time.Second
	}
	ctx, cancel := context.WithTimeout(r.Context(), fetchTimeout)
	defer cancel()
	// Settlement unpaid must use raw worker ids (details=1). Public work/stats
	// re-keys workers to blake3 pseudonyms, which cannot match settlement state.
	// Never attach the node coordinator admin token for anonymous remote callers
	// (relay amp + privileged details=1 — sibling of by-wallet/marketplace).
	var ws map[string]any
	var statsStale bool
	var err error
	useAdminDetails := !lite && workerSettlementExposeSensitive(r)
	if useAdminDetails {
		ws, statsStale, err = a.resolveCoordinatorWorkStatsAdmin(ctx, base)
	} else {
		ws, statsStale, err = a.resolveCoordinatorWorkStats(ctx, base, false)
	}
	if err != nil || ws == nil {
		if !useAdminDetails {
			if cached, _, ok := copyCachedWorkStats(workStatsCacheStaleMaxSec); ok && cached != nil {
				ws = cached
				statsStale = true
				err = nil
			}
		}
	}
	if err != nil || ws == nil {
		msg := "coordinator_unavailable"
		if err != nil {
			msg = err.Error()
		}
		writeJSON(w, map[string]any{
			"ok":      false,
			"reason":  "coordinator_unavailable",
			"message": msg,
			"source":  settlementSourceLabel(r, base),
		})
		return
	}
	statePath := workerSettlementStatePath()
	state := workerSettlementState{Workers: map[string]workerSettlementStateEntry{}}
	if raw, err := os.ReadFile(statePath); err == nil {
		_ = json.Unmarshal(raw, &state)
		if state.Workers == nil {
			state.Workers = map[string]workerSettlementStateEntry{}
		}
	}
	canonTimeout := 3 * time.Second
	if lite {
		canonTimeout = 2 * time.Second
	}
	canonCtx, canonCancel := context.WithTimeout(context.Background(), canonTimeout)
	if canon, err := fetchCanonicalSettlementState(canonCtx); err == nil {
		// In-memory only. Do not persist from this public GET (report #13):
		// rewriting the shared ledger dropped the payout script's pending_settle.
		canon = remapCanonicalPseudonymKeys(canon, state.Workers, coordinatorWorkersMap(ws))
		_ = mergeCanonicalSettlementState(&state, canon)
	}
	canonCancel()
	ensureCoordinatorWorkersMap(ws)
	_ = repairWorkerSettlementState(&state, coordinatorWorkersMap(ws))
	workers := coordinatorWorkersMap(ws)
	minSettleHMC, dailyForceIntervalSec, dailyMinSettleHMC := settlementWindowConfigNow()
	minSettleSUP := 0.01
	if v := strings.TrimSpace(os.Getenv("MIN_SETTLE_SUP")); v != "" {
		if n, err := strconv.ParseFloat(v, 64); err == nil && n > 0 {
			minSettleSUP = n
		}
	}
	nowUnix := time.Now().Unix()
	lastForceUnix := state.Meta.LastForceUnix
	if lastForceUnix < 0 {
		lastForceUnix = 0
	}
	nextSweepUnix := lastForceUnix + dailyForceIntervalSec
	if nextSweepUnix < nowUnix {
		nextSweepUnix = nowUnix
	}
	etaSec := nextSweepUnix - nowUnix
	if etaSec < 0 {
		etaSec = 0
	}
	coordOmittedBreakdown := len(workers) == 0 && asUint64(ws["workers_count"]) > 0
	payoutMap := workerPayoutMapFromEnv()
	displayWallet := settlementDisplayWalletAddress(a.nodeID, payoutMap)
	a.workerMu.Lock()
	configuredWorkerID := strings.TrimSpace(a.workerID)
	a.workerMu.Unlock()
	walletAccrued, _, walletUnpaid, accrualSource := walletAccrualFromCoordinator(ws, state.Workers, a.nodeID, configuredWorkerID, payoutMap, a.workerProcessRunning())
	walletAccruedSUP, _, walletUnpaidSUP := walletAccrualSUPFromCoordinator(ws, state.Workers, a.nodeID, configuredWorkerID, payoutMap)
	var walletSettled, walletSettledSUP float64
	// Prefer the live workerpoh id (often worker-<host>-pc) over DefaultDesktop()
	// worker-<host>, which otherwise zeroes "pending settlement" on #wallet.
	desktopWorkerID := a.resolveDesktopSettlementWorkerID(workers, configuredWorkerID)
	var desktopWorkerAccrued float64
	if row := mapFromAny(workers[desktopWorkerID]); len(row) > 0 {
		desktopWorkerAccrued = parseAnyFloat(row["payout_hmc"])
		if desktopWorkerAccrued < 0 {
			desktopWorkerAccrued = 0
		}
	}
	// Pending is unsettled accrual only — never fall back to lifetime payout_hmc
	// (that made coordinator_pending_hmc look like ~full history when unpaid was 0).
	coordinatorPending := walletUnpaid
	if coordinatorPending < 0 {
		coordinatorPending = 0
	}
	_ = desktopWorkerAccrued // retained for coordinator_raw_payout_hmc below
	var totalAccrued, totalSettled, totalUnpaid float64
	var totalAccruedSUP, totalSettledSUP, totalUnpaidSUP float64
	workersKeys := asString(ws["workers_keys"])
	joinedWorkers := 0
	for workerID, v := range workers {
		if coordOmittedBreakdown && workerID == "worker-active" {
			continue
		}
		if !publicSettlementRowJoinable(workersKeys, workerID, state.Workers) {
			continue
		}
		joinedWorkers++
		row := mapFromAny(v)
		ent := state.Workers[workerID]
		accrued := parseAnyFloat(row["payout_hmc"])
		if accrued < 0 {
			accrued = 0
		}
		settled := ent.SettledHMC
		if settled < 0 {
			settled = 0
		}
		unpaid := settlementUnpaidHMC(accrued, ent)
		totalAccrued += accrued
		totalSettled += settled
		totalUnpaid += unpaid
		accruedSUP := parseAnyFloat(row["payout_sup"])
		if accruedSUP < 0 {
			accruedSUP = 0
		}
		settledSUP := ent.SettledSUP
		if settledSUP < 0 {
			settledSUP = 0
		}
		totalAccruedSUP += accruedSUP
		totalSettledSUP += settledSUP
		totalUnpaidSUP += settlementUnpaidSUP(accruedSUP, ent)
	}
	if strings.TrimSpace(a.nodeID) == "" {
		accrualSource = "fleet_aggregate"
	}
	// All workers routed to one payout wallet via WORKER_PAYOUT_MAP — fleet totals for settlement ops only.
	payoutWalletUnpaidHMC := walletUnpaid
	payoutWalletAccruedHMC := walletAccrued
	payoutWalletUnpaidSUP := walletUnpaidSUP
	if len(payoutMap) > 0 && totalUnpaid >= 0 {
		targets := map[string]struct{}{}
		for _, t := range payoutMap {
			t = strings.TrimSpace(t)
			if strings.HasPrefix(t, "HMC-") {
				targets[strings.ToLower(t)] = struct{}{}
			}
		}
		if len(targets) == 1 {
			payoutWalletAccruedHMC = totalAccrued
			payoutWalletUnpaidHMC = totalUnpaid
			payoutWalletUnpaidSUP = totalUnpaidSUP
			if accrualSource == "none" {
				accrualSource = "unified_payout_map"
			}
		}
	}
	settlementScanSec := int64(120)
	if v := strings.TrimSpace(os.Getenv("SETTLEMENT_TIMER_SEC")); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			settlementScanSec = n
		}
	}
	nextScanUnix := nowUnix + settlementScanSec
	scanEtaSec := settlementScanSec
	workerBreakdown := map[string]any{}
	for workerID, v := range workers {
		if coordOmittedBreakdown && workerID == "worker-active" {
			continue
		}
		if !publicSettlementRowJoinable(workersKeys, workerID, state.Workers) {
			continue
		}
		row := mapFromAny(v)
		accrued := parseAnyFloat(row["payout_hmc"])
		if accrued < 0 {
			accrued = 0
		}
		ent := state.Workers[workerID]
		settled := ent.SettledHMC
		if settled < 0 {
			settled = 0
		}
		accruedSUP := parseAnyFloat(row["payout_sup"])
		if accruedSUP < 0 {
			accruedSUP = 0
		}
		settledSUP := ent.SettledSUP
		if settledSUP < 0 {
			settledSUP = 0
		}
		workerBreakdown[workerID] = map[string]any{
			"accrued_hmc": accrued,
			"settled_hmc": settled,
			"unpaid_hmc":  settlementUnpaidHMC(accrued, ent),
			"accrued_sup": accruedSUP,
			"settled_sup": settledSUP,
			"unpaid_sup":  settlementUnpaidSUP(accruedSUP, ent),
		}
	}
	desktopWorkerUnpaidHMC := 0.0
	desktopWorkerAccruedHMC := 0.0
	desktopWorkerSettledHMC := 0.0
	if bd, ok := workerBreakdown[desktopWorkerID].(map[string]any); ok {
		desktopWorkerAccruedHMC = parseAnyFloat(bd["accrued_hmc"])
		desktopWorkerSettledHMC = parseAnyFloat(bd["settled_hmc"])
		desktopWorkerUnpaidHMC = parseAnyFloat(bd["unpaid_hmc"])
		// Dashboard: this PC worker unsettled accrual, not fleet-wide pool total.
		walletAccrued = desktopWorkerAccruedHMC
		walletSettled = desktopWorkerSettledHMC
		walletUnpaid = desktopWorkerUnpaidHMC
		walletAccruedSUP = parseAnyFloat(bd["accrued_sup"])
		walletSettledSUP = parseAnyFloat(bd["settled_sup"])
		walletUnpaidSUP = parseAnyFloat(bd["unpaid_sup"])
	}
	// If the resolved id still misses the coordinator map, keep address-scoped
	// walletAccrual* already computed above (do not force a fake 0 pending).
	supPolicy, _ := ws["sup_policy"].(map[string]any)
	supNoteCtx, supNoteCancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	supNote := a.supSettlementNoteForAPI(supNoteCtx)
	supNoteCancel()
	out := map[string]any{
		"ok":                           true,
		"lite":                         lite,
		"source":                       settlementSourceLabel(r, base),
		"coordinator_stats_stale":      statsStale,
		"workers_count":                len(workers),
		"total_accrued_hmc":            totalAccrued,
		"total_settled_hmc":            totalSettled,
		"total_unpaid_hmc":             totalUnpaid,
		"wallet_accrued_hmc":           walletAccrued,
		"wallet_settled_hmc":           walletSettled,
		"wallet_unpaid_hmc":            walletUnpaid,
		"desktop_worker_unpaid_hmc":    desktopWorkerUnpaidHMC,
		"desktop_worker_accrued_hmc":   desktopWorkerAccruedHMC,
		"payout_wallet_unpaid_hmc":     payoutWalletUnpaidHMC,
		"payout_wallet_accrued_hmc":    payoutWalletAccruedHMC,
		"payout_wallet_unpaid_sup":     payoutWalletUnpaidSUP,
		"wallet_unpaid_scope":          "desktop_worker",
		"wallet_accrued_sup":           walletAccruedSUP,
		"wallet_settled_sup":           walletSettledSUP,
		"wallet_unpaid_sup":            walletUnpaidSUP,
		"total_accrued_sup":            totalAccruedSUP,
		"total_unpaid_sup":             totalUnpaidSUP,
		"coordinator_total_payout_sup": parseAnyFloat(ws["total_payout_sup"]),
		"sup_policy":                   supPolicy,
		"min_settle_sup":               minSettleSUP,
		"sup_settlement_note":          supNote,
		"display_wallet_address":       displayWallet,
		"coordinator_raw_payout_hmc":   desktopWorkerAccrued,
		"coordinator_pending_hmc":      coordinatorPending,
		"accrual_source":               accrualSource,
		"coordinator_total_payout_hmc": parseAnyFloat(ws["total_payout_hmc"]),
		"fleet_unpaid_hmc":             totalUnpaid,
		"min_settle_hmc":               minSettleHMC,
		"daily_min_settle_hmc":         dailyMinSettleHMC,
		"daily_force_interval_sec":     dailyForceIntervalSec,
		"last_force_unix":              lastForceUnix,
		"next_daily_sweep_unix":        nextSweepUnix,
		"daily_sweep_eta_sec":          etaSec,
		"next_settlement_scan_unix":    nextScanUnix,
		"settlement_scan_eta_sec":      scanEtaSec,
		"settlement_scan_interval_sec": settlementScanSec,
		// Fleet ready = ops view. Wallet ready = this PC worker only (UI must not show fleet total).
		"threshold_ready":                       walletUnpaid >= minSettleHMC,
		"fleet_threshold_ready":                 totalUnpaid >= minSettleHMC,
		"coordinator_workers_breakdown_omitted": coordOmittedBreakdown,
		"on_chain_payout_note":                  "UI threshold is not a bank transfer. On-chain payout runs on the VPS/chain host via settle_worker_payouts.sh (ADMIN_TOKEN + CHAIN_BASE + COORD_URL + WORKER_PAYOUT_MAP). Coordinators that omit workers{} require the updated script (synthetic single-map row) or coordinator upgrade.",
		"updated_unix":                          nowUnix,
	}
	// M4: filesystem paths, real worker ids, and local identity are admin/loopback-only.
	// Public fleet hosts get aggregate totals only (no workers_breakdown key leakage).
	if workerSettlementExposeSensitive(r) {
		out["workers_breakdown"] = workerBreakdown
		out["state_file"] = statePath
		out["desktop_worker_id"] = desktopWorkerID
		out["last_signed_miner_address"] = strings.TrimSpace(asString(ws["last_signed_miner_address"]))
	} else {
		out["workers_breakdown_omitted"] = true
		// Public callers already see the node address on /api/status. The hub
		// wallet accrual on this route is the operator payout position.
		for _, k := range []string{
			"display_wallet_address",
			"wallet_accrued_hmc", "wallet_settled_hmc", "wallet_unpaid_hmc",
			"wallet_accrued_sup", "wallet_settled_sup", "wallet_unpaid_sup",
			"desktop_worker_unpaid_hmc", "desktop_worker_accrued_hmc",
			"payout_wallet_unpaid_hmc", "payout_wallet_accrued_hmc", "payout_wallet_unpaid_sup",
			"coordinator_pending_hmc", "coordinator_raw_payout_hmc",
		} {
			delete(out, k)
		}
		out["public_redacted"] = true
	}
	// Public stats re-key every worker. None of those keys exist in the ledger,
	// so the sum above is lifetime accrual reported as unpaid (thousands of HMC
	// while the settler is holding about one). Say the figure is unknown.
	if workersKeys == "pseudonym_v1" && joinedWorkers == 0 {
		out["total_accrued_hmc"] = nil
		out["total_settled_hmc"] = nil
		out["total_unpaid_hmc"] = nil
		out["fleet_unpaid_hmc"] = nil
		out["total_accrued_sup"] = nil
		out["total_unpaid_sup"] = nil
		out["fleet_threshold_ready"] = false
		out["coordinator_workers_breakdown_omitted"] = true
		out["fleet_unpaid_note"] = "public worker ids are pseudonyms and are not joined to the settlement ledger"
	}
	writeJSON(w, out)
}

// publicSettlementRowJoinable is false for a public pseudonym that is not a
// settlement-ledger id. Counting its payout_hmc as unpaid reports already-paid
// history as still owed.
func publicSettlementRowJoinable(workersKeys, workerID string, known map[string]workerSettlementStateEntry) bool {
	if workersKeys != "pseudonym_v1" {
		return true
	}
	_, ok := known[workerID]
	return ok
}

// handleSettlementCanonicalJSON serves the hub settlement watermark file for desktop
// nodes to merge (settled_hmc / settled_sup / session anchors). Without this route,
// desktops treat full coordinator accrual as unpaid and the wallet shows fake
// "+N SUP pending mint" while coins are already on-chain.
func (a *app) handleSettlementCanonicalJSON(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !a.allowRate("settlement_canonical:"+clientIP(r), 30) {
		http.Error(w, "rate limit", http.StatusTooManyRequests)
		return
	}
	statePath := workerSettlementStatePath()
	state := workerSettlementState{Workers: map[string]workerSettlementStateEntry{}}
	if raw, err := os.ReadFile(statePath); err == nil {
		_ = json.Unmarshal(raw, &state)
		if state.Workers == nil {
			state.Workers = map[string]workerSettlementStateEntry{}
		}
	} else if p := canonicalSettlementStateFile(); p != "" {
		if st, err := readCanonicalSettlementStateFile(p); err == nil {
			state = st
		}
	}
	pubWorkers := make(map[string]any, len(state.Workers))
	exposePay := workerSettlementExposeSensitive(r)
	for wid, ent := range state.Workers {
		key := wid
		if !exposePay {
			if pseudo := publicWorkerPseudoKey(wid); pseudo != "" {
				key = pseudo
			}
		}
		row := map[string]any{
			"settled_hmc":      ent.SettledHMC,
			"settled_sup":      ent.SettledSUP,
			"last_settle_unix": ent.LastSettleUnix,
		}
		// Desktop merge needs settled amounts. Payout address and tx hash stay
		// on the operator view so a public poll cannot join workers to wallets.
		if exposePay {
			row["payout_address"] = ent.PayoutAddress
			row["last_tx_hash"] = ent.LastTxHash
		}
		if ent.SessionAnchorHMC > 0 {
			row["session_anchor_hmc"] = ent.SessionAnchorHMC
		}
		if ent.SessionAnchorSUP > 0 {
			row["session_anchor_sup"] = ent.SessionAnchorSUP
		}
		// Never publish in-flight pending intents (nonce / partial amounts).
		pubWorkers[key] = row
	}
	resp := map[string]any{
		"ok":            true,
		"source":        "canonical",
		"updated_unix":  time.Now().Unix(),
		"workers":       pubWorkers,
		"meta":          state.Meta,
		"workers_count": len(pubWorkers),
	}
	if !exposePay {
		resp["workers_keys"] = "pseudonym_v1"
	}
	w.Header().Set("Cache-Control", "public, max-age=15")
	writeJSON(w, resp)
}

// settlementSourceLabel: the coordinator base URL only for callers allowed the sensitive
// breakdown (loopback desktop / admin); public edges get the opaque "pool" label instead of
// an internal address such as http://127.0.0.1:18083.
func settlementSourceLabel(r *http.Request, base string) string {
	if r != nil && workerSettlementExposeSensitive(r) {
		return base
	}
	return publicCoordinatorSourceLabel(base)
}
