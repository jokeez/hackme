package fuzzupstream

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"hackme/internal/fuzzengine"

	"hackme/internal/crashexplain"
)

// RunInput executes bin with stdin data; returns crash info.
func RunInput(ctx context.Context, binPath string, input []byte, maxInput int) (crash bool, sanitizer, tail string, err error) {
	opts := DefaultRunInputOpts()
	if maxInput > 0 {
		opts.MaxInput = maxInput
	}
	crash, info, tail, err := RunInputDetailed(ctx, binPath, input, opts)
	if info.Raw != "" {
		sanitizer = info.Raw
	}
	return crash, sanitizer, tail, err
}

// RunInputDetailed executes one ASAN/UBSan harness input and returns normalized sanitizer info.
// Hunt stdin drivers get the bytes on stdin. cargo-fuzz / libFuzzer binaries ignore stdin and
// would spin forever — those are run once via a temp file and -runs=1.
func RunInputDetailed(ctx context.Context, binPath string, input []byte, opts RunInputOpts) (crash bool, info SanitizerInfo, tail string, err error) {
	crash, info, blob, err := RunInputDetailedBlob(ctx, binPath, input, opts)
	return crash, info, huntOutputTail(blob), err
}

// RunInputDetailedBlob is RunInputDetailed with the full harness output. Stack
// recapture needs frames that the 800-byte tail can drop.
func RunInputDetailedBlob(ctx context.Context, binPath string, input []byte, opts RunInputOpts) (crash bool, info SanitizerInfo, blob string, err error) {
	if opts.MaxInput <= 0 {
		opts.MaxInput = 65536
	}
	if len(input) > opts.MaxInput {
		return false, SanitizerInfo{}, "", fmt.Errorf("fuzzupstream: input exceeds max_input_bytes (%d > %d)", len(input), opts.MaxInput)
	}
	bin := filepath.Clean(strings.TrimSpace(binPath))
	if _, verr := ValidateBinPath(bin); verr != nil {
		return false, SanitizerInfo{}, "", verr
	}
	if !absBinPathAllowed(bin) {
		return false, SanitizerInfo{}, "", errors.New("fuzzupstream: binary path rejected by allowlist")
	}
	if binaryLooksLikeLibFuzzer(bin) {
		return runLibFuzzerOnce(ctx, bin, input, opts)
	}
	return runStdinOnce(ctx, bin, input, opts)
}

func huntOutputTail(blob string) string {
	if len(blob) > 800 {
		return strings.TrimSpace(blob[len(blob)-800:])
	}
	return strings.TrimSpace(blob)
}

// harnessProveWall is the one-shot sanitizer/prove exec budget. 3s was too tight
// under bwrap+UBSan cold start on loaded CI hosts (wall exceeded flakes).
func harnessProveWall() time.Duration { return 8 * time.Second }

func runStdinOnce(ctx context.Context, bin string, input []byte, opts RunInputOpts) (crash bool, info SanitizerInfo, blob string, err error) {
	wall := harnessProveWall()
	runCtx, cancel := context.WithTimeout(ctx, wall)
	defer cancel()
	env := harnessExecEnv(opts)
	if opts.Runner != nil {
		out, runErr := opts.Runner(runCtx, bin, nil, env, input, wall)
		crash, info, _, err = classifyHarnessRun(runCtx, runErr, out)
		return crash, info, out, err
	}
	cmd := exec.CommandContext(runCtx, bin)
	cmd.Stdin = bytes.NewReader(input)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	out := stdout.String() + stderr.String()
	crash, info, _, err = classifyHarnessRun(runCtx, runErr, out)
	return crash, info, out, err
}

func runLibFuzzerOnce(ctx context.Context, bin string, input []byte, opts RunInputOpts) (crash bool, info SanitizerInfo, blob string, err error) {
	dir, err := os.MkdirTemp("", "hunt-lf-in-*")
	if err != nil {
		return false, SanitizerInfo{}, "", err
	}
	defer os.RemoveAll(dir)
	inPath := filepath.Join(dir, "input")
	if err := os.WriteFile(inPath, input, 0o600); err != nil {
		return false, SanitizerInfo{}, "", err
	}
	wall := harnessProveWall()
	runCtx, cancel := context.WithTimeout(ctx, wall)
	defer cancel()
	args := []string{inPath, "-runs=1", "-timeout=2", fmt.Sprintf("-max_len=%d", opts.MaxInput)}
	env := harnessExecEnv(opts)
	if opts.Runner != nil {
		out, runErr := opts.Runner(runCtx, bin, args, env, nil, wall)
		crash, info, _, err = classifyHarnessRun(runCtx, runErr, out)
		return crash, info, out, err
	}
	// One-shot: feed a single corpus file; never start the interactive fuzz loop.
	cmd := exec.CommandContext(runCtx, bin, args...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	out := stdout.String() + stderr.String()
	crash, info, _, err = classifyHarnessRun(runCtx, runErr, out)
	return crash, info, out, err
}

func harnessExecEnv(opts RunInputOpts) []string {
	ubsan := "UBSAN_OPTIONS=halt_on_error=1:print_stacktrace=1"
	if opts.UBSANContinue {
		// Match pool libFuzzer walls <=600 and afl-showmap: UBSan prints, process exits 0.
		ubsan = "UBSAN_OPTIONS=halt_on_error=0:print_stacktrace=0"
	}
	return []string{
		"PATH=/usr/bin:/bin",
		"ASAN_OPTIONS=" + asanOptions(opts.DetectLeaks),
		"MSAN_OPTIONS=halt_on_error=1:print_stats=0:abort_on_error=1",
		ubsan,
		"HOME=/tmp",
	}
}

func classifyHarnessRun(runCtx context.Context, runErr error, blob string) (crash bool, info SanitizerInfo, tail string, err error) {
	if len(blob) > 800 {
		tail = strings.TrimSpace(blob[len(blob)-800:])
	} else {
		tail = strings.TrimSpace(blob)
	}
	if runErr != nil && runCtx.Err() == context.DeadlineExceeded {
		// The ERROR line is already in the blob when the symbolizer (or anything
		// after it) stalls. Keep a real ASAN abort. A hang with no security
		// banner, including unsigned-overflow noise, stays a timeout.
		if info := ClassifySanitizer(blob); info.Class == "asan" && info.Security && hasASANBanner(blob) {
			return true, info, tail, nil
		}
		return false, SanitizerInfo{}, tail, fmt.Errorf("fuzzupstream: exec timeout: %w", runErr)
	}
	ee, isExit := runErr.(*exec.ExitError)
	if runErr != nil && !isExit {
		// Start/permission/not-found and other infra errors must not fail-open as CLEAN.
		return false, SanitizerInfo{}, tail, runErr
	}
	if runErr == nil {
		// Exit 0: a target that echoes "heap-buffer-overflow" is not an ASAN crash (report #14).
		return false, SanitizerInfo{}, tail, nil
	}
	info = ClassifySanitizer(blob)
	if info.Class == "asan" && !hasASANBanner(blob) {
		info = SanitizerInfo{}
	}
	if info.Class != "" {
		return true, info, tail, nil
	}
	if exitSignaled(ee) || exitLooksLikeSignal(ee) {
		// Deadly signal without a sanitizer banner: needs triage, not a bounty and not CLEAN.
		// bwrap reports a child's SIGSEGV/SIGABRT as exit 128+signal, not WaitStatus.Signaled.
		return true, SanitizerInfo{Class: "signal", Subtype: "needs_triage", Raw: "signal", Security: false}, tail, nil
	}
	// Ordinary non-zero exit (parse error, exit 1) stays clean.
	return false, SanitizerInfo{}, tail, nil
}

var libFuzzerDetectCache sync.Map // abs path → libFuzzerDetectEntry

type libFuzzerDetectEntry struct {
	size    int64
	modNano int64
	isLF    bool
}

func binaryLooksLikeLibFuzzer(bin string) bool {
	st, err := os.Stat(bin)
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	modNano := st.ModTime().UnixNano()
	if v, ok := libFuzzerDetectCache.Load(bin); ok {
		e := v.(libFuzzerDetectEntry)
		if e.size == st.Size() && e.modNano == modNano {
			return e.isLF
		}
	}
	isLF := scanLibFuzzerMarkers(bin)
	libFuzzerDetectCache.Store(bin, libFuzzerDetectEntry{size: st.Size(), modNano: modNano, isLF: isLF})
	return isLF
}

func scanLibFuzzerMarkers(bin string) bool {
	f, err := os.Open(bin)
	if err != nil {
		return false
	}
	defer f.Close()
	markers := [][]byte{
		[]byte("LLVMFuzzerRunDriver"),
		[]byte("SUMMARY: libFuzzer:"),
		[]byte("libFuzzer: deadly signal"),
		[]byte("ERROR: libFuzzer:"),
	}
	buf := make([]byte, 1<<20)
	for {
		n, rerr := f.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			for _, m := range markers {
				if bytes.Contains(chunk, m) {
					return true
				}
			}
		}
		if rerr == io.EOF {
			return false
		}
		if rerr != nil {
			return false
		}
	}
}

func exitSignaled(ee *exec.ExitError) bool {
	if ee == nil {
		return false
	}
	ws, ok := ee.Sys().(syscall.WaitStatus)
	return ok && ws.Signaled()
}

func exitLooksLikeSignal(ee *exec.ExitError) bool {
	if ee == nil {
		return false
	}
	code := ee.ExitCode()
	return code > 128 && code <= 128+64
}

func detectSanitizer(blob string) string {
	info, ok := ClassifySanitizerOutput(blob)
	if !ok {
		return ""
	}
	if info.Raw != "" {
		return info.Raw
	}
	return info.Subtype
}

// Mutate applies staged mutations via fuzzengine havoc (interesting, dict-ops).
func Mutate(input []byte, maxLen int, rnd []byte) []byte {
	return MutateWithDict(input, maxLen, rnd, nil)
}

// MutateWithDict applies mutations with optional domain dictionary and corpus autodict.
func MutateWithDict(input []byte, maxLen int, rnd []byte, dict []byte) []byte {
	return huntMutateInput(input, maxLen, rnd, dict, nil)
}

func huntMutateInput(seed []byte, maxInput int, rnd []byte, dict []byte, corpus [][]byte) []byte {
	if maxInput <= 0 {
		maxInput = 65536
	}
	if len(rnd) < 8 {
		rnd = append(rnd, randomBytes(8-len(rnd))...)
	}
	stage := fuzzengine.MutationStage(int(rnd[0]) % (fuzzengine.StageDeterministicMax + 12))
	salt := uint64(rnd[1]) | uint64(rnd[2])<<8 | uint64(rnd[3])<<16 | uint64(rnd[4])<<24
	cfg := map[string]any{}
	if len(dict) > 0 {
		cfg["mutator_dict"] = dict
	}
	return fuzzengine.MutateBytesForHunt(seed, stage, salt, maxInput, cfg, corpus)
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

// HuntRunOptions configures one upstream Hunt mutational session.
type HuntRunOptions struct {
	DetectLeaks   bool
	MutatorDict   []byte
	CorpusDir     string   // persist growing corpus here (optional)
	ExtraSeedDirs []string // additional dirs to load seeds from (libFuzzer cache, etc.)
	MaxCorpus     int      // live corpus cap (default 512)
	// ClonePath is the upstream checkout under test. It is needed during the run,
	// not after it: the crash brief quotes source from it and makes frame paths
	// relative to it, and HuntReport.ClonePath is only filled in by the caller
	// once this function has already returned.
	ClonePath string
	// PersistentBatch pre-screens inputs through a persistent-batch binary
	// instead of a process per input. It only applies to this project's own C
	// drivers: see internal/fuzzupstream/persist.go for why customer harnesses
	// keep the one-shot path, and for the measurements.
	PersistentBatch bool
	// Runner, when set, executes each harness input under the Hunt isolate.
	// Persistent batch is refused on this path so customer/local Hunt never
	// falls back to a bare exec.
	Runner HarnessRunner
	// FailClosed refuses a CLEAN verdict when any exec/isolate/timeout fails.
	// Local Hunt sets this with Runner. OSS research Hunt keeps the historic
	// "0 successful execs" floor unless FailClosed is set.
	FailClosed bool
	// OnExecError, when set, receives the first few infra errors of a hunt with
	// the harness output tail. It is for operator logs only and changes no verdict.
	OnExecError func(iteration int, err error, tail string)
}

const maxReportedExecErrors = 5

const defaultMaxCorpus = 512

// Hunt runs mutational fuzz on a built upstream binary.
func Hunt(ctx context.Context, repoRoot string, t Target, binPath string, seeds [][]byte, budget int, maxInput int, timeLimitSec int) (*HuntReport, error) {
	return HuntWithOptions(ctx, repoRoot, t, binPath, seeds, budget, maxInput, timeLimitSec, HuntRunOptions{
		DetectLeaks: DetectLeaksEnabled(),
	})
}

// HuntWithOptions runs mutational fuzz with sanitizer and mutator dictionary options.
func HuntWithOptions(ctx context.Context, repoRoot string, t Target, binPath string, seeds [][]byte, budget int, maxInput int, timeLimitSec int, opts HuntRunOptions) (*HuntReport, error) {
	if budget <= 0 {
		budget = 60000
	}
	if timeLimitSec <= 0 {
		timeLimitSec = 600
	}
	if opts.MaxCorpus <= 0 {
		opts.MaxCorpus = defaultMaxCorpus
	}
	if opts.Runner != nil {
		opts.PersistentBatch = false
		opts.FailClosed = true
	}
	start := time.Now()
	rep := &HuntReport{
		TargetID:   t.ID,
		Title:      t.Title,
		Repo:       t.Repo,
		Language:   TargetLanguage(t),
		BinaryPath: binPath,
		Crashes:    []CrashFinding{},
		DictBytes:  len(opts.MutatorDict),
		CorpusDir:  opts.CorpusDir,
	}
	if len(seeds) == 0 {
		seeds = [][]byte{{}, []byte("{}"), []byte("[]")}
	}
	// Merge persisted + extra seed dirs into the live seed pool.
	live := make([][]byte, 0, len(seeds)+64)
	seenHash := map[string]struct{}{}
	addSeed := func(b []byte) {
		if len(b) == 0 {
			return
		}
		h := corpusKey(b)
		if _, ok := seenHash[h]; ok {
			return
		}
		seenHash[h] = struct{}{}
		cp := append([]byte(nil), b...)
		live = append(live, cp)
	}
	for _, s := range seeds {
		addSeed(s)
	}
	if opts.CorpusDir != "" {
		for _, b := range loadCorpusDir(opts.CorpusDir, opts.MaxCorpus) {
			addSeed(b)
		}
	}
	for _, dir := range opts.ExtraSeedDirs {
		for _, b := range loadCorpusDir(dir, opts.MaxCorpus/2) {
			addSeed(b)
		}
	}
	if len(live) == 0 {
		live = [][]byte{{}, []byte("{}"), []byte("[]")}
	}

	seenCrash := map[string]bool{}
	execErrors := 0
	noteExecError := func(i int, err error, tail string) {
		execErrors++
		if opts.OnExecError != nil && execErrors <= maxReportedExecErrors {
			opts.OnExecError(i, err, tail)
		}
	}
	saved := 0
	lengthSeen := map[int]int{}

	// Batch pre-screen. When it is on, inputs are cleared in bulk by one
	// persistent process and the loop below only pays a process spawn for the
	// suspect the batch stopped at, which it then runs through the ordinary
	// one-shot path. screened holds the inputs already known clean, and the loop
	// takes from it before mutating anything new. If the batch binary will not
	// build or a batch errors, screening switches off and the hunt carries on
	// unchanged.
	screen := newBatchScreen(ctx, repoRoot, t, maxInput, opts)
	defer screen.close()

	// The deadline is taken after the screen is set up, not before: building the
	// batch variant can mean a clone and a compile, and charging that to the
	// hunt's wall clock once cost a 60s run all but ~10s of its budget.
	deadline := time.Now().Add(time.Duration(timeLimitSec) * time.Second)

	for i := 0; i < budget; i++ {
		if ctx.Err() != nil {
			break
		}
		if time.Now().After(deadline) {
			break
		}
		seed := live[i%len(live)]
		rnd := randomBytes(16)
		corpus := live
		if len(corpus) > 64 {
			// Prefer recent seeds (appended as novelty grows) over a frozen head window.
			corpus = live[len(live)-64:]
		}
		runOpts := DefaultRunInputOpts()
		if maxInput > 0 {
			runOpts.MaxInput = maxInput
		}
		runOpts.DetectLeaks = opts.DetectLeaks
		runOpts.Runner = opts.Runner

		var (
			input     []byte
			preScreen bool
		)
		if screen.enabled() {
			var err error
			input, preScreen, err = screen.next(ctx, func(k int) []byte {
				// Each position in the batch gets its own seed and its own
				// random bytes, the same way one loop iteration would. Reusing
				// this iteration's seed and rnd for the whole batch would make
				// all 256 inputs identical.
				bs := live[(i+k)%len(live)]
				bc := live
				if len(bc) > 64 {
					bc = bc[len(bc)-64:]
				}
				return huntMutateInput(bs, maxInput, randomBytes(16), opts.MutatorDict, bc)
			}, runOpts)
			if err != nil {
				noteExecError(i, err, "")
				continue
			}
		}
		if input == nil {
			input = huntMutateInput(seed, maxInput, rnd, opts.MutatorDict, corpus)
		}

		var (
			crash bool
			info  SanitizerInfo
			tail  string
		)
		if preScreen {
			// The batch already returned from this input, so it did not crash.
			// Skip the exec; the bookkeeping below is all that is left.
			rep.Iterations++
			if shouldKeepNovel(input, lengthSeen, seenHash, i) {
				if addCorpusFile(opts.CorpusDir, input, &saved, opts.MaxCorpus) {
					addSeed(input)
				}
			}
			continue
		}
		var err error
		crash, info, tail, err = RunInputDetailed(ctx, binPath, input, runOpts)
		if err != nil {
			noteExecError(i, err, tail)
			continue
		}
		rep.Iterations++
		if !crash {
			// Novelty heuristic without coverage: rare lengths + unique prefix hash.
			if shouldKeepNovel(input, lengthSeen, seenHash, i) {
				if addCorpusFile(opts.CorpusDir, input, &saved, opts.MaxCorpus) {
					addSeed(input)
				}
			}
			continue
		}
		const maxCrashes = 64
		if len(rep.Crashes) >= maxCrashes {
			continue
		}
		origLen := len(input)
		if len(input) > 1 {
			tr := TrimCrashInput(ctx, binPath, input, runOpts, info)
			if len(tr.Input) > 0 {
				input = tr.Input
			}
		}
		key := hex.EncodeToString(input)
		if len(key) > 64 {
			key = key[:64]
		}
		if seenCrash[key] {
			continue
		}
		seenCrash[key] = true
		if addCorpusFile(opts.CorpusDir, input, &saved, opts.MaxCorpus) {
			addSeed(input)
		}
		cf := CrashFinding{
			TargetID:         t.ID,
			Title:            t.Title,
			Repo:             t.Repo,
			InputHex:         hex.EncodeToString(input),
			InputLen:         len(input),
			OriginalInputLen: origLen,
			Trimmed:          len(input) < origLen,
			Sanitizer:        info.Raw,
			SanitizerClass:   info.Class,
			SanitizerSubtype: info.Subtype,
			SanitizerLabel:   info.Label,
			Tail:             tail,
			Iteration:        i,
			CWE:              t.CWE,
			Disclosure:       "HOLD — responsible disclosure to upstream maintainer before publish",
		}
		// Explain here rather than at render time: the source the snippet quotes is
		// checked out on this machine and gone by the time anyone reads the report.
		// tail, not info.Raw: Raw is the one-line classification ("SUMMARY:
		// UndefinedBehaviorSanitizer") that also lands in cf.Sanitizer, while tail
		// holds the sanitizer's actual output. Explaining Raw meant parsing 35
		// characters and reporting "no stack frames" about a finding whose stack
		// was sitting in the very next field.
		ex := crashexplain.Explain(tail, crashexplain.Options{
			SourceRoot:     opts.ClonePath,
			KnownSanitizer: info.Raw,
			KnownKind:      info.Subtype,
		})
		cf.Explanation = &ex
		cf.Brief = ex.Report(crashexplain.ReportOptions{
			Target:     t.ID,
			Repo:       t.Repo,
			Input:      input,
			Trimmed:    cf.Trimmed,
			FullLen:    origLen,
			SourceRoot: opts.ClonePath,
		})
		rep.Crashes = append(rep.Crashes, cf)
	}
	rep.ElapsedSec = time.Since(start).Seconds()
	rep.CorpusSize = len(live)
	rep.CorpusSaved = saved
	if execErrors > 0 && (opts.FailClosed || opts.Runner != nil) {
		return rep, fmt.Errorf("fuzzupstream: hunt exec failed (%d infra errors, %d successful execs)", execErrors, rep.Iterations)
	}
	if rep.Iterations == 0 && execErrors > 0 {
		return rep, fmt.Errorf("fuzzupstream: hunt produced 0 successful execs (%d infra errors)", execErrors)
	}
	sec := 0
	for _, c := range rep.Crashes {
		if c.SanitizerClass == "asan" || IsSecuritySanitizer(c.Sanitizer) {
			sec++
		}
	}
	switch {
	case sec > 0:
		rep.Verdict = "CVE_CANDIDATE"
	case len(rep.Crashes) > 0:
		rep.Verdict = "INFORMATIONAL"
	default:
		rep.Verdict = "CLEAN"
	}
	return rep, nil
}

// SaveCrashArtifact writes crash input to outDir.
func SaveCrashArtifact(outDir string, cf CrashFinding) (string, error) {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return "", err
	}
	name := fmt.Sprintf("crash-%s-%s.bin", cf.TargetID, cf.InputHex[:min(16, len(cf.InputHex))])
	path := filepath.Join(outDir, name)
	b, err := hex.DecodeString(cf.InputHex)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return "", err
	}
	return path, nil
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
