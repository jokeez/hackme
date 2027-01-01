package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	neturl "net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"hackme/internal/chain"
	"hackme/internal/lanpool"
	"hackme/internal/netutil"
	"hackme/internal/poolsync"
	"hackme/internal/store"
	"hackme/internal/workerlock"
)

// Default public command authority (canonical + inferred pool coordinator + P2P peer).
// HTTPS without port → coordinator at /pool/coordinator (see inferCoordinatorURLFromCommandBase).
const (
	defaultPublicStagingCommandBase     = "https://hackme.tech"
	defaultPublicStagingCoordinatorBase = "https://hackme.tech/pool/coordinator"
)

// PublicStagingJoinEnvExport returns one-line shell exports to attach this node to the public pool + canonical + P2P.
// Uses HACKME_PUBLIC_AUTHORITY_BASE so canonical and coordinator URLs are inferred consistently at runtime.
func PublicStagingJoinEnvExport() string {
	base := strings.TrimRight(defaultPublicStagingCommandBase, "/")
	return fmt.Sprintf(
		"export HACKME_PUBLIC_AUTHORITY_BASE=%s HACKME_P2P_PEERS=%s",
		base,
		base,
	)
}

// PublicAuthorityEnvOneLiner returns a minimal export when command node and coordinator follow the standard VPS layout:
// explicit port → coordinator on port+1; HTTPS without port → coordinator at /pool/coordinator on same host.
func PublicAuthorityEnvOneLiner(commandBase string) string {
	commandBase = strings.TrimSpace(commandBase)
	if commandBase == "" {
		return ""
	}
	return "export HACKME_PUBLIC_AUTHORITY_BASE=" + strings.TrimRight(commandBase, "/")
}

// applyPublicAuthorityBaseEnv sets HACKME_CANONICAL_CHAIN_URL and HACKME_POOL_COORDINATOR_URL from
// HACKME_PUBLIC_AUTHORITY_BASE when unset — single-VPS is the source of truth for height, blocks, pool API.
// Optional HACKME_PUBLIC_COORDINATOR_URL overrides coordinator when POOL_COORDINATOR is unset.
func applyPublicAuthorityBaseEnv() {
	base := strings.TrimRight(strings.TrimSpace(os.Getenv("HACKME_PUBLIC_AUTHORITY_BASE")), "/")
	if base == "" {
		return
	}
	if strings.TrimSpace(os.Getenv("HACKME_CANONICAL_CHAIN_URL")) == "" {
		_ = os.Setenv("HACKME_CANONICAL_CHAIN_URL", base)
		log.Printf("HACKME_PUBLIC_AUTHORITY_BASE: canonical command node = %s (HACKME_CANONICAL_CHAIN_URL)", base)
	}
	if strings.TrimSpace(os.Getenv("HACKME_POOL_COORDINATOR_URL")) != "" {
		return
	}
	if co := strings.TrimRight(strings.TrimSpace(os.Getenv("HACKME_PUBLIC_COORDINATOR_URL")), "/"); co != "" {
		_ = os.Setenv("HACKME_POOL_COORDINATOR_URL", co)
		log.Printf("HACKME_PUBLIC_AUTHORITY_BASE: coordinator = %s (HACKME_PUBLIC_COORDINATOR_URL)", co)
		return
	}
	if inf := inferCoordinatorURLFromCommandBase(base); inf != "" {
		_ = os.Setenv("HACKME_POOL_COORDINATOR_URL", inf)
		log.Printf("HACKME_PUBLIC_AUTHORITY_BASE: coordinator = %s (inferred)", inf)
	} else {
		log.Printf("HACKME_PUBLIC_AUTHORITY_BASE: set HACKME_POOL_COORDINATOR_URL or HACKME_PUBLIC_COORDINATOR_URL (could not infer from %s)", base)
	}
}

// inferCoordinatorURLFromCommandBase maps command-node API base to coordinator URL:
// - host:port with numeric port → port+1 (e.g. :18080 → :18081);
// - scheme://host without port → {scheme}://{host}/pool/coordinator (typical TLS reverse-proxy).
func inferCoordinatorURLFromCommandBase(cmdBase string) string {
	cmdBase = strings.TrimRight(strings.TrimSpace(cmdBase), "/")
	if cmdBase == "" {
		return ""
	}
	u, err := neturl.Parse(cmdBase)
	if err != nil || strings.TrimSpace(u.Hostname()) == "" {
		return ""
	}
	portStr := strings.TrimSpace(u.Port())
	if portStr != "" {
		pn, err := strconv.Atoi(portStr)
		if err == nil && pn > 0 && pn < 65534 {
			u2 := *u
			u2.Host = net.JoinHostPort(strings.TrimSpace(u.Hostname()), strconv.Itoa(pn+1))
			return strings.TrimRight(u2.String(), "/")
		}
	}
	origin := u.Scheme + "://" + u.Host
	return strings.TrimRight(origin, "/") + "/pool/coordinator"
}

func asUint64(v any) uint64 {
	switch n := v.(type) {
	case uint64:
		return n
	case int64:
		if n < 0 {
			return 0
		}
		return uint64(n)
	case int:
		if n < 0 {
			return 0
		}
		return uint64(n)
	case float64:
		if n < 0 {
			return 0
		}
		return uint64(n)
	default:
		return 0
	}
}

func asFloat64(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case uint64:
		return float64(n)
	case int64:
		return float64(n)
	case int:
		return float64(n)
	default:
		return 0
	}
}

func asInt64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	case uint64:
		return int64(n)
	default:
		return 0
	}
}

func asString(v any) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprintf("%v", v))
}

// MiningRigMetrics is JSON for /api/metrics (alias to lan pool row type).
type MiningRigMetrics = lanpool.MetricsRow

const (
	coordinatorForwardHeader = "X-Hackme-Pool-Forwarded"
	staleRigPruneAge         = 30 * time.Minute
	staleRigPruneEvery       = 60 * time.Second
)

var (
	workStatsCacheMu       sync.RWMutex
	workStatsCachePublic   map[string]any
	workStatsCachePublicTS int64
	workStatsCacheAdmin    map[string]any
	workStatsCacheAdminTS  int64
	coordHTTPOnce          sync.Once
	coordHTTPClient        *http.Client
)

const (
	workStatsCacheFreshSec    = 6  // serve immediately without coordinator round-trip
	workStatsCacheStaleMaxSec = 45 // return cached body while revalidating in background
)

func copyCachedWorkStatsLane(admin bool, maxAgeSec int64) (map[string]any, int64, bool) {
	workStatsCacheMu.RLock()
	defer workStatsCacheMu.RUnlock()
	var src map[string]any
	var ts int64
	if admin {
		src, ts = workStatsCacheAdmin, workStatsCacheAdminTS
	} else {
		src, ts = workStatsCachePublic, workStatsCachePublicTS
	}
	if src == nil || ts == 0 {
		return nil, 0, false
	}
	age := time.Now().Unix() - ts
	if maxAgeSec > 0 && age > maxAgeSec {
		return nil, age, false
	}
	out := make(map[string]any, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out, age, true
}

// copyCachedWorkStats returns the public (redacted) work-stats cache only.
func copyCachedWorkStats(maxAgeSec int64) (map[string]any, int64, bool) {
	return copyCachedWorkStatsLane(false, maxAgeSec)
}

func storeWorkStatsCacheLane(ws map[string]any, admin bool) {
	if ws == nil {
		return
	}
	if !admin {
		persistWorkerCoordinatorMirrorFromStats(ws)
	}
	workStatsCacheMu.Lock()
	if admin {
		workStatsCacheAdmin = ws
		workStatsCacheAdminTS = time.Now().Unix()
	} else {
		workStatsCachePublic = ws
		workStatsCachePublicTS = time.Now().Unix()
	}
	workStatsCacheMu.Unlock()
}

// storeWorkStatsCache stores public (redacted) stats only — never admin details=1 payloads.
func storeWorkStatsCache(ws map[string]any) {
	storeWorkStatsCacheLane(ws, false)
}

// resolveCoordinatorWorkStats serves public coordinator work stats cache-first.
// details=true is ignored here — callers that need admin details must use resolveCoordinatorWorkStatsAdmin.
func (a *app) resolveCoordinatorWorkStats(ctx context.Context, base string, details bool) (ws map[string]any, stale bool, err error) {
	_ = details // public lane only; prevents accidental admin cache pollution (C1/C2)
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return nil, false, fmt.Errorf("coordinator url is empty")
	}
	maxCacheAge := int64(workStatsCacheFreshSec)
	if cached, age, ok := copyCachedWorkStatsLane(false, maxCacheAge); ok && cached != nil {
		if age >= int64(workStatsCacheFreshSec) {
			a.warmWorkStatsCacheAsync(base, false)
		}
		return cached, age > int64(workStatsCacheFreshSec), nil
	}
	if cached, _, ok := copyCachedWorkStatsLane(false, workStatsCacheStaleMaxSec); ok && cached != nil {
		a.warmWorkStatsCacheAsync(base, false)
		return cached, true, nil
	}
	fetchTimeout := 4 * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		if rem := time.Until(deadline); rem > 0 && rem < fetchTimeout {
			fetchTimeout = rem
		}
	}
	coordCtx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
	defer cancel()
	ws, err = fetchCoordinatorWorkStats(coordCtx, base, false)
	if err != nil {
		if cached, _, ok := copyCachedWorkStatsLane(false, workStatsCacheStaleMaxSec); ok && cached != nil {
			a.warmWorkStatsCacheAsync(base, false)
			return cached, true, nil
		}
		return nil, false, err
	}
	ensureCoordinatorWorkersMap(ws)
	redactPublicWorkStats(ws)
	ws["source"] = publicCoordinatorSourceLabel(base)
	storeWorkStatsCacheLane(ws, false)
	return ws, false, nil
}

func (a *app) resolveCoordinatorWorkStatsAdmin(ctx context.Context, base string) (ws map[string]any, stale bool, err error) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return nil, false, fmt.Errorf("coordinator url is empty")
	}
	if cached, age, ok := copyCachedWorkStatsLane(true, 12); ok && cached != nil {
		if age >= int64(workStatsCacheFreshSec) {
			a.warmWorkStatsCacheAsync(base, true)
		}
		return cached, age > int64(workStatsCacheFreshSec), nil
	}
	if cached, _, ok := copyCachedWorkStatsLane(true, workStatsCacheStaleMaxSec); ok && cached != nil {
		a.warmWorkStatsCacheAsync(base, true)
		return cached, true, nil
	}
	fetchTimeout := 7 * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		if rem := time.Until(deadline); rem > 0 && rem < fetchTimeout {
			fetchTimeout = rem
		}
	}
	coordCtx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
	defer cancel()
	ws, err = fetchCoordinatorWorkStats(coordCtx, base, true)
	if err != nil {
		if cached, _, ok := copyCachedWorkStatsLane(true, workStatsCacheStaleMaxSec); ok && cached != nil {
			a.warmWorkStatsCacheAsync(base, true)
			return cached, true, nil
		}
		// Fall back to public summary rather than failing admin UI hard.
		return a.resolveCoordinatorWorkStats(ctx, base, false)
	}
	ensureCoordinatorWorkersMap(ws)
	storeWorkStatsCacheLane(ws, true)
	return ws, false, nil
}

func invalidateWorkStatsCache() {
	workStatsCacheMu.Lock()
	workStatsCachePublic = nil
	workStatsCachePublicTS = 0
	workStatsCacheAdmin = nil
	workStatsCacheAdminTS = 0
	workStatsCacheMu.Unlock()
}

func applyWorkStatsPoolFields(statusBody map[string]any, ws map[string]any) {
	if statusBody == nil || ws == nil {
		return
	}
	// Exact pool target_mod / load hints stay off the public status surface
	// (same class as /api/work/stats redaction). Hashrate + worker counts remain.
	statusBody["pool_lane_mode"] = "hashrate"
	workersLive := asUint64(ws["workers_online"])
	if workersLive == 0 {
		if pd, ok := ws["pool_display"].(map[string]any); ok {
			workersLive = asUint64(pd["workers_online"])
			if workersLive == 0 {
				workersLive = asUint64(pd["workers_count"])
			}
		}
	}
	if workersLive == 0 {
		workersLive = asUint64(ws["workers_count"])
	}
	statusBody["pool_workers_count"] = workersLive
	if miners := asUint64(ws["miners"]); miners > 0 {
		statusBody["pool_total_miners"] = miners
	} else if workersLive > 0 {
		statusBody["pool_total_miners"] = workersLive
	}
	gh := parseAnyFloat(ws["pool_hashrate_gh_s"])
	if !(gh > 0) {
		if pd, ok := ws["pool_display"].(map[string]any); ok {
			gh = parseAnyFloat(pd["hashrate_gh_s"])
		}
	}
	if gh > 0 {
		statusBody["pool_hashrate_gh_s"] = gh
		statusBody["pool_global_hashrate_th_s"] = gh / 1000.0
	}
}

func (a *app) warmWorkStatsCacheAsync(base string, details bool) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		ws, err := fetchCoordinatorWorkStats(ctx, base, details)
		if err != nil || ws == nil {
			return
		}
		ensureCoordinatorWorkersMap(ws)
		if !details {
			redactPublicWorkStats(ws)
			ws["source"] = publicCoordinatorSourceLabel(base)
		}
		storeWorkStatsCacheLane(ws, details)
	}()
}

var statusOverlayHTTPOnce sync.Once
var statusOverlayHTTP *http.Client

// statusOverlayHTTPClient is a short-timeout client for canonical /api/status?lite=1 overlays only.
func statusOverlayHTTPClient() *http.Client {
	statusOverlayHTTPOnce.Do(func() {
		tr := &http.Transport{
			Proxy: nil,
			DialContext: (&net.Dialer{
				Timeout:   1500 * time.Millisecond,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			ForceAttemptHTTP2:     false,
			MaxIdleConns:          32,
			IdleConnTimeout:       60 * time.Second,
			TLSHandshakeTimeout:   3 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		}
		statusOverlayHTTP = &http.Client{
			Timeout:       2 * time.Second,
			Transport:     tr,
			CheckRedirect: netutil.DenyAdminTokenRedirect,
		}
	})
	return statusOverlayHTTP
}

func coordinatorHTTPClient() *http.Client {
	coordHTTPOnce.Do(func() {
		tr := &http.Transport{
			// Direct egress: local dev environments often have stale proxy env vars
			// that break coordinator calls and keep work stats permanently stale.
			Proxy: nil,
			DialContext: (&net.Dialer{
				Timeout:   3 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			// HTTP/2 to same-host coordinator has caused stall storms under load; HTTP/1.1 is enough on loopback.
			ForceAttemptHTTP2:     false,
			MaxIdleConns:          100,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   4 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		}
		coordHTTPClient = &http.Client{
			Timeout:       30 * time.Second,
			Transport:     tr,
			CheckRedirect: netutil.DenyAdminTokenRedirect,
		}
	})
	return coordHTTPClient
}

// coordinatorURLIsLoopback reports whether the pool coordinator is on this machine.
// Curl subprocess fallback is disabled for loopback: under public traffic it can fork-bomb the VPS.
func coordinatorURLIsLoopback(base string) bool {
	return netutil.IsLoopbackURL(base)
}

var coordCurlFallbackSem = make(chan struct{}, 3)

// curlHeaderConfig writes request headers to a 0600 curl --config file so secrets
// (e.g. X-Hackme-Admin-Token) never land in argv / /proc/<pid>/cmdline. It returns the
// args to append ("--config <path>") and a cleanup func; with no usable header it
// returns nil args and a no-op cleanup.
func curlHeaderConfig(headers map[string]string) ([]string, func(), error) {
	noop := func() {}
	var b strings.Builder
	n := 0
	for k, v := range headers {
		if strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
			continue
		}
		esc := strings.NewReplacer("\\", "\\\\", "\"", "\\\"").Replace(k + ": " + v)
		b.WriteString("header = \"" + esc + "\"\n")
		n++
	}
	if n == 0 {
		return nil, noop, nil
	}
	f, err := os.CreateTemp("", "hackme-curlhdr-*.cfg")
	if err != nil {
		return nil, noop, err
	}
	path := f.Name()
	cleanup := func() { _ = os.Remove(path) }
	if cerr := f.Chmod(0o600); cerr != nil {
		_ = f.Close()
		cleanup()
		return nil, noop, cerr
	}
	if _, werr := f.WriteString(b.String()); werr != nil {
		_ = f.Close()
		cleanup()
		return nil, noop, werr
	}
	if cerr := f.Close(); cerr != nil {
		cleanup()
		return nil, noop, cerr
	}
	return []string{"--config", path}, cleanup, nil
}

func fetchJSONViaCurl(ctx context.Context, u string, headers map[string]string) (map[string]any, error) {
	return fetchJSONViaCurlMax(ctx, u, headers, 8)
}

func fetchJSONViaCurlMax(ctx context.Context, u string, headers map[string]string, maxTimeSec int) (map[string]any, error) {
	if maxTimeSec <= 0 {
		maxTimeSec = 8
	}
	if !netutil.SafeHTTPURLForEgressAllowLab(u) {
		return nil, fmt.Errorf("curl fallback: url not safe for egress")
	}
	select {
	case coordCurlFallbackSem <- struct{}{}:
		defer func() { <-coordCurlFallbackSem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
		return nil, fmt.Errorf("curl fallback busy (too many concurrent coordinator fallbacks)")
	}
	args := []string{"--max-time", strconv.Itoa(maxTimeSec), "-sS"}
	hdrArgs, hdrCleanup, herr := curlHeaderConfig(headers)
	if herr != nil {
		return nil, herr
	}
	defer hdrCleanup()
	args = append(args, hdrArgs...)
	args = append(args, u)
	cmd := exec.CommandContext(ctx, "curl", args...)
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var parsed map[string]any
	if err := json.Unmarshal(out, &parsed); err != nil {
		return nil, err
	}
	return parsed, nil
}

// fetchJSONViaCurlDesktop is a wallet-only curl path that bypasses coordCurlFallbackSem saturation.
func fetchJSONViaCurlDesktop(u string, maxTimeSec int) (map[string]any, error) {
	if maxTimeSec <= 0 {
		maxTimeSec = 12
	}
	if !netutil.SafeHTTPURLForEgressAllowLab(u) {
		return nil, fmt.Errorf("curl desktop: url not safe for egress")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(maxTimeSec+2)*time.Second)
	defer cancel()
	args := []string{"--max-time", strconv.Itoa(maxTimeSec), "-sS", u}
	cmd := exec.CommandContext(ctx, "curl", args...)
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var parsed map[string]any
	if err := json.Unmarshal(out, &parsed); err != nil {
		return nil, err
	}
	return parsed, nil
}

// postJSONViaCurl POSTs JSON to URL via curl (TLS subprocess fallback when net/http to public canonical fails).
func postJSONViaCurl(ctx context.Context, targetURL string, jsonBody []byte, extraHeaders ...map[string]string) (statusCode int, respBody []byte, err error) {
	// Same egress floor as GET curl: block metadata/link-local; loopback still denied below.
	if !netutil.SafeHTTPURLForEgressAllowLab(targetURL) {
		return 0, nil, fmt.Errorf("curl post fallback: url not safe for egress")
	}
	if coordinatorURLIsLoopback(targetURL) {
		return 0, nil, fmt.Errorf("curl post fallback disabled on loopback")
	}
	select {
	case coordCurlFallbackSem <- struct{}{}:
		defer func() { <-coordCurlFallbackSem }()
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	default:
		return 0, nil, fmt.Errorf("curl fallback busy (too many concurrent coordinator fallbacks)")
	}
	tmp, err := os.CreateTemp("", "hackme-txsend-*.json")
	if err != nil {
		return 0, nil, err
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if _, err := tmp.Write(jsonBody); err != nil {
		_ = tmp.Close()
		return 0, nil, err
	}
	if err := tmp.Close(); err != nil {
		return 0, nil, err
	}
	hdrs := map[string]string{"Content-Type": "application/json"}
	if len(extraHeaders) > 0 && extraHeaders[0] != nil {
		for k, v := range extraHeaders[0] {
			if strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
				continue
			}
			hdrs[k] = v
		}
	}
	hdrArgs, hdrCleanup, herr := curlHeaderConfig(hdrs)
	if herr != nil {
		return 0, nil, herr
	}
	defer hdrCleanup()
	curlArgs := []string{"--max-time", "12", "-sS", "-X", "POST"}
	curlArgs = append(curlArgs, hdrArgs...)
	curlArgs = append(curlArgs, "--data-binary", "@"+tmpPath, "-w", "\n%{http_code}", targetURL)
	cmd := exec.CommandContext(ctx, "curl", curlArgs...)
	out, err := cmd.Output()
	if err != nil {
		return 0, nil, err
	}
	idx := bytes.LastIndexByte(out, '\n')
	if idx < 0 || idx >= len(out)-1 {
		return 0, nil, fmt.Errorf("curl: unexpected output shape")
	}
	codeStr := strings.TrimSpace(string(out[idx+1:]))
	sc, err := strconv.Atoi(codeStr)
	if err != nil {
		return 0, nil, fmt.Errorf("curl: bad http code %q", codeStr)
	}
	return sc, out[:idx], nil
}

func buildMiningRigsForMetrics(nodeID string, miningRunning bool, attemptsPerSec float64, reg *lanpool.Registry, gpuRigs []MiningRigMetrics) []MiningRigMetrics {
	var out []MiningRigMetrics
	if len(gpuRigs) > 0 {
		out = append(out, gpuRigs...)
	} else if miningRunning {
		gh := attemptsPerSec / 1e6
		if gh < 0.01 {
			gh = attemptsPerSec / 1e3
		}
		out = append(out, MiningRigMetrics{
			WorkerID:     nodeID,
			Name:         "LOCAL_COMMAND_NODE",
			HashrateGHS:  gh,
			LastSeenUnix: 0,
			IP:           "127.0.0.1",
			Online:       true,
			Source:       "local",
		})
	}
	out = append(out, reg.ListOnline()...)
	return out
}

func maybePruneStaleRigs(a *app) {
	if a == nil || a.rigs == nil {
		return
	}
	now := time.Now().Unix()
	a.rlMu.Lock()
	last := a.rigPruneLastUnix
	if now-last < int64(staleRigPruneEvery/time.Second) {
		a.rlMu.Unlock()
		return
	}
	a.rigPruneLastUnix = now
	a.rlMu.Unlock()

	removed := a.rigs.PruneOlderThan(staleRigPruneAge)
	if len(removed) == 0 {
		return
	}
	cutoff := time.Now().Add(-staleRigPruneAge).Unix()
	if n, err := store.DeleteLANPeerRigsOlderThan(context.Background(), a.db, cutoff); err == nil {
		log.Printf("lan rigs prune: removed memory=%d db=%d cutoff_unix=%d", len(removed), n, cutoff)
	} else {
		log.Printf("lan rigs prune: removed memory=%d db_error=%v", len(removed), err)
	}
}

func loadLANPeersIntoRegistry(db *sql.DB, reg *lanpool.Registry) error {
	if db == nil {
		return nil
	}
	ctx := context.Background()
	rows, err := store.LoadLANPeerRigs(ctx, db)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if !lanpool.ValidWorkerID(strings.TrimSpace(r.WorkerID)) {
			_ = store.DeleteLANPeerRig(ctx, db, r.WorkerID)
			continue
		}
		reg.SeedFromDBRow(r.WorkerID, r.Name, r.HashrateGHS, r.LastSeenUnix, r.IP, r.SharesAccepted)
	}
	return nil
}

func persistLANPeer(ctx context.Context, db *sql.DB, workerID string, reg *lanpool.Registry) {
	if db == nil {
		return
	}
	name, gh, unix, ip, shares, ok := reg.RowForPersist(workerID)
	if !ok {
		return
	}
	_ = store.UpsertLANPeerRig(ctx, db, store.LANPeerRigRow{
		WorkerID:       strings.TrimSpace(workerID),
		Name:           name,
		HashrateGHS:    gh,
		LastSeenUnix:   unix,
		IP:             ip,
		SharesAccepted: shares,
	})
}

func networkStatsForApp(a *app) lanpool.NetworkStatsResponse {
	maybePruneStaleRigs(a)
	useMock := os.Getenv("HACKME_NETWORK_MOCK") == "1" || strings.EqualFold(os.Getenv("HACKME_NETWORK_MOCK"), "true")
	if useMock {
		return lanpool.MockNetworkStats(a.rigs, a.nodeID)
	}
	ms := a.miner.Stats()
	var gpuSum float64
	for _, g := range ms.GPUPoHDevices {
		gpuSum += g.HashrateGHS
	}
	local := lanpool.LocalMining{
		Running:        ms.Running,
		AttemptsPerSec: ms.AttemptsPerSec,
		GPUTotalGHS:    gpuSum,
	}
	return lanpool.RealNetworkStats(a.rigs, a.nodeID, local)
}

func coordinatorBaseURLFromEnvAndPeers() string {
	if v := strings.TrimRight(strings.TrimSpace(os.Getenv("HACKME_POOL_COORDINATOR_URL")), "/"); v != "" {
		return v
	}
	return inferCoordinatorURLFromPeers()
}

// coordinatorBaseURL resolves pool coordinator HTTP base for proxy/stats:
// env HACKME_POOL_COORDINATOR_URL, P2P infer, or URL from dashboard-started worker subprocess.
func (a *app) coordinatorBaseURL() string {
	if v := coordinatorBaseURLFromEnvAndPeers(); v != "" {
		return v
	}
	if a != nil {
		a.workerMu.Lock()
		w := strings.TrimRight(strings.TrimSpace(a.workerCoordURL), "/")
		a.workerMu.Unlock()
		if w != "" {
			return w
		}
	}
	return ""
}

// networkModeActive reports follower/pool intent: P2P peers, coordinator env,
// explicit canonical chain URL, or a dashboard-started worker (runtime coordinator URL).
func (a *app) networkModeActive() bool {
	if strings.TrimSpace(os.Getenv("HACKME_CANONICAL_CHAIN_URL")) != "" {
		return true
	}
	if strings.TrimSpace(os.Getenv("HACKME_P2P_PEERS")) != "" {
		return true
	}
	if strings.TrimSpace(os.Getenv("HACKME_POOL_COORDINATOR_URL")) != "" {
		return true
	}
	if envBool("HACKME_DESKTOP_MODE", false) && strings.TrimSpace(os.Getenv("HACKME_PUBLIC_AUTHORITY_BASE")) != "" {
		return true
	}
	if a == nil {
		return false
	}
	return strings.TrimSpace(a.coordinatorBaseURL()) != ""
}

func workerRunningCacheTTL() time.Duration {
	if envBool("HACKME_DESKTOP_MODE", false) {
		return 3 * time.Second
	}
	return 30 * time.Second
}

func (a *app) workerProcessRunning() bool {
	if a == nil {
		return false
	}
	cacheTTL := workerRunningCacheTTL()
	now := time.Now().Unix()
	a.workerRunningCacheMu.Lock()
	if a.workerRunningCacheAt > 0 && now-a.workerRunningCacheAt < int64(cacheTTL.Seconds()) {
		v := a.workerRunningCached
		a.workerRunningCacheMu.Unlock()
		return v
	}
	a.workerRunningCacheMu.Unlock()

	a.workerMu.Lock()
	subprocess := a.workerCmd != nil && a.workerCmd.Process != nil && a.workerCmd.ProcessState == nil
	dataDir := strings.TrimSpace(a.dataDir)
	a.workerMu.Unlock()
	running := subprocess
	if !running {
		logRoot := filepath.Join(resolveWorkerRepoRoot(dataDir), "logs")
		if envBool("HACKME_DESKTOP_MODE", false) {
			running = workerActiveFromLog(logRoot, 120) || anyExternalWorkerLockHeld(logRoot)
		} else {
			running = workerActiveFromParticipantLog(logRoot, 120)
		}
	}
	a.workerRunningCacheMu.Lock()
	a.workerRunningCached = running
	a.workerRunningCacheAt = now
	a.workerRunningCacheMu.Unlock()
	return running
}

// anyExternalWorkerLockHeld reports systemd/manual workerpoh or workerfuzz processes
// that hold workerlock pidfiles under logRoot (desktop multi-worker setups).
func anyExternalWorkerLockHeld(logRoot string) bool {
	for _, kind := range []string{"workerpoh", "workerfuzz"} {
		prefix := "workerlock-" + kind + "-"
		entries, err := os.ReadDir(logRoot)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".pid") {
				continue
			}
			wid := strings.TrimSuffix(strings.TrimPrefix(name, prefix), ".pid")
			if workerlock.Held(kind, wid, logRoot) {
				return true
			}
		}
	}
	wid := strings.TrimSpace(os.Getenv("WORKER_ID"))
	if wid != "" {
		if workerlock.Held("workerpoh", wid, logRoot) || workerlock.Held("workerfuzz", wid, logRoot) {
			return true
		}
	}
	return false
}

func canonicalMiningObservedSec(remote map[string]any) float64 {
	v, ok := remote["mining_observed_block_sec"]
	if !ok || remote == nil {
		return 0
	}
	switch t := v.(type) {
	case float64:
		if t > 0 && !math.IsNaN(t) {
			return t
		}
	case json.Number:
		if x, err := t.Float64(); err == nil && x > 0 && !math.IsNaN(x) {
			return x
		}
	}
	return 0
}

func inferCoordinatorURLFromPeers() string {
	raw := strings.TrimSpace(os.Getenv("HACKME_P2P_PEERS"))
	if raw == "" {
		return ""
	}
	first := strings.TrimSpace(strings.Split(raw, ",")[0])
	if first == "" {
		return ""
	}
	u, err := neturl.Parse(first)
	if err != nil || strings.TrimSpace(u.Scheme) == "" || strings.TrimSpace(u.Hostname()) == "" {
		return ""
	}
	coordPort := "18081"
	if p := strings.TrimSpace(u.Port()); p != "" {
		if n, err := strconv.Atoi(p); err == nil && n > 0 && n < 65535 {
			coordPort = strconv.Itoa(n + 1)
		}
	}
	hostPort := net.JoinHostPort(strings.TrimSpace(u.Hostname()), coordPort)
	return strings.TrimRight(u.Scheme+"://"+hostPort, "/")
}

func canonicalPeerBaseURLFromEnv() string {
	raw := strings.TrimSpace(os.Getenv("HACKME_P2P_PEERS"))
	if raw == "" {
		return ""
	}
	first := strings.TrimSpace(strings.Split(raw, ",")[0])
	if first == "" {
		return ""
	}
	return strings.TrimRight(first, "/")
}

// inferCommandNodeBaseFromCoordinatorURL maps coordinator base URL to the command-node HTTP base on the same host
// using port−1 (e.g. :18081→:18080, :8081→:8080). Override with HACKME_CANONICAL_CHAIN_URL when ports differ.
func inferCommandNodeBaseFromCoordinatorURL(coordBase string) string {
	base := strings.TrimRight(strings.TrimSpace(coordBase), "/")
	if base == "" {
		return ""
	}
	u, err := neturl.Parse(base)
	if err != nil || strings.TrimSpace(u.Hostname()) == "" {
		return ""
	}
	host := strings.TrimSpace(u.Hostname())
	portStr := strings.TrimSpace(u.Port())
	if portStr == "" {
		return ""
	}
	pn, err := strconv.Atoi(portStr)
	if err != nil || pn <= 1 {
		return ""
	}
	nodePort := pn - 1
	u2 := *u
	u2.Host = net.JoinHostPort(host, strconv.Itoa(nodePort))
	return strings.TrimRight(u2.String(), "/")
}

func inferCanonicalChainBaseFromCoordinatorURL() string {
	return inferCommandNodeBaseFromCoordinatorURL(os.Getenv("HACKME_POOL_COORDINATOR_URL"))
}

func (a *app) canonicalChainBaseURL() string {
	if v := strings.TrimRight(strings.TrimSpace(os.Getenv("HACKME_CANONICAL_CHAIN_URL")), "/"); v != "" {
		return v
	}
	// Hub/command nodes: public authority wins over follower P2P peer (avoids blocking /api/status on a stale peer).
	if v := strings.TrimRight(strings.TrimSpace(os.Getenv("HACKME_PUBLIC_AUTHORITY_BASE")), "/"); v != "" {
		return v
	}
	if v := inferCanonicalChainBaseFromCoordinatorURL(); v != "" {
		return v
	}
	if a != nil {
		if v := inferCommandNodeBaseFromCoordinatorURL(a.coordinatorBaseURL()); v != "" {
			return v
		}
	}
	if v := canonicalPeerBaseURLFromEnv(); v != "" {
		return v
	}
	return ""
}

// canonicalBaseWouldLoopbackProxy reports when proxying /api/tx/send to base would hit this same HTTP listener (causes rate-limit loops on VPS :18080).
func canonicalBaseWouldLoopbackProxy(r *http.Request, base string) bool {
	if r == nil {
		return false
	}
	u, err := neturl.Parse(strings.TrimRight(strings.TrimSpace(base), "/"))
	if err != nil {
		return false
	}
	canonHost := strings.ToLower(strings.TrimSpace(u.Host))
	reqHost := strings.ToLower(strings.TrimSpace(r.Host))
	if canonHost == "" || reqHost == "" {
		return false
	}
	if canonHost == reqHost {
		return true
	}
	if strings.HasPrefix(canonHost, "127.0.0.1:") && strings.HasPrefix(reqHost, "localhost:") {
		return canonHost[len("127.0.0.1:"):] == reqHost[len("localhost:"):]
	}
	if strings.HasPrefix(canonHost, "localhost:") && strings.HasPrefix(reqHost, "127.0.0.1:") {
		return canonHost[len("localhost:"):] == reqHost[len("127.0.0.1:"):]
	}
	return false
}

// resolveP2PPeerURLs merges explicit HACKME_P2P_PEERS with canonical HTTPS bases on desktop followers.
// Port 18080 is often firewalled; hackme.tech/pool/api/chain remains the sync source of truth.
func resolveP2PPeerURLs() []string {
	seen := make(map[string]struct{})
	out := make([]string, 0, 4)
	add := func(raw string) {
		raw = strings.TrimRight(strings.TrimSpace(raw), "/")
		if raw == "" {
			return
		}
		key := strings.ToLower(raw)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		out = append(out, raw)
	}
	for _, p := range strings.Split(strings.TrimSpace(os.Getenv("HACKME_P2P_PEERS")), ",") {
		add(p)
	}
	if envBool("HACKME_DESKTOP_MODE", false) || envBool("HACKME_P2P_CANONICAL_PEER", false) {
		pub := strings.TrimRight(strings.TrimSpace(os.Getenv("HACKME_PUBLIC_AUTHORITY_BASE")), "/")
		canon := strings.TrimRight(strings.TrimSpace(os.Getenv("HACKME_CANONICAL_CHAIN_URL")), "/")
		for _, base := range []string{pub, canon} {
			if base == "" {
				continue
			}
			add(base + "/pool")
			add(base)
		}
	}
	return out
}

// canonicalPeerStatusURL is the fast status path for in-process HTTP overlays (no coordinator fan-out).
func canonicalPeerStatusURL(base string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return ""
	}
	return base + "/api/status?lite=1"
}

// canonicalBaseIsSelfNode reports when an outbound canonical /api/status would hit this same command node (P2P peer, public authority, or bind addr).
func (a *app) canonicalBaseIsSelfNode(base string) bool {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return false
	}
	// Follower/desktop nodes pin PUBLIC_AUTHORITY to hackme.tech but are not the command ledger host.
	if pub := strings.TrimRight(strings.TrimSpace(os.Getenv("HACKME_PUBLIC_AUTHORITY_BASE")), "/"); pub != "" && strings.EqualFold(pub, base) {
		if envBool("HACKME_DESKTOP_MODE", false) {
			return false
		}
		return true
	}
	if peer := strings.TrimRight(canonicalPeerBaseURLFromEnv(), "/"); peer != "" && strings.EqualFold(peer, base) {
		return true
	}
	if bind := strings.TrimSpace(os.Getenv("HACKME_BIND_ADDR")); bind != "" {
		u, err := neturl.Parse(base)
		if err != nil {
			return false
		}
		canonHost := strings.ToLower(strings.TrimSpace(u.Host))
		bindHost := strings.ToLower(bind)
		if canonHost == bindHost {
			return true
		}
		if strings.HasPrefix(bindHost, "0.0.0.0:") {
			port := bindHost[len("0.0.0.0:"):]
			if canonHost == "127.0.0.1:"+port || canonHost == "localhost:"+port {
				return true
			}
		}
	}
	if a != nil {
		if inf := strings.TrimRight(inferCommandNodeBaseFromCoordinatorURL(a.coordinatorBaseURL()), "/"); inf != "" && strings.EqualFold(inf, base) {
			return true
		}
	}
	return false
}

// shouldUseCanonicalChainAPI is true for pool followers / desktop public mode: read and submit transfers against canonical chain, not empty local SQLite.
func (a *app) shouldUseCanonicalChainAPI() bool {
	if a == nil {
		return false
	}
	base := strings.TrimRight(strings.TrimSpace(a.canonicalChainBaseURL()), "/")
	// Command hub (hackme.tech VPS): local SQLite is the canonical ledger — never HTTP-loop via PUBLIC_AUTHORITY.
	if base != "" && a.canonicalBaseIsSelfNode(base) {
		return false
	}
	if envBool("HACKME_DESKTOP_MODE", false) {
		if walletCanonicalBaseUsable(base) {
			return true
		}
	}
	if a.networkModeActive() {
		return true
	}
	return !a.miner.Running()
}

// desktopCanonicalTransfersRequired is true when this node must not submit transfers to local SQLite fork.
func (a *app) desktopCanonicalTransfersRequired() bool {
	if a == nil || !envBool("HACKME_DESKTOP_MODE", false) {
		return false
	}
	base := strings.TrimRight(strings.TrimSpace(a.canonicalChainBaseURL()), "/")
	return walletCanonicalBaseUsable(base) && a.networkModeActive()
}

// pruneDesktopStaleLocalTransfers rejects pending local mempool rows that do not match canonical next_nonce.
func (a *app) pruneDesktopStaleLocalTransfers(ctx context.Context) {
	if a == nil || a.chain == nil || !a.desktopCanonicalTransfersRequired() || a.signer == nil {
		return
	}
	now := time.Now().Unix()
	a.canonMu.Lock()
	if now-a.lastDesktopPruneUnix < 45 {
		a.canonMu.Unlock()
		return
	}
	a.lastDesktopPruneUnix = now
	a.canonMu.Unlock()
	from := strings.TrimSpace(a.signer.Address())
	if from == "" {
		return
	}
	pruneCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	_, canonNonce, ok := a.fetchCanonicalAddressState(pruneCtx, from)
	cancel()
	if !ok {
		return
	}
	_, _ = a.chain.RejectStaleLocalPending(ctx, from, canonNonce)
}

func walletCanonicalBaseUsable(base string) bool {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return false
	}
	// Same SSRF floor as git/p2p: scheme+host+no userinfo, and no metadata/private
	// unless HACKME_ALLOW_PRIVATE_EGRESS (lab). Still reject the local node bind as
	// "canonical" so wallet does not treat itself as the public chain.
	// AllowLab: wallet tests + local canonical peers use loopback httptest;
	// metadata/link-local stay blocked. Public https://hackme.tech unchanged.
	if !netutil.SafeHTTPURLForEgressAllowLab(base) {
		return false
	}
	u, err := neturl.Parse(base)
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Host))
	return host != "127.0.0.1:8080" && host != "localhost:8080"
}

// fetchCanonicalAddressState loads balance_units + next_nonce from the public command node.
// Uses curl fallback when Go's HTTPS client fails (common on some desktop VPN setups).
func (a *app) fetchCanonicalAddressState(ctx context.Context, addr string) (balanceUnits, nextNonce uint64, ok bool) {
	addr = strings.TrimSpace(addr)
	if addr == "" || a == nil {
		return 0, 0, false
	}
	base := strings.TrimRight(strings.TrimSpace(a.canonicalChainBaseURL()), "/")
	if !walletCanonicalBaseUsable(base) {
		return 0, 0, false
	}
	u := base + "/api/address/" + neturl.PathEscape(addr)
	httpSec := 6
	curlSec := 8
	tryCurlFirst := false
	if envBool("HACKME_DESKTOP_MODE", false) {
		// Desktop wallet: curl fallback first (Go HTTPS client can stall on some VPN setups).
		httpSec = 5
		curlSec = 12
		tryCurlFirst = true
	} else if !coordinatorURLIsLoopback(base) {
		tryCurlFirst = true
	}
	parseAddr := func(parsed map[string]any) (uint64, uint64, bool) {
		if parsed == nil {
			return 0, 0, false
		}
		if strings.TrimSpace(asString(parsed["address"])) == "" && parsed["balance_units"] == nil {
			return 0, 0, false
		}
		return asUint64(parsed["balance_units"]), asUint64(parsed["next_nonce"]), true
	}
	fetchHTTP := func() (uint64, uint64, bool) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return 0, 0, false
		}
		client := netutil.HTTPClientHTTP1NoRedirect(time.Duration(httpSec) * time.Second)
		resp, err := client.Do(req)
		if err != nil || resp == nil {
			return 0, 0, false
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return 0, 0, false
		}
		var st struct {
			BalanceUnits uint64 `json:"balance_units"`
			NextNonce    uint64 `json:"next_nonce"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
			return 0, 0, false
		}
		return st.BalanceUnits, st.NextNonce, true
	}
	fetchCurl := func() (uint64, uint64, bool) {
		if coordinatorURLIsLoopback(base) {
			return 0, 0, false
		}
		curlCtx, cancel := context.WithTimeout(context.Background(), time.Duration(curlSec+2)*time.Second)
		defer cancel()
		parsed, curlErr := fetchJSONViaCurlMax(curlCtx, u, nil, curlSec)
		if curlErr != nil && envBool("HACKME_DESKTOP_MODE", false) {
			// Wallet refresh must not fail when coordinator curl pool is saturated.
			parsed, curlErr = fetchJSONViaCurlDesktop(u, curlSec)
		}
		if curlErr != nil {
			return 0, 0, false
		}
		return parseAddr(parsed)
	}
	if tryCurlFirst {
		if units, nonce, ok := fetchCurl(); ok {
			return units, nonce, true
		}
		return fetchHTTP()
	}
	if units, nonce, ok := fetchHTTP(); ok {
		return units, nonce, true
	}
	if err := ctx.Err(); err != nil {
		return 0, 0, false
	}
	// Desktop wallet: never block the HTTP handler on curl (10–12s). Background warm retries.
	if envBool("HACKME_DESKTOP_MODE", false) {
		return 0, 0, false
	}
	return fetchCurl()
}

func parseCanonicalSupAddressFields(parsed map[string]any) (supUnits, supNonce uint64, ok bool) {
	if parsed == nil {
		return 0, 0, false
	}
	supUnits = asUint64(parsed["balance_sup_units"])
	if supUnits == 0 {
		if f := parseAnyFloat(parsed["balance_sup"]); f > 0 {
			supUnits = chain.SUPToUnits(f)
		}
	}
	supNonce = asUint64(parsed["sup_next_nonce"])
	if supUnits > 0 || supNonce > 0 {
		return supUnits, supNonce, true
	}
	return 0, 0, false
}

// fetchCanonicalSupTransferState loads balance_sup_units and sup_next_nonce from the public command node address API.
func (a *app) fetchCanonicalSupTransferState(ctx context.Context, addr string) (supUnits, supNonce uint64, ok bool) {
	addr = strings.TrimSpace(addr)
	if addr == "" || a == nil {
		return 0, 0, false
	}
	base := strings.TrimRight(strings.TrimSpace(a.canonicalChainBaseURL()), "/")
	if !walletCanonicalBaseUsable(base) {
		return 0, 0, false
	}
	u := base + "/api/address/" + neturl.PathEscape(addr)
	parseBody := func(parsed map[string]any) (uint64, uint64, bool) {
		return parseCanonicalSupAddressFields(parsed)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err == nil {
		client := &http.Client{Timeout: 12 * time.Second}
		if resp, err := client.Do(req); err == nil && resp != nil {
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				var st struct {
					BalanceSUPUnits uint64  `json:"balance_sup_units"`
					BalanceSUP      float64 `json:"balance_sup"`
					SUPNextNonce    uint64  `json:"sup_next_nonce"`
				}
				if err := json.NewDecoder(resp.Body).Decode(&st); err == nil {
					units := st.BalanceSUPUnits
					if units == 0 && st.BalanceSUP > 0 {
						units = chain.SUPToUnits(st.BalanceSUP)
					}
					if units > 0 || st.SUPNextNonce > 0 {
						return units, st.SUPNextNonce, true
					}
				}
			}
		}
	}
	curlCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if parsed, err := fetchJSONViaCurl(curlCtx, u, nil); err == nil {
		if units, nonce, ok := parseBody(parsed); ok {
			return units, nonce, true
		}
	}
	return 0, 0, false
}

// fetchCanonicalSupAddressState loads balance_sup_units from the public command node address API.
func (a *app) fetchCanonicalSupAddressState(ctx context.Context, addr string) (supUnits uint64, ok bool) {
	units, _, ok := a.fetchCanonicalSupTransferState(ctx, addr)
	return units, ok
}

func (a *app) addressSupFieldsForResponse(ctx context.Context, addr string) map[string]any {
	out := map[string]any{}
	if a == nil {
		return out
	}
	supSt, err := a.chain.SupAddressState(ctx, addr)
	if err != nil || supSt.BalanceSUPUnits == 0 && supSt.BalanceSUP <= 0 {
		return out
	}
	out["balance_sup"] = supSt.BalanceSUP
	out["balance_sup_units"] = supSt.BalanceSUPUnits
	out["sup_next_nonce"] = supSt.SUPNextNonce
	return out
}

func (a *app) fetchCanonicalStatusTip(ctx context.Context) (hasGenesis bool, tipHeight uint64, tipHash string, ok bool) {
	if a == nil || (a.miner.Running() && !envBool("HACKME_DESKTOP_MODE", false)) {
		return false, 0, "", false
	}
	// Resolve intent via canonicalChainBaseURL (env, P2P peer, coordinator env,
	// or coordinator URL from a running dashboard-started worker). No overlay for pure local-solo.
	base := strings.TrimRight(strings.TrimSpace(a.canonicalChainBaseURL()), "/")
	if base == "" {
		return false, 0, "", false
	}
	if a.canonicalBaseIsSelfNode(base) {
		has, h, tip, _ := a.chainTipForStatus(ctx)
		if strings.TrimSpace(tip) != "" {
			return has, h, tip, true
		}
		return false, 0, "", false
	}
	if !walletCanonicalBaseUsable(base) {
		return false, 0, "", false
	}
	statusURL := canonicalPeerStatusURL(base)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, statusURL, nil)
	if err != nil {
		return false, 0, "", false
	}
	if ctx.Err() != nil {
		return false, 0, "", false
	}
	resp, err := statusOverlayHTTPClient().Do(req)
	if err == nil && resp != nil {
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			var remote struct {
				HasGenesis bool   `json:"has_genesis"`
				TipHeight  uint64 `json:"tip_height"`
				TipHash    string `json:"tip_hash"`
			}
			if decErr := json.NewDecoder(resp.Body).Decode(&remote); decErr == nil && strings.TrimSpace(remote.TipHash) != "" {
				return remote.HasGenesis, remote.TipHeight, remote.TipHash, true
			}
		}
	}
	// No curl subprocess: it ignored parent deadlines and fork-stormed the hub under public /api/status load.
	return false, 0, "", false
}

// applyCanonicalChainTipToMap adds canonical_peer tip fields for /api/global/metrics without replacing local SQLite tip_height.
func (a *app) applyCanonicalChainTipToMap(ctx context.Context, dst map[string]any) {
	if dst == nil {
		return
	}
	hasGen, height, tipHash, ok := a.fetchCanonicalStatusTip(ctx)
	if !ok {
		return
	}
	dst["canonical_tip_height"] = height
	dst["canonical_tip_hash"] = tipHash
	dst["canonical_tip_has_genesis"] = hasGen
	dst["canonical_tip_ok"] = true
	dst["canonical_chain_tip_source"] = "canonical_peer"
}

// applyCanonicalChainTipToStatusMap adds canonical tip hints on flat /api/status JSON without replacing local ledger tip_height/tip_hash.
func (a *app) applyCanonicalChainTipToStatusMap(ctx context.Context, dst map[string]any) {
	if dst == nil {
		return
	}
	hasGen, height, tipHash, ok := a.fetchCanonicalStatusTip(ctx)
	if !ok {
		return
	}
	dst["canonical_tip_height"] = height
	dst["canonical_tip_hash"] = tipHash
	dst["canonical_tip_has_genesis"] = hasGen
	dst["canonical_tip_ok"] = true
	dst["canonical_tip_sync_source"] = "canonical_peer"
}

// applyFollowerCanonicalTipSnapshot fills canonical_tip_* via HTTP overlay to the public command node (P2P not required).
func (a *app) applyFollowerCanonicalTipSnapshot(ctx context.Context, dst map[string]any, quickTimeout time.Duration) {
	if a == nil || dst == nil || !a.networkModeActive() {
		return
	}
	if a.miner.Running() && !envBool("HACKME_DESKTOP_MODE", false) {
		return
	}
	if hasC, hC, tipC, ok := a.readCanonicalTipCache(); ok {
		dst["canonical_tip_height"] = hC
		dst["canonical_tip_hash"] = tipC
		dst["canonical_tip_has_genesis"] = hasC
		dst["canonical_tip_ok"] = true
		dst["canonical_tip_sync_source"] = "canonical_peer_cache"
	}
	if quickTimeout <= 0 {
		quickTimeout = 900 * time.Millisecond
	}
	quickCtx, cancel := context.WithTimeout(ctx, quickTimeout)
	hasGen, hNow, tipNow, okNow := a.fetchCanonicalStatusTip(quickCtx)
	cancel()
	if okNow && strings.TrimSpace(tipNow) != "" {
		dst["canonical_tip_height"] = hNow
		dst["canonical_tip_hash"] = tipNow
		dst["canonical_tip_has_genesis"] = hasGen
		dst["canonical_tip_ok"] = true
		dst["canonical_tip_sync_source"] = "canonical_peer"
		a.cacheCanonicalTip(hasGen, hNow, tipNow)
	}
}

// applyDisplayTipHeight sets display_tip_height for dashboards: canonical on followers, local SQLite on command nodes.
func applyDisplayTipHeight(dst map[string]any) {
	if dst == nil {
		return
	}
	display := asUint64(dst["tip_height"])
	net, _ := dst["network_mode_active"].(bool)
	if ct := asUint64(dst["canonical_tip_height"]); net && ct > 0 {
		display = ct
	}
	dst["display_tip_height"] = display
}

func coordinatorToken() string {
	return strings.TrimSpace(os.Getenv("HACKME_POOL_COORDINATOR_TOKEN"))
}

// coordinatorAdminToken is the hub admin secret for privileged pool APIs.
// Never falls back to worker token or Orders publish token.
func coordinatorAdminToken() string {
	return poolsync.CoordinatorAdminToken()
}

// coordinatorOrdersCustomerToken prefers scoped pool.orders.token / publish env,
// then admin — for progress, findings mirror, and settle-pull (rc18.1+).
func coordinatorOrdersCustomerToken() string {
	return poolsync.OrdersCustomerToken()
}

func postCoordinatorWorkAdmin(ctx context.Context, base, path string, body []byte) (map[string]any, int, error) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return nil, 0, fmt.Errorf("coordinator url is empty")
	}
	tok := coordinatorAdminToken()
	if tok == "" {
		return nil, 0, fmt.Errorf("coordinator admin token not configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+path, bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", tok)
	req.Header.Set(coordinatorForwardHeader, "1")
	res, err := coordinatorHTTPClient().Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	out := map[string]any{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	return out, res.StatusCode, nil
}

func fetchCoordinatorStats(ctx context.Context, base string) (lanpool.NetworkStatsResponse, error) {
	var out lanpool.NetworkStatsResponse
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return out, fmt.Errorf("coordinator url is empty")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/network/stats", nil)
	if err != nil {
		return out, err
	}
	req.Header.Set(coordinatorForwardHeader, "1")
	res, err := coordinatorHTTPClient().Do(req)
	if err != nil {
		// Fallback: read canonical aggregate /api/global/metrics from same host.
		if gm, gmErr := fetchGlobalMetricsFromCoordinatorHost(ctx, base); gmErr == nil {
			netPart := mapFromAny(gm["network"])
			out.TotalMiners = int(asUint64(netPart["total_miners"]))
			out.GlobalHashrateTHS = asFloat64(netPart["global_hashrate_th_s"])
			out.PeerConnections = int(asUint64(netPart["peer_connections"]))
			out.TopMiners = anySliceToStringSlice(anySlice(netPart["top_miners"]))
			out.Note = asString(netPart["note"])
			out.PoolHashrateGHS = asFloat64(netPart["pool_hashrate_gh_s"])
			out.PoolHashrateGHSDelivered = asFloat64(netPart["pool_hashrate_gh_s_delivered"])
			out.PoolHashrateGHSDevice = asFloat64(netPart["pool_hashrate_gh_s_device"])
			out.PoolHashrateKind = asString(netPart["pool_hashrate_kind"])
			out.PoolHashrateNote = asString(netPart["pool_hashrate_note"])
			if out.TotalMiners > 1 {
				return overlayCoordinatorNetworkStatsFromWork(ctx, base, out), nil
			}
		}
		if fb, fbErr := coordinatorStatsFromWorkFallback(ctx, base); fbErr == nil {
			return fb, nil
		}
		return out, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 1024))
		statusErr := fmt.Errorf("coordinator stats status=%d body=%s", res.StatusCode, strings.TrimSpace(string(b)))
		// Fleet nginx :18083 publishes /api/work/stats. Until the prepared
		// /api/network/stats allowlist is installed, that GET is nginx 403.
		// Hub HACKME_POOL_COORDINATOR_URL points at that front, so a 403 here must
		// not collapse public miner counts to the local command-node fallback of 1.
		if fb, fbErr := coordinatorStatsFromWorkFallback(ctx, base); fbErr == nil {
			return fb, nil
		}
		return out, statusErr
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return out, err
	}
	return overlayCoordinatorNetworkStatsFromWork(ctx, base, out), nil
}

// overlayCoordinatorNetworkStatsFromWork keeps public pool GH/s on verified
// delivered shares even if a coordinator /api/network/stats body still headlines
// a board/device or push_work declared sum.
func overlayCoordinatorNetworkStatsFromWork(ctx context.Context, base string, stats lanpool.NetworkStatsResponse) lanpool.NetworkStatsResponse {
	ws, err := fetchCoordinatorWorkStats(ctx, base, false)
	if err != nil || ws == nil {
		if stats.PoolHashrateKind == "delivered_verified_shares_10m" && stats.PoolHashrateGHSDelivered > 0 {
			stats.PoolHashrateGHS = stats.PoolHashrateGHSDelivered
			stats.GlobalHashrateTHS = stats.PoolHashrateGHSDelivered / 1000.0
			return stats
		}
		if stats.PoolHashrateGHSDelivered > 0 {
			stats.PoolHashrateGHS = stats.PoolHashrateGHSDelivered
			stats.GlobalHashrateTHS = stats.PoolHashrateGHSDelivered / 1000.0
			return stats
		}
		// Old coordinator bodies have no delivered field. Do not keep a device Σ headline.
		stats.GlobalHashrateTHS = 0
		stats.PoolHashrateGHS = 0
		stats.PoolHashrateKind = "delivered_unavailable"
		return stats
	}
	stats = applyDeliveredWorkToNetworkStats(stats, ws)
	stats = applyMeasuredWorkRigsToNetworkStats(stats, ws)
	return applyWorkOnlineMinersToNetworkStats(stats, ws)
}

// applyWorkOnlineMinersToNetworkStats keeps public /api/network/stats
// total_miners on coordinator workers_online. A proxied coordinator body can
// still count only fresh push_work heartbeats while active_rigs already lists
// the work/stats online set.
func applyWorkOnlineMinersToNetworkStats(stats lanpool.NetworkStatsResponse, ws map[string]any) lanpool.NetworkStatsResponse {
	n := workOnlineMinerCount(ws)
	if n <= 0 {
		return stats
	}
	stats.TotalMiners = n
	stats.PeerConnections = n
	return stats
}

func applyDeliveredWorkToNetworkStats(stats lanpool.NetworkStatsResponse, ws map[string]any) lanpool.NetworkStatsResponse {
	delivered := deliveredWorkHashrateGH(ws)
	device := parseAnyFloat(ws["pool_hashrate_gh_s_device"])
	kind, _ := ws["pool_hashrate_kind"].(string)
	if kind == "" {
		if delivered > 0 {
			kind = "delivered_verified_shares_10m"
		} else {
			kind = "delivered_unavailable"
		}
	}
	stats.PoolHashrateGHS = delivered
	stats.PoolHashrateGHSDelivered = parseAnyFloat(ws["pool_hashrate_gh_s_delivered"])
	if stats.PoolHashrateGHSDelivered <= 0 {
		stats.PoolHashrateGHSDelivered = delivered
	}
	stats.PoolHashrateGHSDevice = device
	stats.PoolHashrateKind = kind
	stats.GlobalHashrateTHS = delivered / 1000.0
	if note, _ := ws["pool_hashrate_note"].(string); note != "" {
		stats.PoolHashrateNote = note
	}
	return stats
}

// coordinatorStatsFromWorkFallback rebuilds network stats from public work stats
// when coordinator /api/network/stats is blocked (pool-direct nginx 403).
func coordinatorStatsFromWorkFallback(ctx context.Context, base string) (lanpool.NetworkStatsResponse, error) {
	ws, err := fetchCoordinatorWorkStats(ctx, base, false)
	if err != nil {
		return lanpool.NetworkStatsResponse{}, err
	}
	out, ok := networkStatsFromCoordinatorWork(ws)
	if !ok {
		return lanpool.NetworkStatsResponse{}, fmt.Errorf("coordinator work stats missing online miner count")
	}
	return out, nil
}

func workOnlineMinerCount(ws map[string]any) int {
	if ws == nil {
		return 0
	}
	n := int(asUint64(ws["workers_online"]))
	if n == 0 {
		n = int(asUint64(ws["miners"]))
	}
	return n
}

func uniqueActiveRigWorkers(v any) int {
	seen := map[string]struct{}{}
	for _, row := range anySlice(v) {
		m := mapFromAny(row)
		wid := strings.TrimSpace(asString(m["worker_id"]))
		if wid == "" {
			continue
		}
		seen[wid] = struct{}{}
	}
	return len(seen)
}

// deliveredWorkHashrateGH is the public pool headline: verified delivered shares.
// Board/device Σ stays off this path even when pool_hashrate_gh_s is a stale board number.
func deliveredWorkHashrateGH(ws map[string]any) float64 {
	if ws == nil {
		return 0
	}
	if delivered := parseAnyFloat(ws["pool_hashrate_gh_s_delivered"]); delivered > 0 {
		return delivered
	}
	kind, _ := ws["pool_hashrate_kind"].(string)
	if kind == "delivered_verified_shares_10m" {
		if gh := parseAnyFloat(ws["pool_hashrate_gh_s"]); gh > 0 {
			return gh
		}
	}
	return 0
}

func networkStatsFromCoordinatorWork(ws map[string]any) (lanpool.NetworkStatsResponse, bool) {
	n := workOnlineMinerCount(ws)
	if n <= 0 {
		n = uniqueActiveRigWorkers(ws["active_rigs"])
	}
	if n <= 0 {
		return lanpool.NetworkStatsResponse{}, false
	}
	delivered := deliveredWorkHashrateGH(ws)
	out := lanpool.NetworkStatsResponse{
		TotalMiners:       n,
		PeerConnections:   n,
		GlobalHashrateTHS: delivered / 1000.0,
		Note:              "Coordinator /api/network/stats unavailable; miner count from /api/work/stats online workers.",
		ActiveRigs:        networkRigRowsFromAny(ws["active_rigs"]),
	}
	out = applyDeliveredWorkToNetworkStats(out, ws)
	out = applyMeasuredWorkRigsToNetworkStats(out, ws)
	return out, true
}

func networkRigRowsFromAny(v any) []lanpool.NetworkRigRow {
	if v == nil {
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var rows []lanpool.NetworkRigRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil
	}
	return rows
}

func fetchCoordinatorWorkersByWallet(ctx context.Context, base, address string) (map[string]any, error) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return nil, fmt.Errorf("coordinator url is empty")
	}
	u := base + "/api/work/by-wallet?address=" + neturl.QueryEscape(strings.TrimSpace(address))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set(coordinatorForwardHeader, "1")
	res, err := coordinatorHTTPClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		return nil, fmt.Errorf("coordinator by-wallet http %d: %s", res.StatusCode, strings.TrimSpace(string(b)))
	}
	var out map[string]any
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func fetchCoordinatorWorkStats(ctx context.Context, base string, includeDetails bool) (map[string]any, error) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return nil, fmt.Errorf("coordinator url is empty")
	}
	u := base + "/api/work/stats?details=0"
	if includeDetails {
		u = base + "/api/work/stats?details=1"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set(coordinatorForwardHeader, "1")
	if includeDetails {
		if tok := coordinatorAdminToken(); tok != "" {
			req.Header.Set("X-Hackme-Admin-Token", tok)
		}
	}
	res, err := coordinatorHTTPClient().Do(req)
	if err != nil {
		if coordinatorURLIsLoopback(base) {
			// Skip curl: same-box coordinator should use Go HTTP only (curl fork storm under public poll load).
		} else {
			curlCtx, curlCancel := context.WithTimeout(context.Background(), 6*time.Second)
			curlHdr := map[string]string{coordinatorForwardHeader: "1"}
			if includeDetails {
				if tok := coordinatorAdminToken(); tok != "" {
					curlHdr["X-Hackme-Admin-Token"] = tok
				}
			}
			if parsed, curlErr := fetchJSONViaCurl(curlCtx, u, curlHdr); curlErr == nil && len(parsed) > 0 {
				curlCancel()
				return parsed, nil
			}
			curlCancel()
		}
		// Fallback: read work section from canonical aggregate /api/global/metrics.
		if gm, gmErr := fetchGlobalMetricsFromCoordinatorHost(ctx, base); gmErr == nil {
			workPart := mapFromAny(gm["work"])
			if len(workPart) > 0 {
				return workPart, nil
			}
		}
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 1024))
		body := strings.TrimSpace(string(b))
		// Miner releases ship worker token only; details=1 needs admin. Fall back to public summary.
		if includeDetails && res.StatusCode == http.StatusUnauthorized {
			if basic, err2 := fetchCoordinatorWorkStats(ctx, base, false); err2 == nil {
				return basic, nil
			}
		}
		return nil, fmt.Errorf("coordinator work stats status=%d body=%s", res.StatusCode, body)
	}
	var out map[string]any
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func fetchGlobalMetricsFromCoordinatorHost(ctx context.Context, coordBase string) (map[string]any, error) {
	u, err := neturl.Parse(strings.TrimSpace(coordBase))
	if err != nil || strings.TrimSpace(u.Scheme) == "" || strings.TrimSpace(u.Host) == "" {
		return nil, fmt.Errorf("invalid coordinator base")
	}
	hostBase := strings.TrimRight(u.Scheme+"://"+u.Host, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, hostBase+"/api/global/metrics", nil)
	if err != nil {
		return nil, err
	}
	res, err := coordinatorHTTPClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 1024))
		return nil, fmt.Errorf("global metrics status=%d body=%s", res.StatusCode, strings.TrimSpace(string(b)))
	}
	var out map[string]any
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

// attachPoolLaneCached fills pool difficulty from coordinator cache only (no blocking HTTP).
// Used by /api/status?lite=1 so dashboard polls stay sub-second.
func (a *app) attachPoolLaneCached(statusBody map[string]any) {
	if ws, age, ok := copyCachedWorkStats(workStatsCacheStaleMaxSec); ok {
		applyWorkStatsPoolFields(statusBody, ws)
		statusBody["pool_work_stats_cached_sec"] = age
	}
	coord := strings.TrimRight(strings.TrimSpace(a.coordinatorBaseURL()), "/")
	if coord != "" && asUint64(statusBody["pool_workers_count"]) == 0 {
		a.warmWorkStatsCacheAsync(coord, false)
	}
}

// attachPoolLaneToStatus adds pool/coordinator and canonical-metric fields so read-only
// UIs (explorer, same-origin dashboard) see VPS-aligned difficulty without cross-origin fetches.
func (a *app) attachPoolLaneToStatus(ctx context.Context, statusBody map[string]any) {
	coord := strings.TrimRight(strings.TrimSpace(a.coordinatorBaseURL()), "/")
	var ws map[string]any
	var wsErr error
	var netStats lanpool.NetworkStatsResponse
	var netErr error
	if cached, _, ok := copyCachedWorkStats(workStatsCacheStaleMaxSec); ok {
		ws = cached
	}
	if coord != "" && ws == nil {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, 2000*time.Millisecond)
			defer cancel()
			m, err := fetchCoordinatorWorkStats(cctx, coord, false)
			ws = m
			wsErr = err
			if err == nil && m != nil {
				ensureCoordinatorWorkersMap(m)
				redactPublicWorkStats(m)
				m["source"] = publicCoordinatorSourceLabel(coord)
				storeWorkStatsCache(m)
			}
		}()
		go func() {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
			defer cancel()
			s, err := fetchCoordinatorStats(cctx, coord)
			netStats = s
			netErr = err
		}()
		wg.Wait()
	} else if coord != "" {
		cctx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
		s, err := fetchCoordinatorStats(cctx, coord)
		cancel()
		netStats = s
		netErr = err
	}
	if coord != "" && ws != nil {
		applyWorkStatsPoolFields(statusBody, ws)
	} else if coord != "" && wsErr != nil {
		statusBody["pool_work_stats_error"] = wsErr.Error()
	}
	if coord != "" && netErr == nil {
		statusBody["pool_global_hashrate_th_s"] = netStats.GlobalHashrateTHS
		statusBody["pool_total_miners"] = netStats.TotalMiners
	} else if coord != "" && netErr != nil {
		statusBody["pool_network_stats_error"] = netErr.Error()
	}
	// Exact pool/chain target_mod stays off public /api/status (work/stats redaction class).
}

func anySlice(v any) []any {
	if arr, ok := v.([]any); ok {
		return arr
	}
	return nil
}

func anySliceToStringSlice(src []any) []string {
	if len(src) == 0 {
		return nil
	}
	out := make([]string, 0, len(src))
	for _, v := range src {
		if s := strings.TrimSpace(fmt.Sprintf("%v", v)); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func forwardPushWorkToCoordinator(ctx context.Context, base string, body lanpool.PushWorkBody) error {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return nil
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/push_work", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(coordinatorForwardHeader, "1")
	if t := coordinatorToken(); t != "" {
		req.Header.Set("X-Hackme-Admin-Token", t)
	}
	cl := netutil.HTTPClientNoRedirect(4 * time.Second)
	res, err := cl.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 1024))
		return fmt.Errorf("coordinator push status=%d body=%s", res.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

func (a *app) handleNetworkStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !a.allowRate("network_stats:"+clientIP(r), 30) {
		http.Error(w, "rate limit", http.StatusTooManyRequests)
		return
	}
	if base := a.coordinatorBaseURL(); base != "" && r.Header.Get(coordinatorForwardHeader) != "1" {
		if s, err := fetchCoordinatorStats(r.Context(), base); err == nil {
			// Privileged view only with a configured token that matches (never fail-open
			// when HACKME_ADMIN_TOKEN is unset — HACKME-2026-ADMIN-FAILOPEN-01).
			if !(adminAuthEnabled() && adminRequestAuthed(r)) {
				s = lanpool.RedactPublicNetworkStats(s)
			}
			writeJSON(w, s)
			return
		}
		log.Printf("network/stats coordinator fallback -> local aggregate")
	}
	resp := networkStatsForApp(a)
	if !(adminAuthEnabled() && adminRequestAuthed(r)) {
		resp = lanpool.RedactPublicNetworkStats(resp)
	}
	writeJSON(w, resp)
}

func globalMetricsQueryLite(r *http.Request) bool {
	q := strings.TrimSpace(r.URL.Query().Get("lite"))
	return q == "1" || strings.EqualFold(q, "true")
}

func (a *app) handleGlobalMetrics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// Sibling of 1d98e1a relay allowRate (network_stats / work_stats / …): this public
	// handler fans out to the coordinator on the non-lite path and was missed.
	if !a.allowRate("global_metrics:"+clientIP(r), 20) {
		writeAPIError(w, http.StatusTooManyRequests, "rate_limited", "rate limited", nil)
		return
	}
	if globalMetricsQueryLite(r) {
		now := time.Now().Unix()
		chainPart := map[string]any{
			"has_genesis":  false,
			"tip_height":   uint64(0),
			"tip_hash":     "",
			"total_blocks": uint64(0),
		}
		if a != nil {
			tipCtx, tipCancel := context.WithTimeout(r.Context(), 200*time.Millisecond)
			h, tip, err := a.chain.Tip(tipCtx)
			tipCancel()
			if err == nil && strings.TrimSpace(tip) != "" {
				chainPart["has_genesis"] = true
				chainPart["tip_height"] = h
				chainPart["tip_hash"] = tip
				chainPart["total_blocks"] = h + 1
			}
			overlayCtx, overlayCancel := context.WithTimeout(r.Context(), 800*time.Millisecond)
			a.applyCanonicalChainTipToMap(overlayCtx, chainPart)
			overlayCancel()
		}
		writeJSON(w, map[string]any{
			"ok":            true,
			"global_source": "lite",
			"sample_ts":     now,
			"chain":         chainPart,
			"network":       map[string]any{"ok": false, "global_source": "lite_skipped"},
			"work":          map[string]any{"ok": false, "global_source": "lite_skipped"},
			"note":          "lite=1: coordinator/network aggregate skipped for fast dashboard paint",
		})
		return
	}
	now := time.Now().Unix()
	var (
		height     uint64
		tip        string
		err        error
		hasGenesis bool
	)
	// Always include local SQLite tip_height — canonical / pool tip is exposed separately (canonical_tip_*).
	tipCtx, tipCancel := context.WithTimeout(r.Context(), 2*time.Second)
	height, tip, err = a.chain.Tip(tipCtx)
	tipCancel()
	hasGenesis = err == nil && strings.TrimSpace(tip) != ""
	chainPart := map[string]any{
		"has_genesis": hasGenesis,
		"tip_height":  height,
		"tip_hash":    tip,
		"total_blocks": func() uint64 {
			if hasGenesis {
				return height + 1
			}
			return 0
		}(),
	}
	if err != nil {
		chainPart["error"] = err.Error()
	}
	overlayCtx, overlayCancel := context.WithTimeout(r.Context(), 3*time.Second)
	a.applyCanonicalChainTipToMap(overlayCtx, chainPart)
	overlayCancel()

	networkPart := map[string]any{
		"ok":            false,
		"global_source": "local_fallback",
		"sample_ts":     now,
		"stale_sec":     int64(0),
	}
	workPart := map[string]any{
		"ok":            false,
		"global_source": "coordinator",
		"sample_ts":     now,
		"stale_sec":     int64(0),
	}
	baseCoord := a.coordinatorBaseURL()
	type coordStatsRes struct {
		stats lanpool.NetworkStatsResponse
		err   error
	}
	type coordWorkRes struct {
		work map[string]any
		err  error
	}
	var (
		statsCh chan coordStatsRes
		workCh  chan coordWorkRes
	)
	if baseCoord != "" {
		statsCh = make(chan coordStatsRes, 1)
		workCh = make(chan coordWorkRes, 1)
		go func() {
			coordCtx, coordCancel := context.WithTimeout(r.Context(), 25*time.Second)
			defer coordCancel()
			s, err := fetchCoordinatorStats(coordCtx, baseCoord)
			statsCh <- coordStatsRes{stats: s, err: err}
		}()
		go func() {
			workCtx, workCancel := context.WithTimeout(r.Context(), 25*time.Second)
			defer workCancel()
			ws, err := fetchCoordinatorWorkStats(workCtx, baseCoord, false)
			workCh <- coordWorkRes{work: ws, err: err}
		}()
	}
	if statsCh != nil {
		statsRes := <-statsCh
		if statsRes.err == nil {
			networkPart["ok"] = true
			networkPart["global_source"] = "coordinator"
			networkPart["total_miners"] = statsRes.stats.TotalMiners
			networkPart["global_hashrate_th_s"] = statsRes.stats.GlobalHashrateTHS
			networkPart["peer_connections"] = statsRes.stats.PeerConnections
			networkPart["active_rigs"] = statsRes.stats.ActiveRigs
			networkPart["top_miners"] = statsRes.stats.TopMiners
			networkPart["global_mock"] = statsRes.stats.GlobalMock
			networkPart["note"] = statsRes.stats.Note
		} else {
			networkPart["error"] = statsRes.err.Error()
		}
	}
	if ok, _ := networkPart["ok"].(bool); !ok {
		s := networkStatsForApp(a)
		networkPart["ok"] = true
		networkPart["global_source"] = "local_fallback"
		networkPart["total_miners"] = s.TotalMiners
		networkPart["global_hashrate_th_s"] = s.GlobalHashrateTHS
		networkPart["peer_connections"] = s.PeerConnections
		networkPart["active_rigs"] = s.ActiveRigs
		networkPart["top_miners"] = s.TopMiners
		networkPart["global_mock"] = s.GlobalMock
		networkPart["note"] = s.Note
	}

	if workCh != nil {
		workRes := <-workCh
		if workRes.err == nil {
			ws := workRes.work
			workPart["ok"] = true
			workPart["submitted_items"] = asUint64(ws["submitted_items"])
			workPart["accepted_attempts"] = asUint64(ws["accepted_attempts"])
			workPart["total_payout_hmc"] = ws["total_payout_hmc"]
			workPart["pool_hashrate_gh_s"] = ws["pool_hashrate_gh_s"]
			workPart["pool_hashrate_gh_s_delivered"] = ws["pool_hashrate_gh_s_delivered"]
			workPart["pool_hashrate_gh_s_device"] = ws["pool_hashrate_gh_s_device"]
			workPart["pool_hashrate_kind"] = ws["pool_hashrate_kind"]
			workPart["base_reward_hmc"] = ws["base_reward_hmc"]
			workPart["found_bonus_hmc"] = ws["found_bonus_hmc"]
			workPart["tip_height"] = ws["tip_height"]
			workPart["workers"] = ws["workers"]
			workPart["miners"] = ws["miners"]
			workPart["active_rigs"] = ws["active_rigs"]
			workPart["workers_online"] = ws["workers_online"]
			wc := asUint64(ws["workers_count"])
			if wc == 0 {
				wc = uint64(len(mapFromAny(ws["workers"])))
			}
			workPart["workers_count"] = wc
			// Do not publish exact target_mod / issued_ranges on the public aggregate.
		} else {
			workPart["reason"] = "coordinator_unavailable"
			workPart["error"] = workRes.err.Error()
		}
	} else {
		workPart["reason"] = "coordinator_not_configured"
	}
	applyPoolHashrateToNetwork(networkPart, workPart)
	mergeWorkActiveRigsIntoNetwork(networkPart, workPart)
	applyWorkOnlineMinersToNetwork(networkPart, workPart)
	if !(adminAuthEnabled() && adminRequestAuthed(r)) {
		redactPublicGlobalNetworkPart(networkPart)
	}
	if workers, ok := workPart["workers"].(map[string]any); ok {
		tmp := map[string]any{"workers": workers, "active_rigs": workPart["active_rigs"]}
		redactPublicWorkStats(tmp)
		workPart["workers"] = tmp["workers"]
		if ar, ok := tmp["active_rigs"]; ok {
			workPart["active_rigs"] = ar
		}
		workPart["workers_count"] = tmp["workers_count"]
		workPart["workers_keys"] = "pseudonym_v1"
	}

	writeJSON(w, map[string]any{
		"ok":            true,
		"global_source": "vps_node+coordinator",
		"sample_ts":     now,
		"stale_sec":     int64(0),
		"chain":         chainPart,
		"network":       networkPart,
		"work":          workPart,
	})
}

func (a *app) handleWorkAdminPruneWorkers(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !requireAdminAuthStrict(w, r) {
		return
	}
	base := a.coordinatorBaseURL()
	if base == "" {
		writeJSON(w, map[string]any{"ok": false, "reason": "coordinator_not_configured"})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "reason": "read_body", "message": err.Error()})
		return
	}
	if len(body) == 0 {
		body = []byte(`{"stale_sec":600,"max_payout_hmc":0.001}`)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	out, code, err := postCoordinatorWorkAdmin(ctx, base, "/api/work/admin/prune-workers", body)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "reason": "coordinator_unavailable", "message": err.Error()})
		return
	}
	if code != http.StatusOK {
		writeJSON(w, map[string]any{"ok": false, "reason": "coordinator_http", "status": code, "coordinator": out})
		return
	}
	if removed, ok := out["removed"].([]any); ok && len(removed) > 0 {
		ids := make([]string, 0, len(removed))
		for _, v := range removed {
			if s := strings.TrimSpace(fmt.Sprintf("%v", v)); s != "" {
				ids = append(ids, s)
			}
		}
		pruneWorkerCoordinatorMirror(ids)
	}
	invalidateWorkStatsCache()
	writeJSON(w, out)
}

func (a *app) handleWorkAdminRevokeWorker(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !requireAdminAuthStrict(w, r) {
		return
	}
	base := a.coordinatorBaseURL()
	if base == "" {
		writeJSON(w, map[string]any{"ok": false, "reason": "coordinator_not_configured"})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "reason": "read_body", "message": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	out, code, err := postCoordinatorWorkAdmin(ctx, base, "/api/work/admin/revoke-worker", body)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "reason": "coordinator_unavailable", "message": err.Error()})
		return
	}
	if code != http.StatusOK {
		writeJSON(w, map[string]any{"ok": false, "reason": "coordinator_http", "status": code, "coordinator": out})
		return
	}
	if ok, _ := out["ok"].(bool); ok {
		if wid := strings.TrimSpace(fmt.Sprintf("%v", out["worker_id"])); wid != "" {
			pruneWorkerCoordinatorMirror([]string{wid})
		}
	}
	invalidateWorkStatsCache()
	writeJSON(w, out)
}

func (a *app) handleWorkStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// Public coordinator relay — same amp class as by-wallet / marketplace (fimasw).
	if !a.allowRate("work_stats:"+clientIP(r), 40) {
		http.Error(w, "rate limit", http.StatusTooManyRequests)
		return
	}
	base := a.coordinatorBaseURL()
	if base == "" {
		writeJSON(w, map[string]any{
			"ok":      false,
			"reason":  "coordinator_not_configured",
			"message": "set HACKME_POOL_COORDINATOR_URL to proxy /api/work/stats from coordinator",
		})
		return
	}
	includeDetails := strings.TrimSpace(strings.ToLower(r.URL.Query().Get("details")))
	wantDetails := includeDetails == "1" || includeDetails == "true" || includeDetails == "yes"
	// C1: never attach coordinator admin token for unauthenticated public callers.
	adminDetails := wantDetails && hasValidAdminAuth(r)
	if wantDetails && !adminDetails {
		w.Header().Set("X-Hackme-Details-Redacted", "1")
	}
	maxCacheAge := int64(workStatsCacheFreshSec)
	if adminDetails {
		maxCacheAge = 12
	}
	if cached, age, ok := copyCachedWorkStatsLane(adminDetails, maxCacheAge); ok {
		out := map[string]any{}
		for k, v := range cached {
			out[k] = v
		}
		ensureCoordinatorWorkersMap(out)
		if adminDetails {
			a.enrichWorkStatsDesktopWorker(out)
			out["details"] = true
			out["source"] = base
		} else {
			redactPublicWorkStats(out)
			out["source"] = publicCoordinatorSourceLabel(base)
		}
		out["ok"] = true
		out["stale"] = age > int64(workStatsCacheFreshSec)
		out["stale_sec"] = age
		out["cache_hit"] = true
		writeJSON(w, out)
		if age >= int64(workStatsCacheFreshSec) {
			a.warmWorkStatsCacheAsync(base, adminDetails)
		}
		return
	}
	if cached, age, ok := copyCachedWorkStatsLane(adminDetails, workStatsCacheStaleMaxSec); ok {
		out := map[string]any{}
		for k, v := range cached {
			out[k] = v
		}
		ensureCoordinatorWorkersMap(out)
		if adminDetails {
			a.enrichWorkStatsDesktopWorker(out)
			out["details"] = true
			out["source"] = base
		} else {
			redactPublicWorkStats(out)
			out["source"] = publicCoordinatorSourceLabel(base)
		}
		out["ok"] = true
		out["stale"] = true
		out["stale_sec"] = age
		out["cache_hit"] = true
		writeJSON(w, out)
		a.warmWorkStatsCacheAsync(base, adminDetails)
		return
	}
	fetchTimeout := 4 * time.Second
	if adminDetails {
		fetchTimeout = 7 * time.Second
	}
	coordCtx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
	defer cancel()
	var ws map[string]any
	var stale bool
	var err error
	if adminDetails {
		ws, stale, err = a.resolveCoordinatorWorkStatsAdmin(coordCtx, base)
	} else {
		ws, stale, err = a.resolveCoordinatorWorkStats(coordCtx, base, false)
	}
	if err != nil {
		log.Printf("work/stats coordinator fallback: %v", err)
		src := base
		if !adminDetails {
			src = publicCoordinatorSourceLabel(base)
		}
		writeJSON(w, map[string]any{
			"ok":      false,
			"reason":  "coordinator_unavailable",
			"message": err.Error(),
			"source":  src,
		})
		return
	}
	_ = stale
	ensureCoordinatorWorkersMap(ws)
	workersMap := mapFromAny(ws["workers"])
	workersCount := asUint64(ws["workers_count"])
	if len(workersMap) > 0 && (workersCount == 0 || workersCount != uint64(len(workersMap))) {
		// Prefer merged workers{} length — raw coordinator tracked count can include -gpuN siblings.
		ws["workers_count"] = uint64(len(workersMap))
	}
	ws["ok"] = true
	ws["stale"] = false
	ws["stale_sec"] = int64(0)
	if adminDetails {
		ws["details"] = true
		ws["source"] = base
		a.enrichWorkStatsDesktopWorker(ws)
	} else {
		redactPublicWorkStats(ws)
		ws["source"] = publicCoordinatorSourceLabel(base)
	}
	storeWorkStatsCacheLane(ws, adminDetails)
	writeJSON(w, ws)
}

func (a *app) handleWorkByWallet(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !a.allowRate("work_by_wallet:"+clientIP(r), 20) {
		http.Error(w, "rate limit", http.StatusTooManyRequests)
		return
	}
	addr := strings.TrimSpace(r.URL.Query().Get("address"))
	if addr == "" {
		writeJSON(w, map[string]any{"ok": false, "reason": "address_required", "message": "pass ?address=HMC-..."})
		return
	}
	base := a.coordinatorBaseURL()
	if base == "" {
		writeJSON(w, map[string]any{
			"ok":      false,
			"reason":  "coordinator_not_configured",
			"message": "set HACKME_POOL_COORDINATOR_URL",
		})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	out, err := fetchCoordinatorWorkersByWallet(ctx, base, addr)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "reason": "coordinator_unavailable", "message": err.Error(), "address": addr})
		return
	}
	redactPublicByWallet(out)
	writeJSON(w, out)
}

func mapFromAny(v any) map[string]any {
	if v == nil {
		return map[string]any{}
	}
	switch t := v.(type) {
	case map[string]any:
		return t
	default:
		out := map[string]any{}
		_ = json.Unmarshal([]byte(asString(v)), &out)
		return out
	}
}

// repairWorkerSettlementState clamps local settled_hmc when coordinator restarted and accrued dropped.
func repairWorkerSettlementState(state *workerSettlementState, workers map[string]any) bool {
	if state == nil || len(workers) == 0 {
		return false
	}
	if state.Workers == nil {
		state.Workers = map[string]workerSettlementStateEntry{}
	}
	changed := false
	for wid, v := range workers {
		row := mapFromAny(v)
		accrued := parseAnyFloat(row["payout_hmc"])
		if accrued < 0 {
			accrued = 0
		}
		ent := state.Workers[wid]
		rowChanged := false
		if ent.SettledHMC > accrued+1e-12 {
			ent.SettledHMC = accrued
			rowChanged = true
		}
		accruedSUP := parseAnyFloat(row["payout_sup"])
		if accruedSUP < 0 {
			accruedSUP = 0
		}
		if ent.SettledSUP > accruedSUP+1e-12 {
			ent.SettledSUP = accruedSUP
			rowChanged = true
		}
		if rowChanged {
			state.Workers[wid] = ent
			changed = true
		}
	}
	return changed
}

// redactPublicGlobalNetworkPart applies the same public network redaction as
// /api/network/stats. Merge turns typed rig rows into maps, so this pass
// rewrites both shapes and runs after the work-rig merge.
func redactPublicGlobalNetworkPart(networkPart map[string]any) {
	if networkPart == nil {
		return
	}
	already := strings.TrimSpace(asString(networkPart["workers_keys"])) == "pseudonym_v1"
	rows := anySlice(networkPart["active_rigs"])
	out := make([]any, 0, len(rows))
	for _, row := range rows {
		m := mapFromAny(row)
		if m == nil {
			continue
		}
		m["ip"] = ""
		if !already {
			if key := lanpool.PublicWorkerPseudoKey(asString(m["worker_id"])); key != "" {
				m["worker_id"] = key
				m["name"] = key
			}
		}
		out = append(out, m)
	}
	networkPart["active_rigs"] = out
	networkPart["top_miners"] = nil
	networkPart["workers_keys"] = "pseudonym_v1"
}

// applyMeasuredWorkRigsToNetworkStats copies work-stats card GH/s onto public
// network miner rows. Named-fleet cards may show the declared/paced board GH/s.
func applyMeasuredWorkRigsToNetworkStats(stats lanpool.NetworkStatsResponse, ws map[string]any) lanpool.NetworkStatsResponse {
	if ws == nil {
		return stats
	}
	measured := networkRigRowsFromAny(ws["active_rigs"])
	if len(measured) == 0 {
		return stats
	}
	byID := map[string]lanpool.NetworkRigRow{}
	for _, row := range measured {
		id := strings.TrimSpace(row.WorkerID)
		if id == "" {
			continue
		}
		byID[id] = row
	}
	seen := map[string]struct{}{}
	for i := range stats.ActiveRigs {
		id := strings.TrimSpace(stats.ActiveRigs[i].WorkerID)
		if row, ok := byID[id]; ok {
			stats.ActiveRigs[i].HashrateGHS = row.HashrateGHS
			if row.Source != "" {
				stats.ActiveRigs[i].Source = row.Source
			}
			if row.LastSeenUnix > 0 {
				stats.ActiveRigs[i].LastSeenUnix = row.LastSeenUnix
			}
			seen[id] = struct{}{}
			continue
		}
		stats.ActiveRigs[i].HashrateGHS = 0
	}
	for id, row := range byID {
		if _, ok := seen[id]; ok {
			continue
		}
		stats.ActiveRigs = append(stats.ActiveRigs, row)
	}
	return stats
}

// mergeWorkActiveRigsIntoNetwork merges coordinator submit hashrate rigs into network active_rigs.
// Work-stats cards win over push_work heartbeat rows.
func mergeWorkActiveRigsIntoNetwork(networkPart, workPart map[string]any) {
	if networkPart == nil {
		return
	}
	byID := map[string]map[string]any{}
	for _, row := range anySlice(networkPart["active_rigs"]) {
		m := mapFromAny(row)
		if wid := strings.TrimSpace(asString(m["worker_id"])); wid != "" {
			byID[wid] = m
		}
	}
	workIDs := map[string]struct{}{}
	if workPart != nil {
		for _, row := range anySlice(workPart["active_rigs"]) {
			m := mapFromAny(row)
			wid := strings.TrimSpace(asString(m["worker_id"]))
			if wid == "" {
				continue
			}
			workIDs[wid] = struct{}{}
			if cur, ok := byID[wid]; ok {
				cur["hashrate_gh_s"] = m["hashrate_gh_s"]
				if src := strings.TrimSpace(asString(m["source"])); src != "" {
					cur["source"] = src
				}
				if seen := asUint64(m["last_seen_unix"]); seen > 0 {
					cur["last_seen_unix"] = seen
				}
				byID[wid] = cur
			} else {
				byID[wid] = m
			}
		}
	}
	if len(workIDs) > 0 {
		for id, row := range byID {
			if _, ok := workIDs[id]; !ok {
				row["hashrate_gh_s"] = 0
			}
		}
	}
	if len(byID) == 0 {
		return
	}
	out := make([]any, 0, len(byID))
	for _, r := range byID {
		out = append(out, r)
	}
	networkPart["active_rigs"] = out
}

// applyPoolHashrateToNetwork sets global_hashrate_th_s from verified delivered
// share work. Named-fleet board cards and device Σ stay off the public headline.
func applyPoolHashrateToNetwork(networkPart, workPart map[string]any) {
	if networkPart == nil {
		return
	}
	poolGH := float64(0)
	deliveredGH := float64(0)
	deviceGH := float64(0)
	kind := ""
	if workPart != nil {
		poolGH = parseAnyFloat(workPart["pool_hashrate_gh_s"])
		deliveredGH = parseAnyFloat(workPart["pool_hashrate_gh_s_delivered"])
		deviceGH = parseAnyFloat(workPart["pool_hashrate_gh_s_device"])
		if s, ok := workPart["pool_hashrate_kind"].(string); ok {
			kind = s
		}
	}
	totalGH := deliveredGH
	if !(totalGH > 0) && kind == "delivered_verified_shares_10m" {
		totalGH = poolGH
	}
	if totalGH > 0 {
		networkPart["global_hashrate_th_s"] = totalGH / 1000.0
		networkPart["pool_hashrate_gh_s"] = totalGH
	}
	if deviceGH > 0 {
		networkPart["pool_hashrate_gh_s_device"] = deviceGH
	}
	if deliveredGH > 0 {
		networkPart["pool_hashrate_gh_s_delivered"] = deliveredGH
	}
}

// applyWorkOnlineMinersToNetwork lifts public total_miners to coordinator
// workers_online when local_fallback counted only the command node.
func applyWorkOnlineMinersToNetwork(networkPart, workPart map[string]any) {
	if networkPart == nil {
		return
	}
	n := workOnlineMinerCount(workPart)
	if n <= 0 {
		return
	}
	if int(asUint64(networkPart["total_miners"])) < n {
		networkPart["total_miners"] = n
	}
	if int(asUint64(networkPart["peer_connections"])) == 0 {
		networkPart["peer_connections"] = n
	}
}

// coordinatorWorkersMap returns per-worker rows when present (not a bare online count).
func coordinatorWorkersMap(ws map[string]any) map[string]any {
	if ws == nil {
		return map[string]any{}
	}
	if m, ok := ws["workers"].(map[string]any); ok {
		return m
	}
	return mapFromAny(ws["workers"])
}

// ensureCoordinatorWorkersMap fills ws["workers"] when public coordinator stats omit per-worker rows.
func ensureCoordinatorWorkersMap(ws map[string]any) {
	if ws == nil {
		return
	}
	if _, ok := ws["workers"].(float64); ok {
		return
	}
	if _, ok := ws["workers"].(int); ok {
		return
	}
	if len(coordinatorWorkersMap(ws)) > 0 {
		return
	}
	workersCount := asUint64(ws["workers_count"])
	if workersCount == 0 {
		return
	}
	ws["workers"] = map[string]any{
		"worker-active": map[string]any{
			"accepted_ranges":   asUint64(ws["submitted_items"]),
			"accepted_hits":     asUint64(ws["found_hits"]),
			"accepted_attempts": asUint64(ws["accepted_attempts"]),
			"payout_hmc":        parseAnyFloat(ws["total_payout_hmc"]),
		},
	}
}

// walletWorkerRowMatches returns true when coordinator worker row accrual belongs to nodeAddress wallet.
func walletWorkerRowMatches(nodeAddress, workerID string, row map[string]any, ws map[string]any, payoutMap map[string]string) bool {
	displayAddr := settlementDisplayWalletAddress(nodeAddress, payoutMap)
	nodeAddr := displayAddr
	if nodeAddr == "" {
		nodeAddr = strings.TrimSpace(nodeAddress)
	}
	if nodeAddr == "" {
		return true
	}
	if payoutMap != nil {
		if target := strings.TrimSpace(payoutMap[workerID]); target != "" && strings.EqualFold(target, nodeAddr) {
			return true
		}
	}
	if payoutAddr := strings.TrimSpace(asString(row["payout_address"])); payoutAddr != "" {
		return strings.EqualFold(payoutAddr, nodeAddr)
	}
	lastSigner := strings.TrimSpace(asString(ws["last_signed_miner_address"]))
	wid := strings.ToLower(strings.TrimSpace(workerID))
	if wid == "worker-active" {
		return false
	}
	if lastSigner != "" && strings.EqualFold(lastSigner, nodeAddr) {
		if wid == "" || strings.Contains(wid, "kapa") || strings.Contains(wid, "desktop") || strings.HasSuffix(wid, "-pc") {
			return true
		}
	}
	return false
}

// settlementDisplayWalletAddress prefers WORKER_PAYOUT_MAP targets over the node signer id for accrual UI.
func settlementDisplayWalletAddress(nodeAddress string, payoutMap map[string]string) string {
	for _, target := range payoutMap {
		t := strings.TrimSpace(target)
		if strings.HasPrefix(t, "HMC-") {
			return t
		}
	}
	return strings.TrimSpace(nodeAddress)
}

// walletAccrualSUPFromCoordinator derives accrued/unpaid SUP for the desktop wallet (off-chain until SUP genesis).
func walletAccrualSUPFromCoordinator(ws map[string]any, stateWorkers map[string]workerSettlementStateEntry, nodeAddress, desktopWorkerID string, payoutMap map[string]string) (accrued, settled, unpaid float64) {
	if ws == nil {
		return 0, 0, 0
	}
	workers := coordinatorWorkersMap(ws)
	if len(workers) == 0 {
		return 0, 0, 0
	}
	nodeAddr := settlementDisplayWalletAddress(nodeAddress, payoutMap)
	var sumAccrued, sumSettled float64
	for workerID, v := range workers {
		if !walletWorkerRowMatches(nodeAddr, workerID, mapFromAny(v), ws, payoutMap) {
			continue
		}
		row := mapFromAny(v)
		rowAccrued := parseAnyFloat(row["payout_sup"])
		if rowAccrued < 0 {
			rowAccrued = 0
		}
		ent := stateWorkers[workerID]
		rowSettled := ent.SettledSUP
		if rowSettled < 0 {
			rowSettled = 0
		}
		sumAccrued += rowAccrued
		sumSettled += rowSettled
		unpaid += settlementUnpaidSUP(rowAccrued, ent)
	}
	return sumAccrued, sumSettled, unpaid
}

// walletAccrualFromCoordinator derives accrued/settled/unpaid HMC for the desktop wallet from coordinator stats.
// accrualSource describes how unpaid was attributed (for dashboard transparency).
func walletAccrualFromCoordinator(ws map[string]any, stateWorkers map[string]workerSettlementStateEntry, nodeAddress, desktopWorkerID string, payoutMap map[string]string, localWorkerRunning bool) (accrued, settled, unpaid float64, accrualSource string) {
	if ws == nil {
		return 0, 0, 0, "unavailable"
	}
	accrualSource = "none"
	workers := coordinatorWorkersMap(ws)
	coordHasPerWorker := len(workers) > 0
	if !coordHasPerWorker {
		ensureCoordinatorWorkersMap(ws)
		workers = coordinatorWorkersMap(ws)
	}
	nodeAddr := settlementDisplayWalletAddress(nodeAddress, payoutMap)
	var sumAccrued, sumSettled float64
	for workerID, v := range workers {
		if !walletWorkerRowMatches(nodeAddr, workerID, mapFromAny(v), ws, payoutMap) {
			continue
		}
		row := mapFromAny(v)
		rowAccrued := parseAnyFloat(row["payout_hmc"])
		if rowAccrued < 0 {
			rowAccrued = 0
		}
		ent := stateWorkers[workerID]
		rowSettled := ent.SettledHMC
		if rowSettled < 0 {
			rowSettled = 0
		}
		sumAccrued += rowAccrued
		sumSettled += rowSettled
		unpaid += settlementUnpaidHMC(rowAccrued, ent)
	}
	if sumAccrued > 0 {
		if coordHasPerWorker {
			accrualSource = "per_worker"
		} else {
			accrualSource = "fleet_aggregate"
		}
	}
	// Do not attribute fleet total_payout_hmc to a mapped desktop worker when per-worker rows are missing
	// (public nginx used to drop ?details=1; pool total is mostly other workers e.g. vps-canary).
	if sumAccrued <= 0 && nodeAddr != "" && !coordHasPerWorker && asUint64(ws["workers_count"]) > 0 {
		if accrualSource == "none" {
			accrualSource = "workers_omitted"
		}
	}
	if unpaid < 0 {
		unpaid = 0
	}
	accrued = sumAccrued
	settled = sumSettled
	return
}

func canonicalFetchBudget(ctx context.Context, defaultDur time.Duration) time.Duration {
	if ctx == nil {
		return defaultDur
	}
	if dl, ok := ctx.Deadline(); ok {
		left := time.Until(dl)
		if left <= 0 {
			return 50 * time.Millisecond
		}
		if left < defaultDur {
			return left
		}
	}
	return defaultDur
}

// canonicalOverlayHTTPClient fetches canonical status/metrics without system proxy env.
func canonicalOverlayHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 12 * time.Second
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: (&net.Dialer{
				Timeout:   3 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			ForceAttemptHTTP2:     false,
			TLSHandshakeTimeout:   5 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		},
	}
}

// fetchCanonicalJSON GETs JSON from canonical with a bounded timeout.
func fetchCanonicalJSON(ctx context.Context, url string, timeout time.Duration) (map[string]any, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, false
	}
	req.Header.Set("User-Agent", "HackMe-Node/canonical-overlay")
	req.Header.Set("Accept", "application/json")
	cl := canonicalOverlayHTTPClient(timeout)
	resp, err := cl.Do(req)
	if err != nil || resp == nil {
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	var remote map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&remote); err != nil {
		return nil, false
	}
	return remote, true
}

func applyCanonicalBlockEconomics(s *MetricsSnapshot, bh uint64) bool {
	if s == nil || bh == 0 {
		return false
	}
	s.BlockHeight = bh
	// Followers with empty local tip still need tip_height + Blake3 formula for dashboards.
	if s.TipHeight == 0 || bh > s.TipHeight {
		s.TipHeight = bh
	}
	s.PoHFormulaVersion = chain.PoHFormulaVersionForIndex(bh + 1)
	s.PoHFormula = chain.PoHFormulaLabelForIndex(bh + 1)
	s.PoHActivationHeight = chain.PoHFormulaV3ActivationHeight()
	s.EconNextHalvingBlock = chain.NextHalvingBlock(bh)
	s.EconV2ActivationHeight = chain.EconomicsV2ActivationHeight()
	s.EconV2BaseRewardHMC = chain.V2InitialBaseRewardHMC
	s.EconExpectedEmptyHmcHour = chain.ExpectedEmptyMiningHMCPerHour(bh)
	s.EconBaseRewardNowHMC = chain.BaseRewardForBlockIndex(bh + 1)
	s.EconSUPRewardNow = chain.SUPRewardForBlockIndex(bh + 1)
	s.EconSUPAdminMintRetired = chain.EconomicsV2ActiveForIndex(bh + 1)
	s.EconRewardTailFloorHMC = chain.RewardTailFloorHMC
	if strings.TrimSpace(s.MiningTaskSource) != chain.TaskSourceOrder {
		s.MiningRewardHMC = s.EconBaseRewardNowHMC
	}
	return true
}

// fillMetricsFleetHashrate sets hashrate_th_s from live GPU/worker/pool data (never synthetic).
func (a *app) fillMetricsFleetHashrate(ctx context.Context, s *MetricsSnapshot) {
	if a == nil || s == nil {
		return
	}
	if s.MiningGPUTotalGHS > 0 {
		s.HashrateTHs = s.MiningGPUTotalGHS / 1000.0
		return
	}
	base := strings.TrimRight(a.coordinatorBaseURL(), "/")
	if base == "" {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	ws, err := fetchCoordinatorWorkStats(cctx, base, false)
	if err != nil || ws == nil {
		return
	}
	gh := parseAnyFloat(ws["pool_hashrate_gh_s_delivered"])
	if gh <= 0 {
		kind, _ := ws["pool_hashrate_kind"].(string)
		if kind == "delivered_verified_shares_10m" {
			gh = parseAnyFloat(ws["pool_hashrate_gh_s"])
		}
	}
	if gh > 0 {
		if gh > 5000 {
			gh = 5000
		}
		s.HashrateTHs = gh / 1000.0
	}
}

// overlayCanonicalMiningIntoSnapshot aligns PoH modulus / block-height-derived economics with the canonical
// command node when local PoH search is idle (dashboard worker subprocess or coordinator follower env).
func (a *app) overlayCanonicalMiningIntoSnapshot(ctx context.Context, s *MetricsSnapshot) bool {
	if a == nil || s == nil {
		return false
	}
	// Desktop followers may keep a local miner warm while ledger tip stays empty — still overlay.
	if a.miner.Running() && !envBool("HACKME_DESKTOP_MODE", false) {
		return false
	}
	wantOverlay := a.workerProcessRunning() ||
		envBool("HACKME_DESKTOP_MODE", false) ||
		coordinatorBaseURLFromEnvAndPeers() != "" ||
		strings.TrimSpace(os.Getenv("HACKME_CANONICAL_CHAIN_URL")) != "" ||
		canonicalPeerBaseURLFromEnv() != ""
	if !wantOverlay {
		return false
	}
	base := strings.TrimRight(a.canonicalChainBaseURL(), "/")
	if base == "" {
		return false
	}
	// Command hub must never HTTP-fetch its own /api/metrics (deadlocks under request pile-up).
	if a.canonicalBaseIsSelfNode(base) {
		return false
	}
	out := false
	if status, ok := fetchCanonicalJSON(ctx, base+"/api/status?lite=1", canonicalFetchBudget(ctx, 5*time.Second)); ok {
		if bh := asUint64(status["tip_height"]); bh > 0 {
			if applyCanonicalBlockEconomics(s, bh) {
				out = true
			}
			if tm := asUint64(status["mining_target_mod"]); tm > 0 {
				s.MiningTargetMod = tm
				s.MiningTargetModAtCap = chain.IsPoHTargetModAtCap(tm)
				out = true
			}
			if obs := canonicalMiningObservedSec(status); obs > 0 {
				s.MiningObservedBlockSec = obs
				out = true
			}
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/metrics", nil)
	if err != nil {
		return out
	}
	req.Header.Set("User-Agent", "HackMe-Node/canonical-overlay")
	req.Header.Set("Accept", "application/json")
	metricsTimeout := canonicalFetchBudget(ctx, 8*time.Second)
	if out {
		metricsTimeout = canonicalFetchBudget(ctx, 6*time.Second)
	}
	cl := canonicalOverlayHTTPClient(metricsTimeout)
	resp, err := cl.Do(req)
	if err != nil || resp == nil {
		return out
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return out
	}
	var remote map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&remote); err != nil {
		return out
	}
	sched := false
	if tm := asUint64(remote["mining_target_mod"]); tm > 0 {
		s.MiningTargetMod = tm
		s.MiningTargetModAtCap = chain.IsPoHTargetModAtCap(tm)
		sched = true
		out = true
	}
	if bh := asUint64(remote["block_height"]); bh > 0 {
		s.BlockHeight = bh
		if s.TipHeight == 0 || bh > s.TipHeight {
			s.TipHeight = bh
		}
		sched = true
		out = true
	}
	if th := asUint64(remote["tip_height"]); th > 0 {
		if s.TipHeight == 0 || th > s.TipHeight {
			s.TipHeight = th
		}
		if s.BlockHeight == 0 || th > s.BlockHeight {
			s.BlockHeight = th
		}
		sched = true
		out = true
	}
	if tipHash := strings.TrimSpace(asString(remote["tip_hash"])); tipHash != "" {
		s.TipHash = tipHash
		out = true
	}
	if fv := asInt64(remote["poh_formula_version"]); fv > 0 && fv <= 1<<31-1 {
		s.PoHFormulaVersion = int(fv)
		out = true
	} else if s.TipHeight > 0 {
		s.PoHFormulaVersion = chain.PoHFormulaVersionForIndex(s.TipHeight + 1)
	}
	if f := strings.TrimSpace(asString(remote["poh_formula"])); f != "" {
		s.PoHFormula = f
		out = true
	} else if s.TipHeight > 0 {
		s.PoHFormula = chain.PoHFormulaLabelForIndex(s.TipHeight + 1)
	}
	if act := asUint64(remote["poh_activation_height"]); act > 0 {
		s.PoHActivationHeight = act
		out = true
	} else {
		s.PoHActivationHeight = chain.PoHFormulaV3ActivationHeight()
	}
	if obs := canonicalMiningObservedSec(remote); obs > 0 {
		s.MiningObservedBlockSec = obs
		out = true
	}
	if sched {
		s.EconNextHalvingBlock = chain.NextHalvingBlock(s.BlockHeight)
		s.EconV2ActivationHeight = chain.EconomicsV2ActivationHeight()
		s.EconV2BaseRewardHMC = chain.V2InitialBaseRewardHMC
		s.EconExpectedEmptyHmcHour = chain.ExpectedEmptyMiningHMCPerHour(s.BlockHeight)
		s.EconBaseRewardNowHMC = chain.BaseRewardForBlockIndex(s.BlockHeight + 1)
		s.EconSUPRewardNow = chain.SUPRewardForBlockIndex(s.BlockHeight + 1)
		s.EconSUPAdminMintRetired = chain.EconomicsV2ActiveForIndex(s.BlockHeight + 1)
		if s.PoHFormulaVersion <= 0 && s.TipHeight > 0 {
			s.PoHFormulaVersion = chain.PoHFormulaVersionForIndex(s.TipHeight + 1)
			s.PoHFormula = chain.PoHFormulaLabelForIndex(s.TipHeight + 1)
		}
		if strings.TrimSpace(s.MiningTaskSource) != chain.TaskSourceOrder {
			s.MiningRewardHMC = s.EconBaseRewardNowHMC
		}
	}
	if v := asFloat64(remote["econ_window_total_hmc"]); v > 0 {
		s.EconWindowTotalHMC = v
		out = true
	}
	if v := asFloat64(remote["econ_window_base_hmc"]); v > 0 {
		s.EconWindowBaseHMC = v
		out = true
	}
	if v := asFloat64(remote["econ_window_order_hmc"]); v > 0 {
		s.EconWindowOrderHMC = v
		out = true
	}
	if v := asInt64(remote["econ_window_blocks"]); v > 0 {
		s.EconWindowBlocks = int(v)
		s.MiningPohBlocksLast1h = int(v)
		out = true
	}
	if v := asInt64(remote["econ_window_base_blocks"]); v > 0 {
		s.EconWindowBaseBlocks = int(v)
		out = true
	}
	if v := asInt64(remote["econ_window_order_blocks"]); v > 0 {
		s.EconWindowOrderBlocks = int(v)
		out = true
	}
	if v := asFloat64(remote["mining_hmc_last_hour_approx"]); v > 0 {
		s.MiningHmcLastHourApprox = v
		out = true
	} else if s.EconWindowTotalHMC > 0 {
		s.MiningHmcLastHourApprox = s.EconWindowTotalHMC
		out = true
	}
	if v := asInt64(remote["mining_poh_blocks_last_1h"]); v > 0 {
		s.MiningPohBlocksLast1h = int(v)
		out = true
	}
	if v := asFloat64(remote["econ_window_order_share_pct"]); v > 0 {
		s.EconWindowOrderShare = v
		out = true
	} else if s.EconWindowTotalHMC > 1e-12 {
		s.EconWindowOrderShare = 100 * s.EconWindowOrderHMC / s.EconWindowTotalHMC
	}
	if s.EconWindowSec <= 0 {
		s.EconWindowSec = 3600
	}
	// Overlay supply/burn counters + order burn rate from canonical metrics when present
	// (local follower SQLite often still shows genesis-era tallies).
	if v, ok := remote["econ_total_burned_hmc"]; ok {
		if f := asFloat64(v); f >= 0 {
			s.EconBurnedHMC = f
			out = true
		}
	}
	if v, ok := remote["econ_total_minted_hmc"]; ok {
		if f := asFloat64(v); f >= 0 {
			s.EconMintedHMC = f
			out = true
		}
	}
	if v, ok := remote["econ_circulating_hmc"]; ok {
		if f := asFloat64(v); f >= 0 {
			s.EconCirculating = f
			out = true
		}
	}
	if v, ok := remote["econ_mint_remaining_hmc"]; ok {
		if f := asFloat64(v); f >= 0 {
			s.EconMintRemaining = f
			out = true
		}
	}
	if v, ok := remote["econ_max_supply_hmc"]; ok {
		if f := asFloat64(v); f >= 0 {
			s.EconMaxSupplyHMC = f
			out = true
		}
	}
	if v, ok := remote["econ_order_burn_rate"]; ok {
		if f := asFloat64(v); f > 0 {
			s.EconOrderBurnRate = f
			out = true
		}
	}
	if s.EconMintedHMC > 0 || s.EconBurnedHMC > 0 {
		s.EconBurnImpactPct = chain.BurnImpactPct(chain.EconomicsSnapshot{
			TotalMinted: s.EconMintedHMC,
			TotalBurned: s.EconBurnedHMC,
		})
	}
	if th := s.TipHeight; th > 0 && a.chain != nil {
		a.chain.SetNetworkTipHeight(th)
	}
	return out
}

// handleCanonicalMetricsProxy returns canonical /api/metrics for desktop pool followers (same-origin dashboard fallback).
func (a *app) handleCanonicalMetricsProxy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !a.allowRate("canonical_metrics:"+clientIP(r), 20) {
		http.Error(w, "rate limit", http.StatusTooManyRequests)
		return
	}
	base := strings.TrimRight(strings.TrimSpace(a.canonicalChainBaseURL()), "/")
	if base == "" || a.canonicalBaseIsSelfNode(base) {
		http.Error(w, "canonical metrics not configured", http.StatusNotFound)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	remote, ok := fetchCanonicalJSON(ctx, base+"/api/metrics", 12*time.Second)
	if !ok || remote == nil {
		http.Error(w, "canonical metrics unavailable", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(remote)
}

func (a *app) handlePushWork(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !requireAdminAuthStrict(w, r) {
		return
	}
	if !a.allowRate("push_work:"+clientIP(r), 30) {
		http.Error(w, "rate limited", http.StatusTooManyRequests)
		return
	}
	logAdminAction(r, "push_work")
	if r.Body == nil {
		http.Error(w, "empty body", http.StatusBadRequest)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxPushWorkBodyBytes)
	var body lanpool.PushWorkBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	remote := r.RemoteAddr
	if err := a.rigs.Upsert(remote, body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	id := strings.TrimSpace(body.WorkerID)
	persistLANPeer(r.Context(), a.db, id, a.rigs)
	if base := a.coordinatorBaseURL(); base != "" && r.Header.Get(coordinatorForwardHeader) != "1" {
		if err := forwardPushWorkToCoordinator(r.Context(), base, body); err != nil {
			log.Printf("push_work: coordinator forward failed: %v", err)
		}
	}
	writeJSON(w, map[string]any{"ok": true, "worker_id": id})
}
