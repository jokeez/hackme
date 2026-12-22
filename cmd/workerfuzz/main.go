// workerfuzz — pool distributed fuzz worker (claims WASM check work from coordinator).
//
//	COORD_URL=https://hackme.tech/pool/coordinator COORD_TOKEN=... WORKER_ID=rig-fuzz-01 \
//	HACKME_MINER_ED25519_SEED_HEX=... go run ./cmd/workerfuzz
//
// Prefer hybrid fuzz on workerpoh (default ON) for one worker_id that also digs fuzz.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"hackme/internal/netutil"
	"hackme/internal/operator"
	"hackme/internal/workerfuzzloop"
	"hackme/internal/workerlock"
)

func main() {
	// -hackme-wasm-validate is handled in sandbox.init before flag.Parse.
	coordURL := flag.String("coord", strings.TrimSpace(os.Getenv("COORD_URL")), "coordinator base URL")
	token := flag.String("token", strings.TrimSpace(os.Getenv("COORD_TOKEN")), "coordinator worker or admin token")
	workerID := flag.String("worker", strings.TrimSpace(os.Getenv("WORKER_ID")), "worker id")
	minerAddr := flag.String("miner", strings.TrimSpace(os.Getenv("MINER_ADDRESS")), "HMC payout address (optional with hybrid sig)")
	timeoutMS := flag.Int("timeout-ms", workerfuzzloop.EnvInt("WORKERFUZZ_TIMEOUT_MS", 500), "WASM check timeout ms")
	flag.Parse()
	if *coordURL == "" {
		*coordURL = "http://127.0.0.1:18081"
	}
	if *token == "" {
		*token = strings.TrimSpace(os.Getenv("HACKME_POOL_COORDINATOR_TOKEN"))
	}
	if *token == "" {
		// Lstat+mode via operator.openSecretFile — never follow a planted symlink.
		*token = operator.ReadCoordinatorWorkerToken()
	}
	if *token == "" {
		*token = operator.ReadPoolMinerToken()
	}
	if *workerID == "" {
		*workerID = "workerfuzz-1"
	}
	if !workerfuzzloop.Truthy(os.Getenv("HACKME_WORKER_SKIP_INSTANCE_LOCK")) {
		g, err := workerlock.Acquire("workerfuzz", *workerID, strings.TrimSpace(os.Getenv("HACKME_WORKER_LOCK_DIR")))
		if err != nil {
			if errors.Is(err, workerlock.ErrAlreadyRunning) {
				fmt.Fprintf(os.Stderr, "workerfuzz: %v\n", err)
				os.Exit(2)
			}
			fmt.Fprintf(os.Stderr, "workerfuzz: instance lock: %v\n", err)
			os.Exit(1)
		}
		defer g.Release()
	}
	priv, pubHex, derivedAddr, hybrid, err := workerfuzzloop.LoadHybridKey()
	if err != nil {
		fmt.Fprintf(os.Stderr, "workerfuzz: %v\n", err)
		os.Exit(1)
	}
	if hybrid {
		if *minerAddr == "" {
			*minerAddr = derivedAddr
		} else if !strings.EqualFold(strings.TrimSpace(*minerAddr), derivedAddr) {
			fmt.Fprintf(os.Stderr, "workerfuzz: MINER_ADDRESS=%s ignored; hybrid signer binds payout=%s\n",
				strings.TrimSpace(*minerAddr), derivedAddr)
			*minerAddr = derivedAddr
		}
		fmt.Fprintf(os.Stderr, "workerfuzz: hybrid signer payout=%s\n", derivedAddr)
	}
	base := netutil.ResolveClaimCoordinatorURL(*coordURL)
	if base != strings.TrimRight(*coordURL, "/") {
		fmt.Fprintf(os.Stderr, "workerfuzz: coordinator %s claim path did not finish; using %s\n", strings.TrimRight(*coordURL, "/"), base)
	}
	cl := newWorkerfuzzHTTPClient()
	fmt.Fprintf(os.Stderr, "workerfuzz: coord=%s worker=%s\n", base, *workerID)

	huntExec := huntHarnessExecForStandalone()
	if huntExec == "" {
		fmt.Fprintf(os.Stderr, "workerfuzz: dig-only — no Hunt engine usable (need clang or afl-fuzz, plus bwrap, on PATH=%s); Hunt shards will not be offered\n", os.Getenv("PATH"))
	} else {
		fmt.Fprintf(os.Stderr, "workerfuzz: hunt-capable exec=%s engines=%s\n", huntExec, workerfuzzloop.HuntEnginesClaimCSV())
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg := workerfuzzloop.Config{
		CoordURL:   base,
		Token:      *token,
		WorkerID:   *workerID,
		MinerAddr:  *minerAddr,
		TimeoutMS:  *timeoutMS,
		HTTPClient: cl,
		Priv:       priv,
		PubHex:     pubHex,
		Hybrid:     hybrid,
		// Dig-only when no local Hunt engines (Windows OOTB / Linux without clang).
		HuntHarnessExec: huntExec,
		Concurrency:     workerfuzzloop.EnvInt("HACKME_WORKER_HYBRID_FUZZ_CONCURRENCY", 1),
		MinClaimGap:     workerfuzzloop.EnvDurationMS("HACKME_WORKER_HYBRID_FUZZ_CLAIM_GAP_MS", 50),
		LogPrefix:       "workerfuzz",
	}
	var st workerfuzzloop.Stats
	if err := workerfuzzloop.Run(ctx, cfg, &st); err != nil && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "workerfuzz: %v\n", err)
		os.Exit(1)
	}
}

// newWorkerfuzzHTTPClient refuses redirects: claim/submit carry X-Hackme-Admin-Token (WFUZZ-REDIR-01).
// The pool client dials the origin IP for hackme.tech so a stalled CDN is not the claim path.
func newWorkerfuzzHTTPClient() *http.Client {
	return netutil.HTTPClientPoolOriginDial(workerfuzzloop.HTTPTimeoutFromEnv())
}

// huntHarnessExecForStandalone advertises a Hunt harness only when a local engine
// is usable, or HACKME_HUNT_HARNESS_EXEC is set. Empty → Dig-only claim posture.
func huntHarnessExecForStandalone() string {
	if v := strings.TrimSpace(os.Getenv("HACKME_HUNT_HARNESS_EXEC")); v != "" {
		return v
	}
	if len(workerfuzzloop.DetectHuntEngines()) == 0 {
		return ""
	}
	return workerfuzzloop.EnvHuntHarnessOrLibFuzzer()
}
