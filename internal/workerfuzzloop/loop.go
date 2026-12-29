// Package workerfuzzloop runs coordinator fuzz claim/submit digs.
// Used by cmd/workerfuzz and by workerpoh when HACKME_WORKER_HYBRID_FUZZ=1.
package workerfuzzloop

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hackme/internal/chain"
	"hackme/internal/fuzzengine"
	"hackme/internal/hunt"
	"hackme/internal/netutil"
	"hackme/internal/poolfuzz"
	"hackme/internal/sandbox"
	"hackme/internal/worksubmit"
)

// Version is stamped at link time (-X hackme/internal/workerfuzzloop.Version=…).
// Falls back to a fleet-gate baseline when unset.
var Version = "0.1.0-rc19"

// ClaimResp is one leased fuzz work item from the coordinator.
type ClaimResp struct {
	OK                   bool             `json:"ok"`
	Reason               string           `json:"reason,omitempty"`
	WorkID               string           `json:"work_id,omitempty"`
	CampaignID           string           `json:"campaign_id,omitempty"`
	ItemID               int64            `json:"item_id,omitempty"`
	InputN               uint64           `json:"input_n,omitempty"`
	ActualInput          uint64           `json:"actual_input,omitempty"`
	InputMode            string           `json:"input_mode,omitempty"`
	InputBytesHex        string           `json:"input_bytes_hex,omitempty"`
	DepthTier            string           `json:"depth_tier,omitempty"`
	PerRunHMC            float64          `json:"per_run_hmc,omitempty"`
	ExecPerUnit          int              `json:"exec_per_unit,omitempty"`
	MaxInputBytes        int              `json:"max_input_bytes,omitempty"`
	CoverageKind         string           `json:"coverage_kind,omitempty"`
	WasmCheckHex         string           `json:"wasm_check_hex,omitempty"`
	CheckSemantics       string           `json:"check_semantics,omitempty"`
	CorpusSeeds          []map[string]any `json:"corpus_seeds,omitempty"`
	CorpusSnapshotSHA256 string           `json:"corpus_snapshot_sha256,omitempty"`
	CorpusLight          bool             `json:"corpus_light,omitempty"`
	TaskClass            string           `json:"task_class,omitempty"`
	WorkKind             string           `json:"work_kind,omitempty"`
	HarnessHash          string           `json:"harness_hash,omitempty"`
	UpstreamTargetID     string           `json:"upstream_target_id,omitempty"`
	HuntSource           string           `json:"hunt_source,omitempty"`
	HuntPinPath          string           `json:"hunt_pin_path,omitempty"`
	HuntSourceRel        string           `json:"hunt_source_rel,omitempty"`
	HarnessFetchURL      string           `json:"harness_fetch_url,omitempty"`
	HarnessContentSHA256 string           `json:"harness_content_sha256,omitempty"`
	HuntDetectLeaks      bool             `json:"hunt_detect_leaks,omitempty"`
	// PowerMutCap / HavocDeepV28 / HavocDeepV210 mirror the campaign's mutation scheduling so the
	// worker's exec chain derives the same inputs as the coordinator's replay.
	PowerMutCap   int  `json:"power_mut_cap,omitempty"`
	HavocDeepV28  bool `json:"havoc_deep_v28,omitempty"`
	HavocDeepV210 bool `json:"havoc_deep_v210,omitempty"`
	// DigGPUMutators / CorpusExploreV2 mirror SegmentExecInput gates (report #31).
	DigGPUMutators  bool `json:"dig_gpu_mutators,omitempty"`
	CorpusExploreV2 bool `json:"corpus_explore_v2,omitempty"`
	// SeedByteCorpus mirrors the campaign seed_byte_corpus so worker-side exec input
	// derivation stays identical to the coordinator's verification replay.
	SeedByteCorpus []any `json:"seed_byte_corpus,omitempty"`
	// MutatorDictHex is Dig pack dictionary (hex) for SegmentExecInput parity.
	MutatorDictHex string `json:"mutator_dict_hex,omitempty"`
	// LibFuzzerDictHex is AFL/libFuzzer dictionary text (hex) for -dict=.
	LibFuzzerDictHex string `json:"libfuzzer_dict_hex,omitempty"`
	// HuntEngine is libfuzzer|aflpp|byte (coverage-guided Hunt).
	HuntEngine string `json:"hunt_engine,omitempty"`
	Engine     string `json:"engine,omitempty"`
	// EngineLeaseSec is wall seconds for coverage engines.
	EngineLeaseSec int `json:"engine_lease_sec,omitempty"`
	// EngineProfile is fleet|deep.
	EngineProfile string `json:"engine_profile,omitempty"`
}

// Config drives a supervised fuzz dig loop.
type Config struct {
	CoordURL   string
	Token      string
	WorkerID   string
	MinerAddr  string
	TimeoutMS  int
	HTTPClient *http.Client

	// Priv/PubHex enable hybrid Ed25519 submits (required for production pools).
	Priv   ed25519.PrivateKey
	PubHex string
	Hybrid bool

	// WorkerVersion reported on claim (default: Version / HACKME_WORKER_VERSION).
	WorkerVersion string
	// HuntHarnessExec capability advertised on claim. Empty = dig-only / Hunt-ineligible.
	// Do not default to libfuzzer_oneshot — dig fleets must opt in (workerfuzz sets it).
	HuntHarnessExec string

	// Concurrency is max in-flight claim→run→submit cycles (default 1).
	Concurrency int
	// MinClaimGap is floor sleep between successful claim starts (default 50ms).
	MinClaimGap time.Duration
	LogPrefix   string

	// PohGHSMilli stores milli-GH/s (ghs*1000) for lock-free reads; optional backpressure.
	PohGHSMilli *atomic.Int64
	// CalibGHSMilli is calibrated/peak PoH milli-GH/s for backpressure baseline.
	CalibGHSMilli *atomic.Int64
	// PohGHSUpdatedUnix is unix seconds of the last positive PoH rate sample (optional).
	// When set, ScheduleDig ignores stale rates (no boost / no backpressure from ghosts).
	PohGHSUpdatedUnix *atomic.Int64
	// BackpressureFloorPct pauses fuzz when PoH GH/s < floor% of calib (default 35).
	// 0 disables backpressure pauses; boost still evaluated independently.
	BackpressureFloorPct int
	// DigBoostFloorPct tightens MinClaimGap when PoH GH/s >= this % of calib (default DigBoostFloorPct).
	// Set 0 to use DigBoostFloorPct; set >100 to disable boost while keeping backpressure.
	DigBoostFloorPct int

	// BatchClaim is optional claim_batch size (1–16). 0/1 = single claim API.
	BatchClaim int
	// Prefetch enables double-buffer claim (next lease while current runs). Default from env.
	Prefetch *bool
}

// Stats are best-effort counters for diagnostics.
type Stats struct {
	ClaimsOK   atomic.Int64
	SubmitsOK  atomic.Int64
	Findings   atomic.Int64
	PausedBack atomic.Int64
	DigBoosted atomic.Int64
	Panics     atomic.Int64
}

// Truthy reports common truthy env strings.
func Truthy(v string) bool {
	v = strings.TrimSpace(strings.ToLower(v))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

// HybridFuzzEnabled is true unless HACKME_WORKER_HYBRID_FUZZ is explicitly off.
// Fleet default is ON (inline dig under the same worker_id). Escape hatch: =0|false|no|off.
func HybridFuzzEnabled() bool {
	v := strings.TrimSpace(os.Getenv("HACKME_WORKER_HYBRID_FUZZ"))
	if v == "" {
		return true
	}
	return !Falsy(v)
}

// Falsy is true for common off spellings (0, false, no, off).
func Falsy(v string) bool {
	v = strings.TrimSpace(strings.ToLower(v))
	return v == "0" || v == "false" || v == "no" || v == "off"
}

// HybridFuzzMode returns "inline" (default) or "process".
func HybridFuzzMode() string {
	m := strings.ToLower(strings.TrimSpace(os.Getenv("HACKME_WORKER_HYBRID_FUZZ_MODE")))
	if m == "process" || m == "subprocess" || m == "child" {
		return "process"
	}
	return "inline"
}

// HTTPTimeoutFromEnv mirrors workerfuzz timeout selection.
func HTTPTimeoutFromEnv() time.Duration {
	if v := strings.TrimSpace(os.Getenv("WORKERFUZZ_HTTP_TIMEOUT_SEC")); v != "" {
		if sec, err := strconv.Atoi(v); err == nil && sec > 0 {
			return time.Duration(sec) * time.Second
		}
	}
	if strings.Contains(strings.ToLower(os.Getenv("COORD_URL")), "hackme.tech") {
		return 120 * time.Second
	}
	return 45 * time.Second
}

// LoadHybridKey loads HACKME_MINER_ED25519_SEED_HEX; refuses treasury/dev-fee payout.
// Fallback: HACKME_MINER_SEED_FILE, then desktop node seed (logs/desktop/data/node_ed25519.seed).
func LoadHybridKey() (ed25519.PrivateKey, string, string, bool, error) {
	seedHex := strings.TrimSpace(os.Getenv("HACKME_MINER_ED25519_SEED_HEX"))
	if seedHex == "" {
		if raw, err := loadMinerSeedBytes(); err == nil {
			seedHex = hex.EncodeToString(raw)
		}
	}
	if seedHex == "" {
		return nil, "", "", false, errors.New("HACKME_MINER_ED25519_SEED_HEX required (or HACKME_MINER_SEED_FILE / desktop node seed)")
	}
	seed, err := hex.DecodeString(seedHex)
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, "", "", false, errors.New("invalid HACKME_MINER_ED25519_SEED_HEX")
	}
	priv := ed25519.NewKeyFromSeed(seed)
	pub := priv.Public().(ed25519.PublicKey)
	sum := sha256.Sum256(pub)
	short := "HMC-" + hex.EncodeToString(sum[:])[:16]
	long := "HMC-" + hex.EncodeToString(sum[:])
	addr := short
	// Default stays short so a worker can roll out before the coordinator.
	// HACKME_MINER_ADDRESS_FORM=long presents the full pubkey hash; the coordinator
	// must accept that exact form and must not truncate it back to short.
	if strings.EqualFold(strings.TrimSpace(os.Getenv("HACKME_MINER_ADDRESS_FORM")), "long") {
		addr = long
	}
	if PayoutIsTreasury(short) {
		return nil, "", "", false, fmt.Errorf("payout address %s is treasury/dev-fee — generate a dedicated worker key (minersign -gen-seed)", short)
	}
	return priv, hex.EncodeToString(pub), addr, true, nil
}

func loadMinerSeedBytes() ([]byte, error) {
	candidates := []string{}
	if p := strings.TrimSpace(os.Getenv("HACKME_MINER_SEED_FILE")); p != "" {
		candidates = append(candidates, p)
	}
	candidates = append(candidates,
		filepath.Join("logs", "desktop", "data", "node_ed25519.seed"),
		filepath.Join("data", "node_ed25519.seed"),
	)
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(dir, "..", "logs", "desktop", "data", "node_ed25519.seed"),
			filepath.Join(dir, "..", "data", "node_ed25519.seed"),
		)
	}
	var last error
	for _, p := range candidates {
		b, err := os.ReadFile(p)
		if err != nil {
			last = err
			continue
		}
		b = bytes.TrimSpace(b)
		if len(b) == ed25519.SeedSize {
			return b, nil
		}
		// ASCII hex seed file
		if raw, err := hex.DecodeString(string(b)); err == nil && len(raw) == ed25519.SeedSize {
			return raw, nil
		}
		last = fmt.Errorf("seed file %s: want 32 bytes or 64 hex chars", p)
	}
	if last == nil {
		last = errors.New("miner seed file not found")
	}
	return nil, last
}

// PayoutIsTreasury reports whether addr is the chain treasury/dev-fee sink.
func PayoutIsTreasury(addr string) bool {
	return strings.EqualFold(strings.TrimSpace(addr), chain.DevFeeAddress)
}

// Run loops until ctx is cancelled. Each claim cycle is panic-isolated.
func Run(ctx context.Context, cfg Config, st *Stats) error {
	if st == nil {
		st = &Stats{}
	}
	if cfg.Concurrency < 1 {
		cfg.Concurrency = 1
	}
	if cfg.TimeoutMS <= 0 {
		cfg.TimeoutMS = 500
	}
	if cfg.MinClaimGap <= 0 {
		cfg.MinClaimGap = 50 * time.Millisecond
	}
	// BackpressureFloorPct: 0 disables; negative/unset → default 35 in callers that omit it.
	// Hybrid dig profile passes an explicit floor (often 10).
	if cfg.BackpressureFloorPct < 0 {
		cfg.BackpressureFloorPct = 35
	}
	if cfg.LogPrefix == "" {
		cfg.LogPrefix = "workerfuzz"
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = netutil.HTTPClientPoolOriginDial(HTTPTimeoutFromEnv())
	}
	base := netutil.ResolveClaimCoordinatorURL(cfg.CoordURL)
	if base != strings.TrimRight(strings.TrimSpace(cfg.CoordURL), "/") {
		fmt.Fprintf(os.Stderr, "%s: coordinator %s claim path did not finish; using %s\n", cfg.LogPrefix, strings.TrimRight(strings.TrimSpace(cfg.CoordURL), "/"), base)
	}
	var baseMu sync.Mutex
	claimBase := func() string {
		baseMu.Lock()
		defer baseMu.Unlock()
		return base
	}
	noteClaimErr := func(err error) {
		if err == nil {
			return
		}
		cur := claimBase()
		next := netutil.FallbackAfterClaimError(cur, err)
		if next == cur {
			return
		}
		baseMu.Lock()
		base = next
		baseMu.Unlock()
		_ = os.Setenv("HACKME_POOL_COORDINATOR_URL", next)
		_ = os.Setenv("HACKME_COORDINATOR_URL", next)
		_ = os.Setenv("COORD_URL", next)
		fmt.Fprintf(os.Stderr, "%s: coordinator claim failed on %s; using %s\n", cfg.LogPrefix, cur, next)
	}
	if base == "" || cfg.Token == "" || cfg.WorkerID == "" {
		return errors.New("coord URL, token, and worker_id required")
	}
	if cfg.Hybrid && cfg.Priv == nil {
		return errors.New("hybrid signer required but no key loaded")
	}
	// Hunt harness MaterializeHarness reads these env vars for auth + relative URLs.
	_ = os.Setenv("HACKME_POOL_COORDINATOR_URL", base)
	_ = os.Setenv("HACKME_COORDINATOR_URL", base)
	_ = os.Setenv("COORD_URL", base)
	_ = os.Setenv("HACKME_COORDINATOR_WORKER_TOKEN", cfg.Token)
	_ = os.Setenv("COORD_TOKEN", cfg.Token)
	if cfg.Priv != nil {
		hunt.SetHarnessFetchAuth(cfg.Priv, cfg.PubHex, cfg.MinerAddr)
	} else if priv, pubHex, addr, _, err := LoadHybridKey(); err == nil {
		hunt.SetHarnessFetchAuth(priv, pubHex, addr)
	}

	sem := make(chan struct{}, cfg.Concurrency)
	var pbuf prefetchBuf
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		sched := ScheduleDig(cfg, st)
		if sched.Pause > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(sched.Pause):
			}
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case sem <- struct{}{}:
		}
		go func() {
			defer func() { <-sem }()
			defer func() {
				if r := recover(); r != nil {
					st.Panics.Add(1)
					fmt.Fprintf(os.Stderr, "%s: recovered panic in fuzz cycle: %v\n", cfg.LogPrefix, r)
				}
			}()
			runOne(ctx, cfg, claimBase(), st, &pbuf, noteClaimErr)
		}()
		gap := cfg.MinClaimGap
		if sched.GapScale > 0 && sched.GapScale < 1 && gap > 0 {
			scaled := time.Duration(float64(gap) * sched.GapScale)
			if scaled < time.Millisecond {
				scaled = time.Millisecond
			}
			gap = scaled
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(gap):
		}
	}
}

func runOne(ctx context.Context, cfg Config, base string, st *Stats, pbuf *prefetchBuf, noteClaimErr func(error)) {
	batchN := cfg.BatchClaim
	if batchN <= 0 {
		// Default 2 amortizes claim RTT for Dig; Hunt coverage still processes sequentially.
		batchN = EnvInt("HACKME_WORKER_BATCH_CLAIM", 2)
	}
	if batchN > poolfuzz.MaxBatchClaimSubmit {
		batchN = poolfuzz.MaxBatchClaimSubmit
	}
	var claims []ClaimResp
	if batchN > 1 {
		items, err := ClaimBatch(ctx, cfg.HTTPClient, base, cfg.Token, cfg.WorkerID, cfg.PubHex, cfg.MinerAddr, claimCaps(cfg), batchN, cfg.Priv, cfg.Hybrid)
		if err != nil {
			if noteClaimErr != nil {
				noteClaimErr(err)
			}
			sleep := backoffForErr(err)
			fmt.Fprintf(os.Stderr, "%s: claim_batch: %v (sleep %s)\n", cfg.LogPrefix, err, sleep)
			select {
			case <-ctx.Done():
			case <-time.After(sleep):
			}
			return
		}
		claims = items
	} else if next := pbuf.take(); next != nil {
		claims = []ClaimResp{*next}
	} else {
		cr, err := Claim(ctx, cfg.HTTPClient, base, cfg.Token, cfg.WorkerID, cfg.PubHex, cfg.MinerAddr, claimCaps(cfg), cfg.Priv, cfg.Hybrid)
		if err != nil {
			if noteClaimErr != nil {
				noteClaimErr(err)
			}
			sleep := backoffForErr(err)
			fmt.Fprintf(os.Stderr, "%s: claim: %v (sleep %s)\n", cfg.LogPrefix, err, sleep)
			select {
			case <-ctx.Done():
			case <-time.After(sleep):
			}
			return
		}
		if !cr.OK {
			sleep := backoffForReason(cr.Reason)
			select {
			case <-ctx.Done():
			case <-time.After(sleep):
			}
			return
		}
		claims = []ClaimResp{cr}
	}
	if len(claims) == 0 {
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
		return
	}
	// Hunt shards (esp. coverage 180–300s walls) must not sit idle while another
	// runs — release unstarted extras so Dig can keep default batch=2.
	claims = releaseExtraHuntBatchClaims(ctx, cfg, base, claims)
	if len(claims) == 0 {
		return
	}
	// Prefetch only for single-claim Dig path (batch already amortizes RTT).
	if batchN <= 1 && !IsHuntClaim(claims[0]) {
		startPrefetch(ctx, cfg, base, pbuf)
	}
	for i := range claims {
		processClaim(ctx, cfg, base, st, &claims[i], noteClaimErr)
	}
}

// releaseExtraHuntBatchClaims keeps the first Hunt claim and releases the rest.
// Dig batches are unchanged. Pure helper for tests when releaseFn is injected via
// the default ReleaseLease path.
func releaseExtraHuntBatchClaims(ctx context.Context, cfg Config, base string, claims []ClaimResp) []ClaimResp {
	if len(claims) <= 1 || !IsHuntClaim(claims[0]) {
		return claims
	}
	for i := 1; i < len(claims); i++ {
		cr := claims[i]
		if rerr := ReleaseLease(ctx, cfg.HTTPClient, base, cfg.Token, cfg.WorkerID, cr.CampaignID, cr.ItemID, cfg.PubHex, cfg.MinerAddr, cfg.Priv, cfg.Hybrid); rerr != nil {
			fmt.Fprintf(os.Stderr, "%s: release extra hunt batch lease item=%d: %v\n", cfg.LogPrefix, cr.ItemID, rerr)
		}
	}
	return claims[:1]
}

func processClaim(ctx context.Context, cfg Config, base string, st *Stats, cr *ClaimResp, noteClaimErr func(error)) {
	st.ClaimsOK.Add(1)
	release := func(why string) {
		if rerr := ReleaseLease(ctx, cfg.HTTPClient, base, cfg.Token, cfg.WorkerID, cr.CampaignID, cr.ItemID, cfg.PubHex, cfg.MinerAddr, cfg.Priv, cfg.Hybrid); rerr != nil {
			fmt.Fprintf(os.Stderr, "%s: release lease after %s: %v\n", cfg.LogPrefix, why, rerr)
		}
	}
	if err := ensureCorpusSeeds(ctx, cfg, base, cr); err != nil {
		fmt.Fprintf(os.Stderr, "%s: corpus snapshot: %v\n", cfg.LogPrefix, err)
		release("corpus_snapshot")
		return
	}
	warmDigHarness(ctx, cr.WasmCheckHex)
	var checkRet int32
	var durMS int
	var trap string
	var execDone int
	var edgesTouched int
	var edgesOK bool
	var engineVersion string
	engineRan := false
	if IsHuntClaim(*cr) {
		if err := HuntClaimMissingFields(*cr); err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", cfg.LogPrefix, err)
			release("hunt_missing_fields")
			return
		}
		eng := strings.TrimSpace(cr.HuntEngine)
		if eng == "" {
			eng = strings.TrimSpace(cr.Engine)
		}
		cr.HuntEngine = hunt.ParseHuntEngine(eng)
		if hunt.IsCoverageEngine(cr.HuntEngine) {
			er := RunHuntEngineShard(ctx, ResearchSlotRun{
				CoordURL: base, Token: cfg.Token, WorkerID: cfg.WorkerID,
				MinerAddr: cfg.MinerAddr, HTTPClient: cfg.HTTPClient, Claim: *cr,
				Priv: cfg.Priv, PubHex: cfg.PubHex,
			}, *cr)
			if er.SoftSkip {
				fmt.Fprintf(os.Stderr, "%s: hunt_engine soft_skip=%s execs=%d — releasing\n", cfg.LogPrefix, er.SkipReason, er.Execs)
				release("hunt_engine_soft_skip")
				return
			}
			checkRet, durMS, trap, execDone = er.CheckResult, er.DurationMS, er.Trap, er.ExecDone
			engineVersion = er.EngineVersion
			engineRan = true
			fmt.Fprintf(os.Stderr, "%s: hunt_engine=%s ver=%s corpus=%d crashes=%d wall_ms=%d seeds_in=%d corpus_before=%d corpus_after=%d execs=%d subprocess=%t\n",
				cfg.LogPrefix, er.Engine, er.EngineVersion, er.CorpusDeltas, er.Crashes, er.DurationMS, er.SeedsIn, er.CorpusBefore, er.CorpusAfter, er.Execs, er.Subprocess)
		} else {
			checkRet, durMS, trap, execDone = RunHuntShard(ctx, *cr, cfg.TimeoutMS)
			want := cr.ExecPerUnit
			if want < 1 {
				want = 1
			}
			if execDone < want {
				fmt.Fprintf(os.Stderr, "%s: hunt incomplete shard exec_done=%d want=%d trap=%q — releasing\n",
					cfg.LogPrefix, execDone, want, trap)
				release("hunt_incomplete_shard")
				return
			}
		}
	} else {
		checkRet, durMS, trap, execDone, edgesTouched = RunSegmentCheck(ctx, *cr, cfg.TimeoutMS)
		edgesOK = true
	}
	// Stage D research slot: only for byte Hunt (coverage engine already ran LF/AFL).
	// Does not enable HACKME_POOL_SEED_FROM_RESEARCH (customer Dig isolation).
	rsCfg := ResearchSlotFromEnv()
	if rsCfg.Enabled && !engineRan && (IsHuntClaim(*cr) || rsCfg.AllowDig) {
		rs := MaybeRunResearchSlot(ctx, ResearchSlotRun{
			Config: rsCfg, CoordURL: base, Token: cfg.Token, WorkerID: cfg.WorkerID,
			MinerAddr: cfg.MinerAddr, HTTPClient: cfg.HTTPClient, Claim: *cr,
			Priv: cfg.Priv, PubHex: cfg.PubHex,
		})
		if rs.SkippedReason == "upload" && (rs.Crashes > 0 || rs.CorpusDeltas > 0 || rs.Err != "") {
			// Do not attest CLEAN after a failed crash/corpus upload.
			fmt.Fprintf(os.Stderr, "%s: research_slot upload failed — releasing (%s)\n", cfg.LogPrefix, rs.Err)
			release("research_slot_upload")
			return
		}
		if rs.Ran && (rs.CorpusDeltas > 0 || rs.Crashes > 0) {
			fmt.Fprintf(os.Stderr, "%s: research_slot corpus=%d crashes=%d findings=%d\n",
				cfg.LogPrefix, rs.CorpusDeltas, rs.Crashes, rs.Findings)
		} else if rs.SkippedReason != "" && rs.SkippedReason != "disabled" && rs.SkippedReason != "hunt_only" {
			fmt.Fprintf(os.Stderr, "%s: research_slot skip=%s %s\n", cfg.LogPrefix, rs.SkippedReason, rs.Err)
		}
	}
	nonce := uint64(time.Now().UnixNano())
	if err := Submit(ctx, cfg.HTTPClient, base, cfg.Token, cfg.WorkerID, cfg.MinerAddr, cfg.Priv, cfg.PubHex, cfg.Hybrid, nonce, *cr, checkRet, durMS, trap, execDone, edgesTouched, edgesOK, engineVersion); err != nil {
		fmt.Fprintf(os.Stderr, "%s: submit: %v\n", cfg.LogPrefix, err)
		if noteClaimErr != nil {
			noteClaimErr(err)
		}
		release("submit_reject")
		return
	}
	st.SubmitsOK.Add(1)
	checkSem := fuzzengine.ParseCheckSemantics(map[string]any{"check_semantics": cr.CheckSemantics})
	pass, finding := fuzzengine.EvalCheck(checkSem, checkRet, nil)
	if finding && trap == "" && !IsHuntClaim(*cr) {
		st.Findings.Add(1)
		fmt.Fprintf(os.Stderr, "%s: FINDING campaign=%s input=0x%x semantics=%s\n", cfg.LogPrefix, cr.CampaignID, cr.ActualInput, checkSem)
	} else if pass || IsHuntClaim(*cr) {
		fmt.Fprintf(os.Stderr, "%s: ok campaign=%s input=0x%x\n", cfg.LogPrefix, cr.CampaignID, cr.ActualInput)
	}
}

// warmDigHarness pre-compiles Dig WASM into the process sandbox cache so successive
// shards with the same guard stay warm (default ON; HACKME_WORKER_WARM_HARNESS=0 to disable).
func warmDigHarness(ctx context.Context, wasmHex string) {
	if Falsy(os.Getenv("HACKME_WORKER_WARM_HARNESS")) && strings.TrimSpace(os.Getenv("HACKME_WORKER_WARM_HARNESS")) != "" {
		return
	}
	wasmHex = strings.TrimSpace(wasmHex)
	if wasmHex == "" {
		return
	}
	wasm, err := hex.DecodeString(wasmHex)
	if err != nil || len(wasm) == 0 {
		return
	}
	_ = sandbox.ValidateCheckWasm(ctx, wasm)
}

func backoffForErr(err error) time.Duration {
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "429") || strings.Contains(msg, "banned") || strings.Contains(msg, "no_fuzz_work") ||
		strings.Contains(msg, "rate") || strings.Contains(msg, "too_many") {
		return 30 * time.Second
	}
	// nginx/proxy briefly 502/503/504 while coordinator restarts (SQLite boot).
	if strings.Contains(msg, "502") || strings.Contains(msg, "503") || strings.Contains(msg, "504") ||
		strings.Contains(msg, "bad gateway") || strings.Contains(msg, "gateway timeout") {
		return 5 * time.Second
	}
	return 2 * time.Second
}

// shortHTTPBody keeps claim/submit errors one-line and never dumps nginx HTML into worker logs.
func shortHTTPBody(status int, raw []byte) string {
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return http.StatusText(status)
	}
	low := strings.ToLower(s)
	if strings.Contains(low, "<html") || strings.Contains(low, "<!doctype") || strings.Contains(low, "<head>") {
		title := ""
		if i := strings.Index(low, "<title>"); i >= 0 {
			j := strings.Index(low[i+7:], "</title>")
			if j > 0 {
				title = strings.TrimSpace(s[i+7 : i+7+j])
			}
		}
		if title == "" {
			if strings.Contains(low, "502") {
				title = "Bad Gateway"
			} else if strings.Contains(low, "503") {
				title = "Service Unavailable"
			} else if strings.Contains(low, "504") {
				title = "Gateway Timeout"
			} else {
				title = "HTML error page"
			}
		}
		return title
	}
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	for strings.Contains(s, "  ") {
		s = strings.ReplaceAll(s, "  ", " ")
	}
	if len(s) > 160 {
		return s[:157] + "..."
	}
	return s
}

func backoffForReason(reason string) time.Duration {
	rl := strings.ToLower(reason)
	if strings.Contains(rl, "banned") || strings.Contains(rl, "no_fuzz_work") || strings.Contains(rl, "rate") {
		return 30 * time.Second
	}
	return 2 * time.Second
}

// ClaimCaps are optional claim identity fields for fleet gates.
type ClaimCaps struct {
	WorkerVersion   string
	HuntHarnessExec string
	HuntEngines     string // comma-separated: byte,libfuzzer,aflpp
}

func claimCaps(cfg Config) ClaimCaps {
	ver := strings.TrimSpace(cfg.WorkerVersion)
	if ver == "" {
		ver = strings.TrimSpace(os.Getenv("HACKME_WORKER_VERSION"))
	}
	if ver == "" {
		ver = strings.TrimSpace(Version)
	}
	exec := strings.TrimSpace(cfg.HuntHarnessExec)
	if exec == "" {
		exec = strings.TrimSpace(os.Getenv("HACKME_HUNT_HARNESS_EXEC"))
	}
	engines := strings.TrimSpace(os.Getenv("HACKME_WORKER_HUNT_ENGINES"))
	if engines == "" {
		engines = HuntEnginesClaimCSV()
	}
	return ClaimCaps{WorkerVersion: ver, HuntHarnessExec: exec, HuntEngines: engines}
}

// ClaimBatch leases up to limit items via /api/fuzz/work/claim_batch (1–16).
func ClaimBatch(ctx context.Context, cl *http.Client, base, token, workerID, pubHex, minerAddr string, caps ClaimCaps, limit int, priv ed25519.PrivateKey, hybrid bool) ([]ClaimResp, error) {
	if limit < 1 {
		limit = 1
	}
	if limit > poolfuzz.MaxBatchClaimSubmit {
		limit = poolfuzz.MaxBatchClaimSubmit
	}
	bodyMap := map[string]any{"worker_id": workerID, "limit": limit}
	if pub := strings.TrimSpace(pubHex); pub != "" {
		bodyMap["miner_pubkey"] = pub
		bodyMap["miner_pubkey_ed25519"] = pub
	}
	if addr := strings.TrimSpace(minerAddr); addr != "" {
		bodyMap["miner_address"] = addr
	}
	if v := strings.TrimSpace(caps.WorkerVersion); v != "" {
		bodyMap["worker_version"] = v
	}
	if h := strings.TrimSpace(caps.HuntHarnessExec); h != "" {
		bodyMap["hunt_harness_exec"] = h
	}
	if e := strings.TrimSpace(caps.HuntEngines); e != "" {
		bodyMap["hunt_engines"] = e
	}
	if hybrid && priv != nil {
		nonce := uint64(time.Now().UnixNano())
		bodyMap["claim_nonce"] = nonce
		bodyMap["miner_sig_alg"] = "ed25519"
		bodyMap["miner_sig"] = hex.EncodeToString(ed25519.Sign(priv, worksubmit.CanonicalClaimBytes(workerID, uint64(limit), nonce, "fuzz")))
	}
	body, _ := json.Marshal(bodyMap)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/fuzz/work/claim_batch", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", token)
	res, err := cl.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	b, err := readCorpusSnapshotHTTPBody(res.Body)
	if err != nil {
		return nil, claimHTTPReadError(res.StatusCode, err)
	}
	var wrap struct {
		OK     bool        `json:"ok"`
		Reason string      `json:"reason,omitempty"`
		Items  []ClaimResp `json:"items"`
	}
	_ = json.Unmarshal(b, &wrap)
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("HTTP %d %s", res.StatusCode, shortHTTPBody(res.StatusCode, b))
	}
	if !wrap.OK {
		return nil, fmt.Errorf("%s", strings.TrimSpace(wrap.Reason))
	}
	return wrap.Items, nil
}

// Claim leases one fuzz work item.
func Claim(ctx context.Context, cl *http.Client, base, token, workerID, pubHex, minerAddr string, caps ClaimCaps, priv ed25519.PrivateKey, hybrid bool) (ClaimResp, error) {
	var out ClaimResp
	bodyMap := map[string]any{"worker_id": workerID}
	if pub := strings.TrimSpace(pubHex); pub != "" {
		bodyMap["miner_pubkey"] = pub
		bodyMap["miner_pubkey_ed25519"] = pub
	}
	if addr := strings.TrimSpace(minerAddr); addr != "" {
		bodyMap["miner_address"] = addr
	}
	if v := strings.TrimSpace(caps.WorkerVersion); v != "" {
		bodyMap["worker_version"] = v
	}
	if h := strings.TrimSpace(caps.HuntHarnessExec); h != "" {
		bodyMap["hunt_harness_exec"] = h
	}
	if e := strings.TrimSpace(caps.HuntEngines); e != "" {
		bodyMap["hunt_engines"] = e
	}
	if hybrid && priv != nil {
		nonce := uint64(time.Now().UnixNano())
		bodyMap["claim_nonce"] = nonce
		bodyMap["miner_sig_alg"] = "ed25519"
		bodyMap["miner_sig"] = hex.EncodeToString(ed25519.Sign(priv, worksubmit.CanonicalClaimBytes(workerID, 1, nonce, "fuzz")))
	}
	body, _ := json.Marshal(bodyMap)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/fuzz/work/claim", bytes.NewReader(body))
	if err != nil {
		return out, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", token)
	res, err := cl.Do(req)
	if err != nil {
		return out, err
	}
	defer res.Body.Close()
	b, err := readCorpusSnapshotHTTPBody(res.Body)
	if err != nil {
		return out, claimHTTPReadError(res.StatusCode, err)
	}
	_ = json.Unmarshal(b, &out)
	if res.StatusCode != 200 {
		return out, fmt.Errorf("HTTP %d %s", res.StatusCode, shortHTTPBody(res.StatusCode, b))
	}
	return out, nil
}

func claimHTTPReadError(status int, err error) error {
	if status != http.StatusOK {
		return fmt.Errorf("HTTP %d %s", status, err)
	}
	return err
}

// ReleaseLease returns a leased work item to pending (worker give-up).
// When hybrid is set, signs CanonicalReleaseBytes (AZ lease PoP).
func ReleaseLease(ctx context.Context, cl *http.Client, base, token, workerID, campaignID string, itemID int64, pubHex, minerAddr string, priv ed25519.PrivateKey, hybrid bool) error {
	campaignID = strings.TrimSpace(campaignID)
	workerID = strings.TrimSpace(workerID)
	if campaignID == "" || itemID <= 0 || workerID == "" {
		return errors.New("release lease requires campaign_id, item_id, worker_id")
	}
	bodyMap := map[string]any{
		"worker_id":   workerID,
		"campaign_id": campaignID,
		"item_id":     itemID,
	}
	if pub := strings.TrimSpace(pubHex); pub != "" {
		bodyMap["miner_pubkey"] = pub
		bodyMap["miner_pubkey_ed25519"] = pub
	}
	if addr := strings.TrimSpace(minerAddr); addr != "" {
		bodyMap["miner_address"] = addr
	}
	if hybrid {
		if priv == nil {
			return errors.New("hybrid release requires signer key")
		}
		nonce := uint64(time.Now().UnixNano())
		sig := ed25519.Sign(priv, poolfuzz.CanonicalReleaseBytes(poolfuzz.ReleaseSignPayload{
			WorkerID: workerID, CampaignID: campaignID, ItemID: itemID, ReleaseNonce: nonce,
		}))
		bodyMap["miner_sig"] = hex.EncodeToString(sig)
		bodyMap["miner_sig_alg"] = "ed25519"
		bodyMap["release_nonce"] = nonce
	}
	body, _ := json.Marshal(bodyMap)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/fuzz/work/release", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", token)
	res, err := cl.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d %s", res.StatusCode, shortHTTPBody(res.StatusCode, b))
	}
	return nil
}

// RunCheck executes the leased WASM check in-process (wazero) — single exec fallback.
func RunCheck(ctx context.Context, cr ClaimResp, timeoutMS int) (checkResult int32, durationMS int, trap string) {
	checkResult, durationMS, trap, _, _ = RunSegmentCheck(ctx, cr, timeoutMS)
	return checkResult, durationMS, trap
}

// RunSegmentCheck runs exec_per_unit deterministic execs for one work unit.
func RunSegmentCheck(ctx context.Context, cr ClaimResp, timeoutMS int) (checkResult int32, durationMS int, trap string, execDone int, edgesTouched int) {
	start := time.Now()
	wasm, err := hex.DecodeString(strings.TrimSpace(cr.WasmCheckHex))
	if err != nil || len(wasm) == 0 {
		return 0, 0, "missing wasm", 0, 0
	}
	execPer := cr.ExecPerUnit
	if execPer < 1 {
		execPer = 1
	}
	cfg := map[string]any{
		"input_mode":      strings.TrimSpace(cr.InputMode),
		"depth_tier":      strings.TrimSpace(cr.DepthTier),
		"check_semantics": strings.TrimSpace(cr.CheckSemantics),
		"exec_per_unit":   execPer,
	}
	if cr.MaxInputBytes > 0 {
		cfg["max_input_bytes"] = cr.MaxInputBytes
	}
	if ck := strings.TrimSpace(cr.CoverageKind); ck != "" {
		cfg["coverage_kind"] = ck
	}
	if strings.EqualFold(cr.InputMode, "bytes") {
		cfg["input_mode"] = "bytes"
	}
	if cr.PowerMutCap > 0 {
		cfg["power_mut_cap"] = cr.PowerMutCap
	}
	if cr.HavocDeepV28 {
		cfg["havoc_deep_v28"] = true
	}
	if cr.HavocDeepV210 {
		cfg["havoc_deep_v210"] = true
	}
	if cr.DigGPUMutators {
		cfg["dig_gpu_mutators"] = true
	}
	if cr.CorpusExploreV2 {
		cfg["corpus_explore_v2"] = true
	}
	if len(cr.SeedByteCorpus) > 0 {
		cfg["seed_byte_corpus"] = cr.SeedByteCorpus
	}
	if h := strings.TrimSpace(cr.MutatorDictHex); h != "" {
		cfg["mutator_dict"] = h
	}
	seeds, _ := fuzzengine.CorpusSeedsFromClaimMaps(cr.CorpusSeeds)
	if len(seeds) > 0 {
		cfg["guided_scheduling"] = true
	}
	sem := fuzzengine.ParseCheckSemantics(cfg)
	if fuzzengine.GuidedSchedulingEnabled(cfg) && len(seeds) == 0 {
		// Legacy claim without snapshot — segment verify may diverge; single-exec only.
		if execPer > 1 {
			execPer = 1
		}
		cfg["exec_per_unit"] = execPer
	}
	var sess *sandbox.CheckSession
	if execPer > 1 {
		var openErr error
		sess, openErr = sandbox.OpenCheckSession(ctx, wasm)
		if openErr != nil {
			return 0, int(time.Since(start).Milliseconds()), openErr.Error(), 0, 0
		}
		sess.SetPerCall(time.Duration(timeoutMS) * time.Millisecond)
		defer sess.Close()
	}
	runOne := func(runCtx context.Context, inU uint64, inputB []byte) (int32, string, error, []byte) {
		if sess != nil {
			// The per-exec timeout lives inside the session. Cancelling a
			// child context here would close the shared instance.
			var out sandbox.CheckOutcome
			var execErr error
			switch {
			case len(inputB) > 0:
				out, execErr = sess.OutcomeInput(runCtx, inputB)
			case inU != 0:
				out, execErr = sess.Outcome(runCtx, inU)
			default:
				out, execErr = sess.OutcomeInput(runCtx, InputForCheck(cr))
			}
			if execErr != nil {
				return 0, execErr.Error(), execErr, nil
			}
			return out.CheckI32(), "", nil, out.EdgeBitmap
		}
		cctx, cancel := context.WithTimeout(runCtx, time.Duration(timeoutMS)*time.Millisecond)
		defer cancel()
		if len(inputB) > 0 {
			out, execErr := sandbox.InvokeCheckOutcomeInput(cctx, wasm, inputB)
			if execErr != nil {
				return 0, execErr.Error(), execErr, nil
			}
			return out.CheckI32(), "", nil, out.EdgeBitmap
		}
		if inU != 0 {
			out, execErr := sandbox.InvokeCheckOutcome(cctx, wasm, inU)
			if execErr != nil {
				return 0, execErr.Error(), execErr, nil
			}
			return out.CheckI32(), "", nil, out.EdgeBitmap
		}
		out, execErr := sandbox.InvokeCheckOutcomeInput(cctx, wasm, InputForCheck(cr))
		if execErr != nil {
			return 0, execErr.Error(), execErr, nil
		}
		return out.CheckI32(), "", nil, out.EdgeBitmap
	}
	if execPer <= 1 {
		cctx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMS)*time.Millisecond)
		defer cancel()
		out, execErr := sandbox.InvokeCheckOutcomeInput(cctx, wasm, InputForCheck(cr))
		durationMS = int(time.Since(start).Milliseconds())
		if execErr != nil {
			return 0, durationMS, execErr.Error(), 1, 0
		}
		edges := 0
		if sandbox.BitmapHasSignal(out.EdgeBitmap) {
			edges = 1
		}
		return out.CheckI32(), durationMS, "", 1, edges
	}
	segCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMS*execPer)*time.Millisecond)
	defer cancel()
	seg := fuzzengine.EvalSegment(segCtx, cr.InputN, cfg, seeds, sem, runOne)
	durationMS = int(time.Since(start).Milliseconds())
	return seg.CheckResult, durationMS, seg.Trap, seg.ExecDone, seg.UniqueEdgeSeen
}

// InputForCheck returns bytes for check_bytes / packed check(i64).
func InputForCheck(cr ClaimResp) []byte {
	if h := strings.TrimSpace(cr.InputBytesHex); h != "" {
		if b, err := hex.DecodeString(h); err == nil && len(b) > 0 {
			return b
		}
	}
	return nil
}

// Submit posts a fuzz work result (optional hybrid signature).
func Submit(ctx context.Context, cl *http.Client, base, token, workerID, minerAddress string, priv ed25519.PrivateKey, pubHex string, hybrid bool, nonce uint64, cr ClaimResp, checkResult int32, durationMS int, trap string, segmentExecDone int, edgesTouched int, edgesOK bool, engineVersion string) error {
	payload := map[string]any{
		"worker_id":         workerID,
		"work_id":           cr.WorkID,
		"campaign_id":       cr.CampaignID,
		"item_id":           cr.ItemID,
		"input_n":           cr.InputN,
		"actual_input":      cr.ActualInput,
		"check_result":      checkResult,
		"duration_ms":       durationMS,
		"trap":              trap,
		"submit_nonce":      nonce,
		"segment_exec_done": segmentExecDone,
	}
	if edgesOK {
		payload["edges_touched"] = edgesTouched
	}
	eng := strings.TrimSpace(cr.HuntEngine)
	if eng == "" {
		eng = strings.TrimSpace(cr.Engine)
	}
	if eng != "" {
		payload["hunt_engine"] = eng
		payload["engine"] = eng
	}
	if v := strings.TrimSpace(engineVersion); v != "" {
		payload["engine_version"] = v
	}
	if hybrid {
		if priv == nil {
			return errors.New("hybrid signer required but no key loaded")
		}
		signPayload := poolfuzz.SubmitSignPayload{
			WorkerID: workerID, CampaignID: cr.CampaignID, ItemID: cr.ItemID,
			InputN: cr.InputN, ActualInput: cr.ActualInput, CheckResult: checkResult, SubmitNonce: nonce,
			SegmentExecDone: segmentExecDone,
			DurationMS:      durationMS,
		}
		if edgesOK {
			signPayload.EdgesTouched = edgesTouched
			signPayload.EdgesTouchedOK = true
		}
		if h := strings.TrimSpace(cr.InputBytesHex); h != "" {
			signPayload.InputBytesHex = h
		}
		sig := ed25519.Sign(priv, poolfuzz.CanonicalSubmitBytes(signPayload))
		payload["miner_pubkey"] = pubHex
		payload["miner_sig"] = hex.EncodeToString(sig)
		payload["miner_sig_alg"] = "ed25519"
		payload["miner_address"] = minerAddress
	} else if strings.TrimSpace(minerAddress) != "" {
		payload["miner_address"] = strings.TrimSpace(minerAddress)
	}
	if strings.TrimSpace(cr.InputBytesHex) != "" {
		payload["input_bytes_hex"] = strings.TrimSpace(cr.InputBytesHex)
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/fuzz/work/submit", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", token)
	res, err := cl.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 2<<20))
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusAccepted {
		return fmt.Errorf("HTTP %d %s", res.StatusCode, shortHTTPBody(res.StatusCode, b))
	}
	return nil
}

// EnvInt reads a positive int env or returns fallback.
func EnvInt(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	x, err := strconv.Atoi(v)
	if err != nil || x < 0 {
		return fallback
	}
	return x
}

// EnvDurationMS reads milliseconds from env.
func EnvDurationMS(key string, fallbackMS int) time.Duration {
	ms := EnvInt(key, fallbackMS)
	if ms < 0 {
		ms = fallbackMS
	}
	return time.Duration(ms) * time.Millisecond
}

// EnvHuntHarnessOrLibFuzzer returns HACKME_HUNT_HARNESS_EXEC or libfuzzer_oneshot.
// Used by cmd/workerfuzz (Hunt-capable). Dig-only workers must leave HuntHarnessExec empty.
func EnvHuntHarnessOrLibFuzzer() string {
	if v := strings.TrimSpace(os.Getenv("HACKME_HUNT_HARNESS_EXEC")); v != "" {
		return v
	}
	return poolfuzz.HuntHarnessLibFuzzerOneshot
}
