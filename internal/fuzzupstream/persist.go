package fuzzupstream

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Persistent-batch execution for the upstream C hunt drivers.
//
// The one-shot path spawns a process per input. Measured on the cjson driver that
// is ~5.6 ms an input, only ~0.6 ms of which is the parse under test, which is why
// the nightly rotate reports 55-72 exec/s: roughly 89% of a hunt hour is process
// startup and AddressSanitizer init. Batching the same driver behind
// tasks/sources/fuzz/persist_main.c measures ~16k exec/s on identical inputs.
//
// Two rules keep this from costing accuracy or safety:
//
//  1. Nothing is reported from batch mode. A batch that dies yields a suspect
//     input, which the caller replays through RunInputDetailed — still the only
//     classifier. So persistent-mode state bleed between iterations cannot invent
//     a finding, it can at worst cost one wasted replay.
//
//  2. Batch mode is only ever used where RunInputOpts.Runner is nil, which is to
//     say on this project's own vetted upstream drivers. Customer harnesses set
//     Runner to hunt.IsolatedHarnessRunner so they run caged, and HarnessRunner
//     takes one input per call and so cannot express a stream. Those keep the
//     one-shot path. The fast path must never apply to customer code.

// persistMainSource is the wrapper compiled alongside a driver.
func persistMainSource(repoRoot string) string {
	if repoRoot == "" {
		repoRoot = "."
	}
	return filepath.Join(repoRoot, "tasks", "sources", "fuzz", "persist_main.c")
}

func persistCachedBinPath(repoRoot string, t Target) string {
	sumInput := "aflasan-persist|" + t.ID + t.Repo + t.Ref + t.Driver +
		strings.Join(t.UpstreamSrc, ",") + strings.Join(t.BuildFlags, ",")
	sum := sha256.Sum256([]byte(sumInput))
	return filepath.Join(repoRoot, ".cache", "hunt-afl-bin",
		t.ID+"-aflasan-persist-"+hex.EncodeToString(sum[:6])+".bin")
}

// BuildTargetPersistent builds the batch variant of a C driver: the driver's main
// renamed to hackme_driver_once, linked against persist_main.c.
//
// It returns an error rather than falling back, so the caller decides; every error
// here is a reason to keep using the one-shot path, not to fail the hunt.
func BuildTargetPersistent(ctx context.Context, repoRoot string, t Target) (binPath string, err error) {
	if repoRoot == "" {
		repoRoot = "."
	}
	if TargetLanguage(t) == "rust" {
		return "", errors.New("fuzzupstream: persistent batch is C-driver only")
	}
	wrapper := persistMainSource(repoRoot)
	if _, err := os.Stat(wrapper); err != nil {
		return "", fmt.Errorf("fuzzupstream: persist wrapper: %w", err)
	}
	binPath = persistCachedBinPath(repoRoot, t)
	if regularCachedBin(binPath) {
		return binPath, nil
	}
	aflCC, err := lookAFLClangFast()
	if err != nil {
		return "", err
	}
	clonePath := filepath.Join(repoRoot, ".cache", "oss-cve-clones", t.ID)
	if err := cloneRepo(ctx, t.Repo, t.Ref, clonePath); err != nil {
		return "", err
	}
	if err := injectOSSCveBuildStubs(repoRoot, t.ID, clonePath); err != nil {
		return "", err
	}
	driverSrc := DriverSourcePath(repoRoot, t)
	if _, err := os.Stat(driverSrc); err != nil {
		return "", fmt.Errorf("fuzzupstream: driver %s: %w", driverSrc, err)
	}
	if err := os.MkdirAll(filepath.Dir(binPath), 0o755); err != nil {
		return "", err
	}

	buildMu.Lock()
	defer buildMu.Unlock()
	if regularCachedBin(binPath) {
		return binPath, nil
	}

	tmpDir, err := os.MkdirTemp("", "oss-cve-persist-build-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmpDir)
	tmpBin := filepath.Join(tmpDir, "fuzz")

	driverDir := filepath.Dir(driverSrc)
	args := []string{
		"-fno-omit-frame-pointer",
		"-g", "-O1",
		"-Dmain=hackme_driver_once",
		"-I", driverDir,
		"-o", tmpBin,
		driverSrc,
		wrapper,
	}
	for _, inc := range t.IncludeDirs {
		args = append(args, "-I", includeDir(repoRoot, clonePath, inc))
	}
	args = append(args, expandUpstreamSrc(clonePath, t.UpstreamSrc)...)
	args = append(args, t.BuildFlags...)

	buildCtx, cancel := context.WithTimeout(ctx, buildTimeout(t))
	defer cancel()
	env := append(ScrubBuildEnv(os.Environ()),
		"AFL_USE_ASAN=1",
		"AFL_QUIET=1",
		"AFL_PATH="+filepath.Dir(aflCC),
	)
	binds := catalogBuildBinds(repoRoot, tmpDir, clonePath, driverSrc, t, filepath.Dir(aflCC))
	binds = append(binds, filepath.Dir(wrapper))
	stderr, err := runBuildCmd(buildCtx, aflCC, args, env, "", binds, buildTimeout(t))
	if err != nil {
		return "", fmt.Errorf("afl-cc persist build %s: %w (%s)", t.ID, err, strings.TrimSpace(stderr))
	}
	in, err := os.ReadFile(tmpBin)
	if err != nil {
		return "", err
	}
	if err := writeCachedBin(binPath, in); err != nil {
		return "", err
	}
	return binPath, nil
}

// ErrPersistDriverIgnoredInput means the batch binary ran a driver that never read
// its input. Acking those would report "did not crash" for inputs that were never
// tested, so the caller must stop batching this binary rather than believe it.
var ErrPersistDriverIgnoredInput = errors.New("fuzzupstream: persistent driver consumed no input; not batching this binary")

// ErrPersistBatchTimeout means the batch hit its wall before the driver worked
// through it, which is what a target slow enough that 256 inputs do not fit in the
// budget looks like. It matters that this is distinct from a crash: the input the
// driver was on is merely unfinished, not suspect, and carrying on would burn the
// whole wall on every batch and finish slower than one process per input. The
// caller stops batching instead.
var ErrPersistBatchTimeout = errors.New("fuzzupstream: persistent batch hit its wall; target too slow to batch")

// ErrPersistExitFinding means the batch acked every input and then exited with a
// sanitizer report. LeakSanitizer reports at process exit rather than during an
// input, so a leaking driver acks all 256 inputs and only then fails: treating
// those inputs as cleared would mean batch mode silently finds no leaks at all,
// while the one-shot path classifies the same report as an lsan crash. An
// exit-time report cannot be attributed to one input, so the caller must classify
// the whole batch one input at a time instead of clearing any of it.
var ErrPersistExitFinding = errors.New("fuzzupstream: persistent batch exited with a sanitizer finding at exit")

// BatchResult is the outcome of one persistent-batch run.
type BatchResult struct {
	// Clean is how many inputs the driver returned from, in order. Inputs
	// [0:Clean) did not crash.
	Clean int
	// Suspect indexes the first input with no ack, or -1 when the whole batch
	// was acked. It is a suspect, not a finding: the caller confirms it through
	// the one-shot path.
	Suspect int
	// Tail is harness stderr, for context only.
	Tail string
}

// persistBatchWall bounds a whole batch. The one-shot budget is per input
// (harnessProveWall); a batch of n inputs gets that plus a small slice each, so a
// hung input still stops the batch rather than the hunt.
func persistBatchWall(n int) time.Duration {
	return harnessProveWall() + time.Duration(n)*50*time.Millisecond
}

// MaxPersistBatch caps one batch. Large enough to amortise the spawn ~250x,
// small enough that a crash costs little re-work and a hang is noticed promptly.
const MaxPersistBatch = 256

// RunBatchPersistent feeds inputs to a persistent-batch binary and reports how far
// it got. It never classifies a crash; see BatchResult.Suspect.
func RunBatchPersistent(ctx context.Context, binPath string, inputs [][]byte, opts RunInputOpts) (BatchResult, error) {
	if opts.Runner != nil {
		// A caged harness runs one input per call by construction. Refuse rather
		// than quietly running customer code outside the sandbox.
		return BatchResult{}, errors.New("fuzzupstream: persistent batch not available under a sandboxed runner")
	}
	if len(inputs) == 0 {
		return BatchResult{Suspect: -1}, nil
	}
	if len(inputs) > MaxPersistBatch {
		return BatchResult{}, fmt.Errorf("fuzzupstream: batch of %d exceeds %d", len(inputs), MaxPersistBatch)
	}
	if opts.MaxInput <= 0 {
		opts.MaxInput = 65536
	}
	for i, in := range inputs {
		if len(in) > opts.MaxInput {
			return BatchResult{}, fmt.Errorf("fuzzupstream: batch input %d exceeds max_input_bytes (%d > %d)", i, len(in), opts.MaxInput)
		}
	}
	bin := filepath.Clean(strings.TrimSpace(binPath))
	if _, verr := ValidateBinPath(bin); verr != nil {
		return BatchResult{}, verr
	}
	if !absBinPathAllowed(bin) {
		return BatchResult{}, errors.New("fuzzupstream: binary path rejected by allowlist")
	}

	runCtx, cancel := context.WithTimeout(ctx, persistBatchWall(len(inputs)))
	defer cancel()

	feedR, feedW, err := os.Pipe()
	if err != nil {
		return BatchResult{}, err
	}
	defer feedR.Close()
	defer feedW.Close()

	cmd := exec.CommandContext(runCtx, bin)
	cmd.Env = harnessExecEnv(opts)
	cmd.Stdin = nil
	// The wrapper reads inputs on fd 3 because stdin belongs to the driver.
	cmd.ExtraFiles = []*os.File{feedR}
	ackPipe, err := cmd.StdoutPipe()
	if err != nil {
		return BatchResult{}, err
	}
	var errBuf strings.Builder
	cmd.Stderr = &errBuf
	if err := cmd.Start(); err != nil {
		return BatchResult{}, err
	}
	_ = feedR.Close()

	// Write the frames from a goroutine: the child stops reading as soon as it
	// dies, so a blocking write here would deadlock against the ack read.
	writeDone := make(chan struct{})
	go func() {
		defer close(writeDone)
		defer feedW.Close()
		w := bufio.NewWriterSize(feedW, 1<<16)
		var hdr [4]byte
		for _, in := range inputs {
			if len(in) == 0 {
				// A zero length is the wrapper's stop frame, so an empty input
				// cannot be sent as one; the one-shot path covers it.
				in = []byte{'\n'}
			}
			binary.LittleEndian.PutUint32(hdr[:], uint32(len(in)))
			if _, err := w.Write(hdr[:]); err != nil {
				return
			}
			if _, err := w.Write(in); err != nil {
				return
			}
		}
		_ = w.Flush()
	}()

	ackBuf, readErr := io.ReadAll(ackPipe)
	waitErr := cmd.Wait()
	<-writeDone

	// 'k' per input the driver returned from; 'x' means the driver consumed none
	// of its input, so this binary is not reading stdin and must not be trusted
	// to have tested anything.
	acks := 0
	for _, b := range ackBuf {
		switch b {
		case 'k':
			acks++
		case 'x':
			return BatchResult{}, ErrPersistDriverIgnoredInput
		}
	}

	res := BatchResult{Clean: acks, Suspect: -1}
	if res.Clean > len(inputs) {
		// The driver cannot ack more than it was fed; treat it as unusable
		// rather than trusting a count that cannot be true.
		return BatchResult{}, fmt.Errorf("fuzzupstream: batch acked %d of %d inputs", res.Clean, len(inputs))
	}
	if res.Clean < len(inputs) {
		res.Suspect = res.Clean
	}
	res.Tail = tailString(errBuf.String())
	if runCtx.Err() != nil {
		// Whether or not inputs were acked: the batch did not finish on its own
		// terms, so the unacked input is unfinished rather than suspect.
		return BatchResult{}, ErrPersistBatchTimeout
	}
	if readErr != nil && res.Suspect < 0 {
		return res, readErr
	}
	if waitErr != nil && res.Suspect < 0 {
		// Every input was acked, yet the process failed. That is what an
		// exit-time sanitizer report looks like - LSan in particular. It belongs
		// to no single input, so none of this batch may be called clean.
		if _, ok := ClassifySanitizerOutput(errBuf.String()); ok {
			return BatchResult{}, ErrPersistExitFinding
		}
	}
	_ = waitErr // a non-zero exit mid-batch is the expected shape of a crash
	return res, nil
}

func tailString(s string) string {
	const max = 4096
	if len(s) <= max {
		return s
	}
	return s[len(s)-max:]
}
