package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"hackme/internal/netutil"
	"hackme/internal/workerfuzzloop"
	"hackme/internal/workerlock"
)

// hybridFuzzState shares PoH hashrate with the inline fuzz loop for backpressure.
type hybridFuzzState struct {
	pohGHSMilli    atomic.Int64
	calibGHSMilli  atomic.Int64
	pohUpdatedUnix atomic.Int64
	stats          workerfuzzloop.Stats
	cancel         context.CancelFunc
}

func (h *hybridFuzzState) notePoHGHS(ghs, calib float64) {
	if h == nil {
		return
	}
	if ghs > 0 {
		h.pohGHSMilli.Store(int64(ghs * 1000))
		h.pohUpdatedUnix.Store(time.Now().Unix())
	} else {
		h.pohGHSMilli.Store(0)
	}
	if calib > 0 {
		h.calibGHSMilli.Store(int64(calib * 1000))
	}
}

// startHybridFuzzIfEnabled launches PoH+fuzz dig under the same worker_id.
// Hybrid is ON by default; set HACKME_WORKER_HYBRID_FUZZ=0 to disable.
// Default mode is inline (one binary); set HACKME_WORKER_HYBRID_FUZZ_MODE=process
// for OS-level crash isolation via a supervised workerfuzz child.
func startHybridFuzzIfEnabled(coordURL, token, workerID string) *hybridFuzzState {
	if !workerfuzzloop.HybridFuzzEnabled() {
		return nil
	}
	st := &hybridFuzzState{}
	ctx, cancel := context.WithCancel(context.Background())
	st.cancel = cancel
	mode := workerfuzzloop.HybridFuzzMode()
	fmt.Fprintf(os.Stderr, "workerpoh: hybrid fuzz ON mode=%s worker_id=%s (same id for PoH+fuzz; no *-fuzz sybil row)\n",
		mode, workerID)
	switch mode {
	case "process":
		go superviseHybridFuzzProcess(ctx, coordURL, token, workerID)
	default:
		go runHybridFuzzInline(ctx, st, coordURL, token, workerID)
	}
	return st
}

func runHybridFuzzInline(ctx context.Context, st *hybridFuzzState, coordURL, token, workerID string) {
	priv, pubHex, addr, hybrid, err := workerfuzzloop.LoadHybridKey()
	if err != nil {
		fmt.Fprintf(os.Stderr, "workerpoh: hybrid fuzz disabled: %v\n", err)
		return
	}
	// Dig profile (default): when pool has orders, fuzz must not crawl behind local WASM.
	// Escape hatch: HACKME_WORKER_HYBRID_FUZZ_DIG=0 → old conservative PoH-first defaults.
	dig := hybridDigProfileEnabled()
	defConc, defGap, defTimeout, defFloor := 1, 200, 500, 35
	if dig {
		defConc, defGap, defTimeout, defFloor = 2, 50, 2000, 10
	}
	conc := workerfuzzloop.EnvInt("HACKME_WORKER_HYBRID_FUZZ_CONCURRENCY", defConc)
	if conc > 2 {
		// Hard cap: keep fuzz from starving GPU PoH / desktop CVE soaks on shared hosts.
		conc = 2
	}
	gapMS := workerfuzzloop.EnvInt("HACKME_WORKER_HYBRID_FUZZ_CLAIM_GAP_MS", defGap)
	timeoutMS := workerfuzzloop.EnvInt("HACKME_WORKER_HYBRID_FUZZ_TIMEOUT_MS", defTimeout)
	floorPct := workerfuzzloop.EnvInt("HACKME_WORKER_HYBRID_FUZZ_BACKPRESSURE_PCT", defFloor)
	if floorPct > 100 {
		floorPct = 100
	}
	boostPct := workerfuzzloop.EnvInt("HACKME_WORKER_HYBRID_FUZZ_DIG_BOOST_PCT", workerfuzzloop.DigBoostFloorPct)
	// Values >100 disable boost (see DigBoostFloorPct contract) — do not clamp.
	httpTimeout := hybridDigHTTPTimeout()
	cfg := workerfuzzloop.Config{
		CoordURL:             coordURL,
		Token:                token,
		WorkerID:             workerID,
		MinerAddr:            addr,
		TimeoutMS:            timeoutMS,
		// Hybrid claim/submit must use the same HTTP/1.1 pool client as PoH.
		// The default no-redirect client speaks HTTP/2, and that Cloudflare path
		// can stall a claim POST even after the HTTP/1.1 probe finished.
		HTTPClient:           netutil.HTTPClientPoolOriginDial(httpTimeout),
		Priv:                 priv,
		PubHex:               pubHex,
		Hybrid:               hybrid,
		Concurrency:          conc,
		MinClaimGap:          time.Duration(gapMS) * time.Millisecond,
		LogPrefix:            "workerpoh-fuzz",
		PohGHSMilli:          &st.pohGHSMilli,
		CalibGHSMilli:        &st.calibGHSMilli,
		PohGHSUpdatedUnix:    &st.pohUpdatedUnix,
		BackpressureFloorPct: floorPct,
		DigBoostFloorPct:     boostPct,
	}
	fmt.Fprintf(os.Stderr, "workerpoh: hybrid fuzz inline dig=%v concurrency=%d claim_gap_ms=%d timeout_ms=%d backpressure=%d%% dig_boost=%d%% payout=%s\n",
		dig, conc, gapMS, timeoutMS, floorPct, boostPct, addr)
	for {
		if err := ctx.Err(); err != nil {
			return
		}
		err := workerfuzzloop.Run(ctx, cfg, &st.stats)
		if ctx.Err() != nil {
			return
		}
		fmt.Fprintf(os.Stderr, "workerpoh: hybrid fuzz loop exited (%v); restarting in 3s\n", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
}

func superviseHybridFuzzProcess(ctx context.Context, coordURL, token, workerID string) {
	bin := resolveWorkerfuzzBin()
	if bin == "" {
		fmt.Fprintln(os.Stderr, "workerpoh: hybrid fuzz process mode: workerfuzz binary not found (build ./cmd/workerfuzz or set HACKME_WORKERFUZZ_BIN)")
		return
	}
	niceLevel := workerfuzzloop.EnvInt("HACKME_WORKER_HYBRID_FUZZ_NICE", 10)
	timeoutMS := workerfuzzloop.EnvInt("HACKME_WORKER_HYBRID_FUZZ_TIMEOUT_MS", 500)
	lockDir := strings.TrimSpace(os.Getenv("HACKME_WORKER_LOCK_DIR"))
	backoff := 2 * time.Second
	loggedBusy := false
	for {
		if err := ctx.Err(); err != nil {
			return
		}
		// If a standalone digger already holds the lock, do not spawn/restart-spam.
		if workerlock.Held("workerfuzz", workerID, lockDir) {
			if !loggedBusy {
				fmt.Fprintf(os.Stderr, "workerpoh: hybrid fuzz process: digger already running for worker_id=%s — waiting (no duplicate spawn)\n", workerID)
				loggedBusy = true
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(10 * time.Second):
			}
			continue
		}
		loggedBusy = false
		// Prefer `nice` wrapper so process-mode actually yields CPU to PoH/GPU
		// (SysProcAttr has no portable Nice field on Linux).
		// Do not put the coordinator token in argv — /proc/<pid>/cmdline is world-readable
		// on shared hosts (fimasw CWE-214). workerfuzz already reads COORD_TOKEN from env.
		args := []string{
			"-coord", coordURL,
			"-worker", workerID,
			"-timeout-ms", strconv.Itoa(timeoutMS),
		}
		var cmd *exec.Cmd
		if niceLevel > 0 {
			if niceBin, err := exec.LookPath("nice"); err == nil {
				cmd = exec.CommandContext(ctx, niceBin, append([]string{"-n", strconv.Itoa(niceLevel), bin}, args...)...)
			}
		}
		if cmd == nil {
			cmd = exec.CommandContext(ctx, bin, args...)
		}
		cmd.Stdout = os.Stderr
		cmd.Stderr = os.Stderr
		cmd.Env = append(os.Environ(),
			"COORD_URL="+coordURL,
			"COORD_TOKEN="+token,
			"WORKER_ID="+workerID,
		)
		// Same WORKER_ID as PoH — intentional (one pool row). Child inherits miner seed.
		configureHybridChild(cmd)
		fmt.Fprintf(os.Stderr, "workerpoh: hybrid fuzz process start bin=%s nice=%d\n", bin, niceLevel)
		err := cmd.Run()
		if ctx.Err() != nil {
			return
		}
		// Child exited immediately because lock raced — treat as busy, not crash storm.
		if workerlock.Held("workerfuzz", workerID, lockDir) {
			if !loggedBusy {
				fmt.Fprintf(os.Stderr, "workerpoh: hybrid fuzz process: digger already running for worker_id=%s — waiting (no duplicate spawn)\n", workerID)
				loggedBusy = true
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(10 * time.Second):
			}
			continue
		}
		fmt.Fprintf(os.Stderr, "workerpoh: hybrid fuzz child exited (%v); restart in %s\n", err, backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

func hybridDigProfileEnabled() bool {
	v := strings.TrimSpace(os.Getenv("HACKME_WORKER_HYBRID_FUZZ_DIG"))
	if v == "" {
		return true // default ON: orders must beat local fuzz
	}
	return !workerfuzzloop.Falsy(v)
}

// hybridDigHTTPTimeout returns claim/submit HTTP client timeout for inline fuzz.
// Dig profile floors at 30s — coordinator SQLite lock can exceed a tight 20s env.
func hybridDigHTTPTimeout() time.Duration {
	httpTimeout := workerfuzzloop.HTTPTimeoutFromEnv()
	if hybridDigProfileEnabled() && httpTimeout < 30*time.Second {
		return 30 * time.Second
	}
	return httpTimeout
}

func resolveWorkerfuzzBin() string {
	if v := strings.TrimSpace(os.Getenv("HACKME_WORKERFUZZ_BIN")); v != "" {
		if st, err := os.Stat(v); err == nil && !st.IsDir() {
			return v
		}
	}
	names := []string{"workerfuzz"}
	if runtime.GOOS == "windows" {
		names = []string{"workerfuzz.exe", "workerfuzz"}
	}
	var candidates []string
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		for _, n := range names {
			candidates = append(candidates,
				filepath.Join(dir, n),
				filepath.Join(dir, "..", "bin", n),
			)
		}
	}
	for _, n := range names {
		candidates = append(candidates,
			filepath.Join("bin", n),
			filepath.Join(".", n),
			n,
		)
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			abs, _ := filepath.Abs(c)
			return abs
		}
		if p, err := exec.LookPath(c); err == nil {
			return p
		}
	}
	return ""
}
