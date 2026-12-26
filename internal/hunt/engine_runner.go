package hunt

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"hackme/internal/fuzzupstream"
	"time"
)

// EngineShardResult is the outcome of one coverage-guided Hunt lease window.
type EngineShardResult struct {
	Engine        string
	EngineVersion string
	WallSec       int
	CorpusDir     string
	CorpusBefore  int
	CorpusAfter   int
	NewCorpus     int
	CrashFiles    []string
	// CorpusCollectRoots bounds ReadRegularCorpusFileUnder for delta uploads (persist + AFL out).
	CorpusCollectRoots []string
	SkippedReason      string
	Err                string
	Ran                bool
	// Execs is libFuzzer stat::number_of_executed_units for this wall
	// (the fork parent's running sum when -fork>1). Zero means the process
	// did not run inputs. It is logged only and does not change pay.
	Execs int
	// Subprocess is true when the shard drove a stdin harness instead of an
	// in-process LLVMFuzzerTestOneInput binary (much lower exec/s).
	Subprocess bool
	// SeedSource records where a cold-started shard got its first inputs: "repo" when
	// the target has seeds in tasks/sources/fuzz/seeds, "generic" when it fell back to
	// the JSON-shaped starters, empty when the shard inherited a corpus and did not
	// cold start at all. Logged so a campaign that found nothing can be told apart
	// from a campaign that never had a valid input to begin with.
	SeedSource string
	SeedCount  int
}

// EngineShardOpts configures a coverage-guided Hunt shard (lease = wall seconds).
type EngineShardOpts struct {
	RepoRoot string
	TargetID string
	Engine   string
	WallSec  int
	// SeedFiles optional seeds copied into the engine corpus before the run.
	SeedFiles [][]byte
	// DictBytes optional AFL/libFuzzer dictionary written beside the corpus (-dict=).
	DictBytes []byte
	// Published harness (inventory / custom) — used as LF stdin driver / AFL target.
	HarnessHash          string
	HarnessFetchURL      string
	HarnessContentSHA256 string
	ArtifactDB           *sql.DB // coordinator prove path; workers fetch via URL
	PinPath              string
	SourceRel            string
	// RngSeed, PullSeeds, and PublishSeeds are forwarded to the libFuzzer session.
	// AFL ignores them. PublishSeeds shares units grown during the wall.
	RngSeed      uint64
	PullSeeds    func(context.Context) ([][]byte, error)
	PublishSeeds func(context.Context, [][]byte) error
}

// LookPathFn is overridable in tests (defaults to exec.LookPath).
var LookPathFn = exec.LookPath

// RunnerAvailable reports whether the local machine can run the engine.
// Byte and coverage engines (libFuzzer/AFL++) are Linux-only so Windows miners
// soft-skip claim instead of advertising clang-only capability without isolate.
func RunnerAvailable(engine string) (ok bool, reason string) {
	engine = ParseHuntEngine(engine)
	switch engine {
	case EngineByte:
		if runtime.GOOS != "linux" {
			return false, "byte_requires_linux_bwrap"
		}
		if !BubblewrapAvailable() || !BubblewrapWorking() {
			return false, "bwrap_unavailable"
		}
		return true, ""
	case EngineLibFuzzer:
		if runtime.GOOS != "linux" {
			return false, "libfuzzer_requires_linux"
		}
		if _, err := LookPathFn("clang"); err != nil {
			return false, "clang_missing"
		}
		return true, ""
	case EngineAFLPP:
		if runtime.GOOS != "linux" {
			return false, "aflpp_requires_linux"
		}
		if _, err := LookAFLFuzz(); err != nil {
			return false, "afl_missing"
		}
		return true, ""
	default:
		return false, "unknown_engine"
	}
}

// RunEngineShard runs libFuzzer or AFL++ for WallSec and returns corpus growth + crash paths.
// Soft-skips (Ran=false) when the runner is missing — Dig/byte paths are untouched.
func RunEngineShard(ctx context.Context, opts EngineShardOpts) EngineShardResult {
	engine := ParseHuntEngine(opts.Engine)
	wall := opts.WallSec
	if wall <= 0 {
		wall = EngineLeaseSecFromConfig(nil, engine)
	}
	wall = clampEngineLeaseSec(wall)
	out := EngineShardResult{Engine: engine, WallSec: wall}
	if !IsCoverageEngine(engine) {
		out.SkippedReason = "byte_engine"
		return out
	}
	if ok, reason := RunnerAvailable(engine); !ok {
		out.SkippedReason = reason
		return out
	}
	repoRoot := strings.TrimSpace(opts.RepoRoot)
	if repoRoot == "" {
		repoRoot = RepoRoot()
	}
	targetID := strings.TrimSpace(opts.TargetID)
	if targetID == "" {
		out.SkippedReason = "no_target"
		return out
	}

	switch engine {
	case EngineLibFuzzer:
		return runLibFuzzerEngineShard(ctx, repoRoot, targetID, wall, opts)
	case EngineAFLPP:
		return runAFLPPEngineShard(ctx, repoRoot, targetID, wall, opts)
	default:
		out.SkippedReason = "unknown_engine"
		return out
	}
}

// libFuzzerDriverPlan chooses the fuzz loop for one lease.
// inventory: the pin source exports LLVMFuzzerTestOneInput.
// published: the materialized ELF exports LLVMFuzzerRunDriver (not the stdin stub).
// catalog: the repo already has tasks/sources/.../<id>_libfuzzer.c (or oss <id>_fuzzer.c).
// stdin: a published ASAN binary and no in-process source (catalog jsmn).
// Stdin is not comparable to one local in-process libFuzzer process.
func libFuzzerDriverPlan(repoRoot, targetID string, inventoryEntry, publishedIsLibFuzzer bool) (inProcess bool, reason string) {
	if inventoryEntry {
		return true, "inventory"
	}
	if publishedIsLibFuzzer {
		return true, "published"
	}
	if DedicatedLibFuzzerHarness(repoRoot, targetID) != "" {
		return true, "catalog"
	}
	// No hand-written harness, but most catalog targets ship a C stdin driver that can
	// be built in-process. This is the gate that kept the pool on the fork wrapper:
	// only 7 of 68 ids have a dedicated harness, so every other lease ran fork+exec
	// per input — two orders of magnitude slower, and with libFuzzer instrumenting the
	// wrapper instead of the target, so the guided fuzzer had no coverage signal at
	// all. Measured on zlib: 92 -> 17,627 exec/s, 7 -> 263 edges. Coverage is 59 of 68
	// ids: three rust targets ship .rs drivers and six have no driver file, and those
	// keep the wrapper, as does a worker that cannot build (no clang, sources, clone).
	if InprocStdinDriverSupported(catalogStdinDriverPath(repoRoot, targetID)) {
		return true, "catalog"
	}
	return false, "stdin"
}

// catalogTargetsByRoot caches the manifest per repo root. Keying matters: a worker and
// a test binary can both resolve drivers under different roots in one process, and a
// single unkeyed cache would hand the first root's driver names to everyone else.
var catalogTargetsByRoot sync.Map // repoRoot -> map[string]fuzzupstream.Target

// catalogStdinDriverPath resolves a catalog target's driver through the manifest, so
// membership is checked (an on-disk <id>_stdin.c for an id the catalog does not define
// must not plan as "catalog" and then fail inside the build) and rust targets keep
// their .rs extension. Resolution goes through fuzzupstream.DriverSourcePath, the same
// function the build side uses — two copies would be free to disagree.
func catalogStdinDriverPath(repoRoot, targetID string) string {
	id, ok := fuzzupstream.SanitizeCatalogID(targetID)
	if !ok {
		return ""
	}
	if repoRoot == "" {
		repoRoot = RepoRoot()
	}
	byID, _ := catalogTargetsByRoot.Load(repoRoot)
	targets, _ := byID.(map[string]fuzzupstream.Target)
	if targets == nil {
		m, err := fuzzupstream.LoadManifest(repoRoot)
		if err != nil {
			return "" // no manifest, no catalog target: the wrapper stays
		}
		targets = make(map[string]fuzzupstream.Target, len(m.Targets))
		for _, t := range m.Targets {
			targets[t.ID] = t
		}
		catalogTargetsByRoot.Store(repoRoot, targets)
	}
	t, found := targets[id]
	if !found {
		return ""
	}
	return fuzzupstream.DriverSourcePath(repoRoot, t)
}

// catalogInProcessBinUsable is true when BuildLibFuzzerImport returned a
// target libFuzzer binary. The generic stdin stub exports LLVMFuzzerRunDriver
// too; it must not be selected as the in-process target.
func catalogInProcessBinUsable(bin, stdin string, err error) bool {
	if err != nil || strings.TrimSpace(bin) == "" || strings.TrimSpace(stdin) != "" {
		return false
	}
	// Regular dedicated binary only. A symlink used to pass the stub check
	// (the read fails closed, and the negation then treated it as in-process).
	return cachedDedicatedLibFuzzerBin(bin)
}

func runLibFuzzerEngineShard(ctx context.Context, repoRoot, targetID string, wall int, opts EngineShardOpts) EngineShardResult {
	out := EngineShardResult{Engine: EngineLibFuzzer, EngineVersion: LibFuzzerVersionHint(), WallSec: wall}
	corpusDir := PersistentLibFuzzerCorpusDir(repoRoot, targetID)
	if err := os.MkdirAll(corpusDir, 0o755); err != nil {
		out.Err = err.Error()
		out.SkippedReason = "corpus_dir"
		return out
	}
	out.CorpusDir = corpusDir
	out.CorpusCollectRoots = []string{corpusDir}
	before, _ := countCorpusFilesUnder(corpusDir, corpusDir)
	out.CorpusBefore = before
	// Content-addressed names so a later shard does not depend on slice index, and
	// so seed_byte_corpus actually occupies files libFuzzer will load (corpus=0
	// when the claim seeds never landed and only "{}" boot starters remained).
	seeded, seedErr := InstallEngineSeedFiles(corpusDir, opts.SeedFiles)
	if seedErr != nil && out.Err == "" {
		out.Err = seedErr.Error()
	}
	if len(opts.SeedFiles) > 0 && seeded == 0 && out.Err == "" {
		out.Err = "hunt: claim seeds produced no corpus files"
	}
	// Defense: empty claim seeds → pull L2 pack cache / tiny boots so TLV targets are not
	// stuck with only "{}" starters on miners that never saw seed_byte_corpus.
	if seeded == 0 {
		recoverStarvedCorpus(repoRoot, targetID, corpusDir)
		if n, _ := countCorpusFilesUnder(corpusDir, corpusDir); n == 0 {
			_ = seedPersistentCorpus(repoRoot, targetID, corpusDir)
		}
	}
	// Refresh the catalog clone before a cached binary is trusted. A cache hit
	// used to skip git fetch, so a months-old checkout kept getting fuzzed.
	if strings.TrimSpace(opts.PinPath) == "" {
		if manifest, merr := fuzzupstream.LoadManifest(repoRoot); merr == nil {
			if target, terr := manifest.TargetByID(targetID); terr == nil {
				if _, cerr := fuzzupstream.EnsureClone(ctx, repoRoot, target); cerr != nil {
					out.Err = cerr.Error()
					out.SkippedReason = "clone_refresh"
					return out
				}
			}
		}
	}
	sess := LibFuzzerSessionOpts{
		RepoRoot:        repoRoot,
		TargetID:        targetID,
		WallSec:         wall,
		Persist:         true,
		DictBytes:       opts.DictBytes,
		SkipGenericBoot: len(opts.SeedFiles) > 0,
		RngSeed:         opts.RngSeed,
		PullSeeds:       opts.PullSeeds,
		PublishSeeds:    opts.PublishSeeds,
	}
	// Time spent waiting on a cold in-process build. The lease floor below
	// counts it, and the fuzzer's own -max_total_time is shortened by the
	// same amount so the shard still ends with the claim.
	var buildWait time.Duration
	// Inventory with in-process LLVMFuzzerTestOneInput (e.g. heavywire fuzz_parse.c).
	if pin := strings.TrimSpace(opts.PinPath); pin != "" {
		if src := strings.TrimSpace(opts.SourceRel); src != "" && InventorySourceHasLibFuzzerEntry(pin, src) {
			lfBin, lerr := BuildInventoryInProcessLibFuzzer(ctx, repoRoot, &RepoPinResult{Path: pin, CommitSHA: "engine-shard"}, src)
			if lerr == nil {
				sess.FuzzerBin = lfBin
				out.Subprocess = false
			}
		}
	}
	// Published harness is still materialized so the content-sha bind fails closed.
	// A stdin ELF is not the fuzz loop when this repo already has LLVMFuzzerTestOneInput
	// for the catalog id: that driver fork/execs every unit (~tens of exec/s) and
	// -fork=2 only doubles the storm. The dedicated binary is in-process (~10^4 exec/s).
	// Build failure falls back to the published stdin driver. jsmn has no dedicated
	// source and stays on that driver.
	if sess.FuzzerBin == "" {
		if hash := strings.TrimSpace(opts.HarnessHash); hash != "" {
			stdinPath, merr := MaterializeHarness(ctx, repoRoot, hash, opts.HarnessFetchURL, opts.HarnessContentSHA256, opts.ArtifactDB)
			if merr != nil {
				out.Err = merr.Error()
				out.SkippedReason = "harness"
				return out
			}
			_, reason := libFuzzerDriverPlan(repoRoot, targetID, false, PublishedHarnessIsLibFuzzer(stdinPath))
			switch reason {
			case "published":
				sess.FuzzerBin = stdinPath
				out.Subprocess = false
			case "catalog":
				// BuildLibFuzzerImport reuses .cache/hunt-lf-import/<id>-libfuzzer-asan.
				// Claim seeds were written above and stay first; this does not reorder them.
				// Clang runs only on a cache miss, on the worker, never on the coordinator.
				if DedicatedLibFuzzerHarness(repoRoot, targetID) != "" {
					bin, stdin, berr := BuildLibFuzzerImport(ctx, repoRoot, targetID)
					if catalogInProcessBinUsable(bin, stdin, berr) {
						sess.FuzzerBin = bin
						out.Subprocess = false
					} else {
						sess.StdinBin = stdinPath
						out.Subprocess = true
					}
					break
				}
				// No hand-written harness. The stdin wrapper is ~140 exec/s and cov 11
				// on jsmn; the in-process build of the same driver is ~18k exec/s
				// and cov 144 (45s, same three seeds, nice 15, one core already
				// busy). Clang with the clone already on disk was 0.48s (jsmn),
				// 0.88s (cwalk) and 43.6s (pcre2). Wait for that build, then fuzz
				// in-process for the rest of this wall. A missing clone can be a
				// git fetch, so that case still fuzzes the wrapper immediately
				// and builds off to the side. A clang that misses the cap does too.
				if bin, ready := CachedInprocLibFuzzerBin(repoRoot, targetID); ready {
					sess.FuzzerBin = bin
					out.Subprocess = false
				} else if waited, bin, ok := waitForCatalogInproc(ctx, repoRoot, targetID, wall); ok {
					buildWait = waited
					remain := wallAfterWait(wall, waited)
					sess.FuzzerBin = bin
					sess.RunSec = remain
					out.WallSec = remain
					out.Subprocess = false
				} else {
					buildWait = waited
					if waited > 0 {
						remain := wallAfterWait(wall, waited)
						sess.RunSec = remain
						out.WallSec = remain
					}
					sess.StdinBin = stdinPath
					out.Subprocess = true
				}
			default:
				sess.StdinBin = stdinPath
				out.Subprocess = true
			}
		}
	}
	started := time.Now()
	n, err := RunLibFuzzerSession(ctx, sess)
	_ = n
	// Stats are written even when the session returns an error after the wall.
	// A missing file stays 0 so a shard that never executed is visible.
	out.Execs = readLibFuzzerSessionExecs(corpusDir)
	elapsed := time.Since(started) + buildWait
	after, _ := countCorpusFilesUnder(corpusDir, corpusDir)
	out.CorpusAfter = after
	if after > before {
		out.NewCorpus = after - before
	}
	// LF crashes live under corpusDir/.hunt-run (session Dir bind); never parent tree.
	runRoot := filepath.Join(corpusDir, ".hunt-run")
	out.CrashFiles = collectCrashArtifacts(corpusDir, runRoot, 16)
	if err != nil {
		out.Err = err.Error()
	}
	// Soft-skip only on preflight (no clang/build/target/harness) — never after a wall was spent.
	// Empty corpus after LF ran → CLEAN floor submit + re-seed boot starters (avoid lease churn).
	if after == 0 && len(opts.SeedFiles) == 0 {
		_ = seedPersistentCorpus(repoRoot, targetID, corpusDir)
		if after2, _ := countCorpusFilesUnder(corpusDir, corpusDir); after2 > after {
			out.CorpusAfter = after2
		}
	}
	if err != nil && isLibFuzzerPreflightErr(err) {
		// Preflight regardless of claim-seed corpus files (avoid 1ms CLEAN).
		out.SkippedReason = "lf_session"
		out.Ran = false
		return out
	}
	// Must spend most of the lease wall — claim seeds alone must not unlock CLEAN.
	minWall := time.Duration(wall) * time.Second * 3 / 4
	// Match coordinator checkHuntEngineWallFloor: floor is a full MinEngineLeaseSec,
	// not 75% of that minimum (workers were accepting ~11s walls the hub rejects).
	if minWall < time.Duration(MinEngineLeaseSec)*time.Second {
		minWall = time.Duration(MinEngineLeaseSec) * time.Second
	}
	if elapsed < minWall && len(out.CrashFiles) == 0 {
		out.SkippedReason = "lf_wall_short"
		if out.Err == "" {
			out.Err = fmt.Sprintf("elapsed_ms=%d want>=%d", elapsed.Milliseconds(), minWall.Milliseconds())
		} else {
			out.Err = fmt.Sprintf("%s; elapsed_ms=%d want>=%d", out.Err, elapsed.Milliseconds(), minWall.Milliseconds())
		}
		out.Ran = false
		return out
	}
	out.Ran = true
	return out
}

// InstallEngineSeedFiles writes claim/pack seeds into a libFuzzer corpus directory.
// Names are content-addressed so index order cannot drop a seed on a later shard,
// and countCorpusFiles sees them (dotfiles and empty files do not count).
func InstallEngineSeedFiles(corpusDir string, seeds [][]byte) (int, error) {
	if strings.TrimSpace(corpusDir) == "" {
		return 0, fmt.Errorf("hunt: empty corpus dir")
	}
	if err := os.MkdirAll(corpusDir, 0o755); err != nil {
		return 0, err
	}
	seen := map[string]struct{}{}
	n := 0
	for _, b := range seeds {
		if len(b) == 0 || len(b) > 65536 {
			continue
		}
		sum := sha256.Sum256(b)
		key := hex.EncodeToString(sum[:])
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		name := "claim-seed-" + hex.EncodeToString(sum[:8]) + ".bin"
		if err := writeFileBeneath(corpusDir, filepath.Join(corpusDir, name), b, 0o600); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

func isLibFuzzerPreflightErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	// Import/empty-corpus after a session is NOT preflight (wall was spent).
	if strings.Contains(msg, "no corpus files") || strings.Contains(msg, "corpus still empty") {
		return false
	}
	for _, needle := range []string{
		"clang required",
		"invalid target",
		"unknown target",
		"libfuzzer import",
		"missing subprocess harness",
		"clang subprocess libfuzzer",
		"build target",
		"manifest",
		"bwrap required", // STRICT default — no bare Hunt; miners without bwrap soft-skip
		"harness artifact",
		"hunt artifact",
		"no coverage harness",
		"inventory harness",
		"lf_wall_short",
		"afl_wall_short",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

func runAFLPPEngineShard(ctx context.Context, repoRoot, targetID string, wall int, opts EngineShardOpts) EngineShardResult {
	out := EngineShardResult{Engine: EngineAFLPP, WallSec: wall}
	afl, err := LookAFLFuzz()
	if err != nil {
		// No afl-fuzz on PATH — honor Deep lease via libFuzzer instead of soft_skip storm.
		lf := runLibFuzzerEngineShard(ctx, repoRoot, targetID, wall, opts)
		lf.Err = joinEngineErr("afl_missing→libfuzzer", err.Error(), lf.Err)
		return lf
	}
	out.EngineVersion = AFLFuzzVersion(afl)

	// Prefer afl-cc instrumented harness. Published LF/ASAN binaries are not AFL-ready —
	// running them under afl-fuzz exits in <1s (wall_short storm on hunt_standard).
	harness, instrumented, err := resolveAFLStdinHarness(ctx, repoRoot, targetID, opts)
	if err != nil {
		lf := runLibFuzzerEngineShard(ctx, repoRoot, targetID, wall, opts)
		lf.Err = joinEngineErr("afl_harness→libfuzzer", err.Error(), lf.Err)
		return lf
	}
	if !instrumented {
		lf := runLibFuzzerEngineShard(ctx, repoRoot, targetID, wall, opts)
		if lf.Err == "" {
			lf.Err = "afl_uninstrumented→libfuzzer"
		} else {
			lf.Err = "afl_uninstrumented→libfuzzer; " + lf.Err
		}
		return lf
	}
	seeds := opts.SeedFiles

	work := filepath.Join(repoRoot, ".cache", "hunt-afl", catalogTargetSegment(targetID))
	inDir := filepath.Join(work, "in")
	outDir := filepath.Join(work, "out")
	_ = os.MkdirAll(work, 0o755)
	_ = mkdirAllBeneath(work, inDir, 0o755)
	_ = os.RemoveAll(outDir) // RemoveAll unlinks symlinks, never follows them
	_ = mkdirAllBeneath(work, outDir, 0o755)

	// Seed from persistent LF corpus + claim seeds.
	persist := PersistentLibFuzzerCorpusDir(repoRoot, targetID)
	// Newest-first warmup so rare/late units are not starved by lexical a*/claim-* bias.
	copyCorpusFilesNewest(persist, persist, inDir, 64)
	for i, b := range seeds {
		if len(b) == 0 || len(b) > 65536 {
			continue
		}
		_ = writeFileBeneath(work, filepath.Join(inDir, fmt.Sprintf("claim-%d.bin", i)), b, 0o600)
	}
	// Claim seeds and the persistent corpus do not replace the target's own
	// valid inputs. Those stay in the run even when the fleet already has units.
	written := writeRepoSeedsInto(work, inDir, repoRoot, targetID)
	if n, _ := countCorpusFilesUnder(work, inDir); n == written && written > 0 {
		out.SeedSource = "repo"
		out.SeedCount = written
	} else if n == 0 {
		out.SeedSource = "generic"
		_ = writeFileBeneath(work, filepath.Join(inDir, "seed1.json"), []byte("{}"), 0o600)
		_ = writeFileBeneath(work, filepath.Join(inDir, "seed2.bin"), []byte{0x00}, 0o600)
		out.SeedCount = 2
	}
	beforePersist, _ := countCorpusFilesUnder(persist, persist)
	out.CorpusBefore = beforePersist
	out.CorpusDir = persist
	out.CorpusCollectRoots = []string{persist, outDir}

	env := append(os.Environ(),
		"AFL_SKIP_CPUFREQ=1",
		"AFL_I_DONT_CARE_ABOUT_MISSING_CRASHES=1",
		"ASAN_OPTIONS="+LibFuzzerASANOptions,
		"UBSAN_OPTIONS=halt_on_error=1",
	)
	args := []string{"-i", inDir, "-o", outDir, "-V", fmt.Sprint(wall)}
	if len(opts.DictBytes) > 0 {
		dictPath := filepath.Join(work, "afl.dict")
		if err := writeFileBeneath(work, dictPath, opts.DictBytes, 0o600); err == nil {
			args = append(args, "-x", dictPath)
		}
	}
	args = append(args, "--", harness)
	started := time.Now()
	harnessDir := filepath.Dir(harness)
	extraBind := []string{work, inDir, outDir}
	if persist != "" {
		extraBind = append(extraBind, persist)
	}
	runErr := RunIsolated(ctx, IsolateOpts{
		Bin:  afl,
		Args: args,
		Env:  env,
		Dir:  work,
		Wall: time.Duration(wall+30) * time.Second,
		// ASAN targets need huge virtual address space; RLIMIT_AS≈2GiB kills them.
		RSSLimitMB: 0,
		// Match showmap/LF: RO-bind harness dir so STRICT cage can exec the target.
		ExtraBind:   extraBind,
		ExtraRoBind: []string{harnessDir},
	})
	elapsed := time.Since(started)
	if runErr != nil {
		out.Err = runErr.Error()
	}

	// Import queue into persistent corpus only — crash artifacts stay separate
	// (uploaded as crash bytes, never mixed into seed corpus).
	imported := 0
	for _, d := range []string{
		filepath.Join(outDir, "default", "queue"),
		filepath.Join(outDir, "queue"),
	} {
		// Newest-first so late coverage units are not truncated by lexical id order.
		imported += copyCorpusFilesNewest(outDir, d, persist, 256)

	}
	for _, d := range []string{
		filepath.Join(outDir, "default", "crashes"),
		filepath.Join(outDir, "crashes"),
		filepath.Join(outDir, "default", "hangs"),
		filepath.Join(outDir, "hangs"),
	} {
		out.CrashFiles = append(out.CrashFiles, listFiles(outDir, d, 16)...)
	}
	if len(out.CrashFiles) > 32 {
		out.CrashFiles = out.CrashFiles[:32]
	}
	_ = pruneCorpusDirUnder(persist, persist, defaultMaxPersistentCorpus)
	afterPersist, _ := countCorpusFilesUnder(persist, persist)
	out.CorpusAfter = afterPersist
	out.Execs = readAFLExecs(outDir)
	if afterPersist > beforePersist {
		out.NewCorpus = afterPersist - beforePersist
	} else {
		out.NewCorpus = imported
	}
	// AFL++ often exits non-zero even on a successful -V timer; only trust Ran when
	// the lease wall was mostly spent, or we have crashes / real queue imports.
	// Early "exit status 1" with empty queue must soft_skip — Deep was lying Ran=true.
	minWall := time.Duration(wall) * time.Second * 3 / 4
	if minWall < time.Duration(MinEngineLeaseSec)*time.Second {
		minWall = time.Duration(MinEngineLeaseSec) * time.Second
	}
	produced := len(out.CrashFiles) > 0 || imported > 0 || out.NewCorpus > 0
	if elapsed < minWall && !produced {
		// AFL died early (often non-instrumented / bad argv) — spend remaining wall on LF.
		remain := wall - int(elapsed.Seconds())
		if remain < MinEngineLeaseSec {
			remain = MinEngineLeaseSec
		}
		lf := runLibFuzzerEngineShard(ctx, repoRoot, targetID, remain, opts)
		msg := fmt.Sprintf("afl_wall_short→libfuzzer elapsed_ms=%d want>=%d", elapsed.Milliseconds(), minWall.Milliseconds())
		if out.Err != "" {
			msg = out.Err + "; " + msg
		}
		lf.Err = joinEngineErr(msg, "", lf.Err)
		return lf
	}
	out.Ran = true
	return out
}

func joinEngineErr(prefix, mid, suffix string) string {
	parts := make([]string, 0, 3)
	for _, p := range []string{prefix, mid, suffix} {
		p = strings.TrimSpace(p)
		if p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, "; ")
}

// resolveAFLStdinHarness returns an AFL-ready harness path and whether it is afl-cc instrumented.
// instrumented=false means caller should prefer libFuzzer (published LF/ASAN bins abort under afl-fuzz).
func resolveAFLStdinHarness(ctx context.Context, repoRoot, targetID string, opts EngineShardOpts) (string, bool, error) {
	covOpts := CoverageHarnessOpts{
		HarnessHash:          opts.HarnessHash,
		HarnessFetchURL:      opts.HarnessFetchURL,
		HarnessContentSHA256: opts.HarnessContentSHA256,
		ArtifactDB:           opts.ArtifactDB,
		PinPath:              opts.PinPath,
		SourceRel:            opts.SourceRel,
		TemplateAccept:       true,
	}
	// Prefer afl-cc + ASAN instrumented harness (real AFL edges).
	if path, instrumented, err := ResolveCoverageHarness(ctx, repoRoot, targetID, covOpts); err == nil && path != "" {
		if instrumented {
			return path, true, nil
		}
		if aflPath, aerr := BuildAFLInstrumentedHarness(ctx, repoRoot, targetID); aerr == nil && aflPath != "" {
			return aflPath, true, nil
		}
		// Published / ASAN-only — not safe under afl-fuzz.
		return path, false, nil
	}
	if aflPath, aerr := BuildAFLInstrumentedHarness(ctx, repoRoot, targetID); aerr == nil && aflPath != "" {
		return aflPath, true, nil
	}
	_, stdinBin, err := BuildLibFuzzerImport(ctx, repoRoot, targetID)
	if err != nil {
		return "", false, err
	}
	if stdinBin != "" {
		return stdinBin, false, nil
	}
	return "", false, fmt.Errorf("hunt: no AFL stdin harness for %s", targetID)
}

func copyCorpusFiles(srcRoot, src, dst string, max int) int {
	return copyCorpusFilesOrdered(srcRoot, src, dst, max, false)
}

// copyCorpusFilesNewest prefers recently written corpus units (AFL -i warmup).
func copyCorpusFilesNewest(srcRoot, src, dst string, max int) int {
	return copyCorpusFilesOrdered(srcRoot, src, dst, max, true)
}

// rejectSymlinkDir is true when path is missing, a symlink, or not a real directory.
// os.ReadDir follows directory symlinks — callers must Lstat first (exfil defense).
func rejectSymlinkDir(dir string) bool {
	st, err := os.Lstat(dir)
	return err != nil || st.Mode()&os.ModeSymlink != 0 || !st.IsDir()
}

func copyCorpusFilesOrdered(srcRoot, src, dst string, max int, newestFirst bool) int {
	if max < 1 {
		max = 32
	}
	if srcRoot != "" && !corpusPathConfined(srcRoot, src) {
		return 0
	}
	if rejectSymlinkDir(src) {
		return 0
	}
	ents, err := os.ReadDir(src)
	if err != nil {
		return 0
	}
	type cand struct {
		name string
		mod  int64
	}
	cands := make([]cand, 0, len(ents))
	for _, e := range ents {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		srcPath := filepath.Join(src, e.Name())
		// CORPUS-SYMLINK (Hunt): Lstat — never follow harness-planted symlinks
		// into host secrets (.env.vps) via e.Info()/ReadFile.
		info, ok := isRegularCorpusFileUnder(srcRoot, srcPath)
		if !ok || info.Size() <= 0 || info.Size() > 1<<20 {
			continue
		}
		cands = append(cands, cand{name: e.Name(), mod: info.ModTime().UnixNano()})
	}
	if newestFirst {
		sort.Slice(cands, func(i, j int) bool {
			if cands[i].mod == cands[j].mod {
				return cands[i].name < cands[j].name
			}
			return cands[i].mod > cands[j].mod
		})
	} else {
		// Stable lexical order so max-N imports are reproducible across warmups.
		sort.Slice(cands, func(i, j int) bool { return cands[i].name < cands[j].name })
	}
	_ = os.MkdirAll(dst, 0o755)
	n := 0
	for _, c := range cands {
		if n >= max {
			break
		}
		srcPath := filepath.Join(src, c.name)
		name := c.name
		if strings.HasPrefix(filepath.Base(src), "crash") || strings.Contains(src, "crashes") {
			name = "afl-crash-" + name
		} else if !strings.HasPrefix(name, "afl-") {
			name = "afl-" + name
		}
		dest := filepath.Join(dst, name)
		if _, err := os.Lstat(dest); err == nil {
			continue
		}
		if placeCorpusFile(srcRoot, srcPath, dest) {
			n++
		}
	}
	return n
}

// placeCorpusFile hardlinks a regular corpus input when the inode is unchanged,
// otherwise copies bytes from the O_NOFOLLOW fd. link(2) can attach a symlink
// swapped in after the open; that dest is discarded and the original fd is copied.
func placeCorpusFile(srcRoot, srcPath, dest string) bool {
	if srcRoot != "" && !corpusPathConfined(srcRoot, srcPath) {
		return false
	}
	f, err := os.OpenFile(srcPath, os.O_RDONLY|oNoFollow, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 1<<20 {
		return false
	}
	if err := os.Link(srcPath, dest); err == nil {
		dstInfo, lerr := os.Lstat(dest)
		// SameFile checks device+inode. A swapped symlink (or a different
		// regular file) does not match the fd we opened with O_NOFOLLOW.
		if lerr == nil && dstInfo.Mode().IsRegular() && os.SameFile(info, dstInfo) {
			_ = os.Chmod(dest, 0o600)
			return true
		}
		_ = os.Remove(dest)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return false
	}
	b, err := io.ReadAll(io.LimitReader(f, info.Size()))
	if err != nil || int64(len(b)) != info.Size() || len(b) == 0 {
		return false
	}
	return writeFileBeneath(filepath.Dir(dest), dest, b, 0o600) == nil
}

func listFiles(root, dir string, max int) []string {
	if root != "" && !corpusPathConfined(root, dir) {
		return nil
	}
	if rejectSymlinkDir(dir) {
		return nil
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		if len(out) >= max {
			break
		}
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") || e.Name() == "README.txt" {
			continue
		}
		p := filepath.Join(dir, e.Name())
		// Defense-in-depth: skip symlinks (consumers also ReadRegularCorpusFile).
		if _, ok := isRegularCorpusFileUnder(root, p); !ok {
			continue
		}
		out = append(out, p)
	}
	return out
}

// readAFLExecs reads execs_done from the AFL++ stats file. The local Hunt
// report used to show iterations 0 after a full AFL wall because the shard
// never copied that counter.
func readAFLExecs(outDir string) int {
	for _, rel := range []string{filepath.Join("default", "fuzzer_stats"), "fuzzer_stats"} {
		b, err := os.ReadFile(filepath.Join(outDir, rel))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "execs_done") {
				continue
			}
			_, val, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			n := 0
			fmt.Sscanf(strings.TrimSpace(val), "%d", &n)
			if n > 0 {
				return n
			}
		}
	}
	return 0
}

func collectCrashArtifacts(root, dir string, max int) []string {
	if rejectSymlinkDir(dir) {
		return nil
	}
	var out []string
	for _, sub := range []string{"crashes", "hangs", "crash", "artifacts"} {
		subDir := filepath.Join(dir, sub)
		if rejectSymlinkDir(subDir) {
			continue
		}
		out = append(out, listFiles(root, subDir, max)...)
		if len(out) >= max {
			return out[:max]
		}
	}
	return out
}

// crashResetDeletes reports whether a crash artifact may be removed before the
// next wall. An uploaded artifact is cleared so a later CLEAN shard cannot
// re-harvest it. A file that never made the delta stays for the uploader.
// The upload cap is unchanged.
func crashResetDeletes(uploaded bool) bool {
	return uploaded
}

const uploadedCrashMarkerMaxBytes = 1 << 20

func uploadedCrashMarkerPath(corpusDir string) string {
	corpusDir = strings.TrimSpace(corpusDir)
	if corpusDir == "" {
		return ""
	}
	// The harness has the corpus RW. A receipt inside that bind can be forged,
	// so the marker lives beside the corpus, outside the isolate bind.
	return filepath.Join(filepath.Dir(corpusDir), "."+filepath.Base(corpusDir)+"-uploaded-crash-hashes")
}

func validCrashHash(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f':
		default:
			return false
		}
	}
	return true
}

// UploadedCrashHashes is the set of crash contents that already made a delta.
// A missing marker is empty. An unreadable marker is also empty for readers
// that only decide what to show; writers refuse to replace it.
func UploadedCrashHashes(corpusDir string) map[string]struct{} {
	out, err := loadUploadedCrashHashes(corpusDir)
	if err != nil {
		return map[string]struct{}{}
	}
	return out
}

func legacyUploadedCrashMarkerPath(corpusDir string) string {
	corpusDir = strings.TrimSpace(corpusDir)
	if corpusDir == "" {
		return ""
	}
	return filepath.Join(corpusDir, ".hunt-run", "uploaded-crash-hashes")
}

// discardLegacyUploadedCrashHashes drops the in-corpus receipt without copying
// it. The harness can write that file, so its hashes are not upload proof.
// Leftover crash artifacts are sent again; the coordinator already dedupes.
func discardLegacyUploadedCrashHashes(corpusDir string) error {
	legacy := legacyUploadedCrashMarkerPath(corpusDir)
	if legacy == "" {
		return nil
	}
	st, err := os.Lstat(legacy)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 || st.Mode().IsRegular() {
		return os.Remove(legacy)
	}
	return nil
}

func loadUploadedCrashHashes(corpusDir string) (map[string]struct{}, error) {
	out := map[string]struct{}{}
	path := uploadedCrashMarkerPath(corpusDir)
	if path == "" {
		return out, nil
	}
	if err := discardLegacyUploadedCrashHashes(corpusDir); err != nil {
		return nil, err
	}
	st, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("hunt: uploaded crash marker is not a regular file")
	}
	// reset writes a zero-byte marker after the last uploaded crash is cleared.
	// ReadRegularCorpusFile rejects empty files, so treat that as an empty set.
	if st.Size() == 0 {
		return out, nil
	}
	// An oversized receipt cannot be read back. Treat it as empty so the next
	// session still starts; the following save rewrites a capped file.
	if st.Size() > uploadedCrashMarkerMaxBytes {
		return out, nil
	}
	b, err := ReadRegularCorpusFile(path, uploadedCrashMarkerMaxBytes)
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if validCrashHash(line) {
			out[line] = struct{}{}
		}
	}
	return out, nil
}

// NoteUploadedCrashBytes records crash contents that a delta actually sent.
// The next session wipe deletes those files and leaves the rest.
func NoteUploadedCrashBytes(corpusDir string, crashes [][]byte) error {
	if strings.TrimSpace(corpusDir) == "" || len(crashes) == 0 {
		return nil
	}
	uploaded, err := loadUploadedCrashHashes(corpusDir)
	if err != nil {
		return err
	}
	for _, b := range crashes {
		if len(b) == 0 {
			continue
		}
		sum := sha256.Sum256(b)
		uploaded[hex.EncodeToString(sum[:])] = struct{}{}
	}
	return saveUploadedCrashHashes(corpusDir, uploaded)
}

func saveUploadedCrashHashes(corpusDir string, uploaded map[string]struct{}) error {
	path := uploadedCrashMarkerPath(corpusDir)
	if path == "" {
		return fmt.Errorf("hunt: uploaded crash marker path empty")
	}
	parent := filepath.Dir(path)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	lines := make([]string, 0, len(uploaded))
	for h := range uploaded {
		if validCrashHash(h) {
			lines = append(lines, h)
		}
	}
	sort.Strings(lines)
	// Keep the receipt inside the reader limit. A dropped hash is uploaded again.
	for len(lines) > 0 {
		body := strings.Join(lines, "\n") + "\n"
		if len(body) <= uploadedCrashMarkerMaxBytes {
			return writeFileBeneath(parent, path, []byte(body), 0o600)
		}
		lines = lines[:len(lines)-1]
	}
	return writeFileBeneath(parent, path, nil, 0o600)
}

// resetHuntSessionCrashDir drops crash artifacts that already made a delta.
// Files that never uploaded stay, so the 8-file upload cap cannot erase the
// rest before the next lease. A symlink crash dir is unlinked, not followed.
// The directory is recreated beneath root (mkdirAllBeneath).
func resetHuntSessionCrashDir(corpusDir, crashDir string) error {
	// Create .hunt-run first: CorpusPathConfined EvalSymlinks-fails when neither
	// crashes nor its parent exist yet, which soft-skipped fresh corpora
	// (heatshrink/miniz/…) with "crash dir escapes corpus root".
	sessionDir := filepath.Dir(crashDir)
	if err := mkdirAllBeneath(corpusDir, sessionDir, 0o755); err != nil {
		return fmt.Errorf("hunt: create session dir: %w", err)
	}
	if !CorpusPathConfined(corpusDir, crashDir) {
		return fmt.Errorf("hunt: crash dir escapes corpus root")
	}
	if st, err := os.Lstat(crashDir); err == nil && st.Mode()&os.ModeSymlink != 0 {
		if err := os.Remove(crashDir); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("hunt: unlink session crashes: %w", err)
		}
	}
	uploaded, err := loadUploadedCrashHashes(corpusDir)
	if err != nil {
		return fmt.Errorf("hunt: read uploaded crashes: %w", err)
	}
	if st, err := os.Lstat(crashDir); err == nil && st.IsDir() {
		ents, rerr := os.ReadDir(crashDir)
		if rerr != nil {
			return fmt.Errorf("hunt: read session crashes: %w", rerr)
		}
		for _, e := range ents {
			name := e.Name()
			if name == "." || name == ".." || !filepath.IsLocal(name) {
				continue
			}
			path := filepath.Join(crashDir, name)
			lst, lerr := os.Lstat(path)
			if lerr != nil {
				continue
			}
			if lst.Mode()&os.ModeSymlink != 0 {
				_ = os.Remove(path)
				continue
			}
			if !lst.Mode().IsRegular() {
				continue
			}
			b, err := ReadRegularCorpusFileUnder(corpusDir, path, 1<<20)
			if err != nil || len(b) == 0 {
				continue
			}
			sum := sha256.Sum256(b)
			hexSum := hex.EncodeToString(sum[:])
			_, alreadyUploaded := uploaded[hexSum]
			if !crashResetDeletes(alreadyUploaded) {
				continue
			}
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("hunt: clear uploaded crash: %w", err)
			}
			delete(uploaded, hexSum)
		}
		if err := saveUploadedCrashHashes(corpusDir, uploaded); err != nil {
			return fmt.Errorf("hunt: record uploaded crashes: %w", err)
		}
	}
	if err := mkdirAllBeneath(corpusDir, crashDir, 0o755); err != nil {
		return fmt.Errorf("hunt: recreate session crashes: %w", err)
	}
	return nil
}

// ListCrashArtifactPaths returns regular crash/hang artifact paths under dir
// (typically corpus/.hunt-run). Used by research-slot delta upload.
func ListCrashArtifactPaths(dir string, max int) []string {
	return collectCrashArtifacts(dir, dir, max)
}

// CatalogTargetRunsInProcess reports whether a catalog id takes the in-process rail
// rather than the fork wrapper. Exported for the coverage test over the whole catalog.
func CatalogTargetRunsInProcess(repoRoot, targetID string) bool {
	in, _ := libFuzzerDriverPlan(repoRoot, targetID, false, false)
	return in
}

// inprocBuildWait is how long a cold catalog shard may sit before the
// in-process binary is ready. Measured with the clone already on disk,
// nice 15, and one core busy: jsmn 0.48s, cwalk 0.88s, pcre2 43.6s. 50s
// covers that set. Anything slower (a git clone, a compile that does not
// finish) is not waited out. The wait is also at most a third of this wall,
// so a short lease is not spent on pcre2-sized clang.
func inprocBuildWait(wallSec int) time.Duration {
	if wallSec < 3 {
		return 0
	}
	wait := 50 * time.Second
	if third := time.Duration(wallSec) * time.Second / 3; third < wait {
		wait = third
	}
	if wait < time.Second {
		return 0
	}
	return wait
}

// wallAfterWait is the libFuzzer -max_total_time left after a build wait,
// so wait plus fuzzing stays inside the claim. At least one second.
func wallAfterWait(wallSec int, waited time.Duration) int {
	spent := int((waited + time.Second - 1) / time.Second)
	if spent < 0 {
		spent = 0
	}
	remain := wallSec - spent
	if remain < 1 {
		return 1
	}
	return remain
}

// catalogClonePresent reports whether the catalog sources are already on
// disk. A missing directory means EnsureClone may git-fetch, which is not
// bounded by inprocBuildWait.
func catalogClonePresent(repoRoot, targetID string) bool {
	id, ok := fuzzupstream.SanitizeCatalogID(targetID)
	if !ok {
		return false
	}
	if repoRoot == "" {
		repoRoot = RepoRoot()
	}
	st, err := os.Stat(filepath.Join(repoRoot, ".cache", "oss-cve-clones", id))
	return err == nil && st.IsDir()
}

// inprocAttempt is what this target's warm-up goroutine last did.
type inprocAttempt int

const (
	inprocAttemptNone inprocAttempt = iota
	inprocAttemptSkipped
	inprocAttemptRan
)

// inprocWaitAction is the pure decision for one poll of a cold in-process build.
type inprocWaitAction int

const (
	inprocWaitPoll inprocWaitAction = iota
	inprocWaitRetry
	inprocWaitUseBin
	inprocWaitGiveUp
)

// inprocWaitInput is the state catalogInprocWaitAction reads. SlotHeld means
// the single clang slot is taken by some target. Busy means this target's
// goroutine is still inside the build. AttemptSkipped means this target
// asked and the slot was already taken, so the compile did not fail.
type inprocWaitInput struct {
	Busy     bool
	SlotHeld bool
	HaveBin  bool
	Elapsed  time.Duration
	Attempt  inprocAttempt
}

// catalogInprocWaitAction distinguishes "clang is busy with another target"
// from "this target's compile finished without a binary". A held slot keeps
// the wait. A skipped attempt retries only once the slot is free, so a second
// compile is not started on top of the one already running.
func catalogInprocWaitAction(in inprocWaitInput) inprocWaitAction {
	if in.HaveBin {
		return inprocWaitUseBin
	}
	if in.Elapsed <= 200*time.Millisecond || in.Busy {
		return inprocWaitPoll
	}
	if in.SlotHeld {
		return inprocWaitPoll
	}
	if in.Attempt == inprocAttemptSkipped {
		return inprocWaitRetry
	}
	return inprocWaitGiveUp
}

// waitForCatalogInproc starts the off-lease build and, when the clone is
// already local, polls until the binary is cached or the cap hits. A failed
// compile for this target returns as soon as that goroutine exits. Another
// target holding the clang slot is not a failed compile: this wait keeps
// going and does not start a second clang.
func waitForCatalogInproc(ctx context.Context, repoRoot, targetID string, wallSec int) (time.Duration, string, bool) {
	startInprocWarmBuild(repoRoot, targetID)
	if !catalogClonePresent(repoRoot, targetID) {
		return 0, "", false
	}
	budget := inprocBuildWait(wallSec)
	if budget <= 0 {
		return 0, "", false
	}
	start := time.Now()
	deadline := start.Add(budget)
	for {
		bin, haveBin := CachedInprocLibFuzzerBin(repoRoot, targetID)
		if ctx.Err() != nil || !time.Now().Before(deadline) {
			if haveBin {
				return time.Since(start), bin, true
			}
			return time.Since(start), "", false
		}
		switch catalogInprocWaitAction(inprocWaitInput{
			Busy:     inprocWarmIsBusy(repoRoot, targetID),
			SlotHeld: inprocWarmSlotHeld(),
			HaveBin:  haveBin,
			Elapsed:  time.Since(start),
			Attempt:  inprocWarmAttemptFor(repoRoot, targetID),
		}) {
		case inprocWaitUseBin:
			return time.Since(start), bin, true
		case inprocWaitRetry:
			startInprocWarmBuild(repoRoot, targetID)
		case inprocWaitGiveUp:
			if haveBin {
				return time.Since(start), bin, true
			}
			return time.Since(start), "", false
		}
		timer := time.NewTimer(50 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			if bin, ok := CachedInprocLibFuzzerBin(repoRoot, targetID); ok {
				return time.Since(start), bin, true
			}
			return time.Since(start), "", false
		case <-timer.C:
		}
	}
}

func inprocWarmIsBusy(repoRoot, targetID string) bool {
	id, ok := fuzzupstream.SanitizeCatalogID(targetID)
	if !ok {
		return false
	}
	if repoRoot == "" {
		repoRoot = RepoRoot()
	}
	key := repoRoot + "\x00" + id
	inprocWarmMu.Lock()
	defer inprocWarmMu.Unlock()
	return inprocWarmBusy[key]
}

func inprocWarmAttemptFor(repoRoot, targetID string) inprocAttempt {
	id, ok := fuzzupstream.SanitizeCatalogID(targetID)
	if !ok {
		return inprocAttemptNone
	}
	if repoRoot == "" {
		repoRoot = RepoRoot()
	}
	key := repoRoot + "\x00" + id
	inprocWarmMu.Lock()
	defer inprocWarmMu.Unlock()
	return inprocWarmAttempt[key]
}

func inprocWarmSlotHeld() bool {
	return len(inprocWarmSlots) > 0
}

// Warm-up builds run one at a time per worker: a miner box should not host three
// concurrent clang builds, and nothing here may block the lease that triggered it.
var (
	inprocWarmMu      sync.Mutex
	inprocWarmBusy    = map[string]bool{}
	inprocWarmAttempt = map[string]inprocAttempt{}
	inprocWarmSlots   = make(chan struct{}, 1)
)

// startInprocWarmBuild builds a catalog target's in-process binary off the lease.
// The clang slot is one buffered send. If another target holds it, this
// goroutine records a skip and returns without starting a second compile.
func startInprocWarmBuild(repoRoot, targetID string) {
	id, ok := fuzzupstream.SanitizeCatalogID(targetID)
	if !ok {
		return
	}
	if repoRoot == "" {
		repoRoot = RepoRoot()
	}
	key := repoRoot + "\x00" + id
	inprocWarmMu.Lock()
	if inprocWarmBusy[key] {
		inprocWarmMu.Unlock()
		return
	}
	inprocWarmBusy[key] = true
	inprocWarmMu.Unlock()

	go func() {
		attempt := inprocAttemptSkipped
		var buildErr error
		ran := false
		select {
		case inprocWarmSlots <- struct{}{}:
			ran = true
			attempt = inprocAttemptRan
			func() {
				defer func() { <-inprocWarmSlots }()
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
				defer cancel()
				_, buildErr = BuildInprocLibFuzzerForTarget(ctx, repoRoot, id)
			}()
		default:
		}
		// Drop the busy bit before any log line. "binary ready" used to be
		// printed while the key was still in the map, so a later count treated
		// a finished target as another warm-up.
		inprocWarmMu.Lock()
		inprocWarmAttempt[key] = attempt
		delete(inprocWarmBusy, key)
		inprocWarmMu.Unlock()
		if !ran {
			return
		}
		if buildErr != nil {
			log.Printf("hunt libfuzzer: in-process warm build %s failed: %v", id, buildErr)
			return
		}
		log.Printf("hunt libfuzzer: in-process binary ready for %s (next shard skips the fork wrapper)", id)
	}()
}

// Test seams for the warm-up guards (the build itself needs clang, a clone and a
// manifest, none of which belong in a unit test).
func StartInprocWarmBuildForTest(repoRoot, targetID string) { startInprocWarmBuild(repoRoot, targetID) }

func InprocWarmBusyCountForTest(repoRoot string) int {
	if repoRoot == "" {
		repoRoot = RepoRoot()
	}
	prefix := repoRoot + "\x00"
	inprocWarmMu.Lock()
	defer inprocWarmMu.Unlock()
	n := 0
	for key, busy := range inprocWarmBusy {
		if busy && strings.HasPrefix(key, prefix) {
			n++
		}
	}
	return n
}

func InprocWarmSlotsForTest() int { return cap(inprocWarmSlots) }
