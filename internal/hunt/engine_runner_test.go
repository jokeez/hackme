package hunt

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIsLibFuzzerPreflightErr(t *testing.T) {
	if !isLibFuzzerPreflightErr(errors.New("hunt: libfuzzer import: clang required")) {
		t.Fatal("clang preflight")
	}
	if !isLibFuzzerPreflightErr(errors.New("clang subprocess libfuzzer: exit 1")) {
		t.Fatal("build preflight")
	}
	if !isLibFuzzerPreflightErr(errors.New(`fuzzupstream: unknown target "inv_fuzz_parse_c"`)) {
		t.Fatal("unknown inventory target must soft-skip (was 1ms CLEAN bug)")
	}
	if !isLibFuzzerPreflightErr(errors.New("hunt artifact: abc not found")) {
		t.Fatal("missing published harness is preflight")
	}
	if isLibFuzzerPreflightErr(errors.New("hunt: libfuzzer import: no corpus files in /tmp/x")) {
		t.Fatal("empty import after session must NOT soft-skip")
	}
	if isLibFuzzerPreflightErr(errors.New("hunt: libfuzzer persist: corpus still empty after 60s")) {
		t.Fatal("empty persist after wall must NOT soft-skip")
	}
	if isLibFuzzerPreflightErr(nil) {
		t.Fatal("nil")
	}
}

func TestSeedPersistentCorpusBootstrapsEmpty(t *testing.T) {
	dir := t.TempDir()
	corpus := filepath.Join(dir, "corpus")
	if err := os.MkdirAll(corpus, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := seedPersistentCorpus(dir, "jsmn", corpus); err != nil {
		t.Fatal(err)
	}
	n, err := countCorpusFiles(corpus)
	if err != nil || n < 3 {
		t.Fatalf("want boot seeds, got n=%d err=%v", n, err)
	}
}

func TestRunLibFuzzerEngineShardEmptyImportStillRan(t *testing.T) {
	// Without a real target/manifest this hits preflight — ensure helper classification
	// matches the soft-skip contract used by runLibFuzzerEngineShard.
	err := errors.New("hunt: libfuzzer persist: no corpus files in /x (INFO: Running with entropic)")
	if isLibFuzzerPreflightErr(err) {
		t.Fatal("session empty corpus must remain Ran=true (CLEAN floor), not soft_skip")
	}
}

func TestIsLibFuzzerPreflightErrBwrap(t *testing.T) {
	if !isLibFuzzerPreflightErr(errors.New("hunt isolate: bwrap required (HACKME_HUNT_ISOLATE_STRICT)")) {
		t.Fatal("STRICT bwrap required is preflight soft-skip")
	}
	// Userns/RTM_NEWADDR is handled by bare retry — must NOT soft_skip the lease.
	if isLibFuzzerPreflightErr(errors.New("bwrap: Creating new namespace failed: Permission denied")) {
		t.Fatal("userns denial must not soft_skip")
	}
	if isLibFuzzerPreflightErr(errors.New("bwrap: loopback: Failed RTM_NEWADDR: Operation not permitted")) {
		t.Fatal("RTM_NEWADDR must not soft_skip")
	}
}

func TestIsolateRequiredDefaultOn(t *testing.T) {
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "")
	t.Setenv("HACKME_HUNT_ISOLATE_REQUIRE", "")
	if !IsolateRequired() {
		t.Fatal("default ON")
	}
	t.Setenv("HACKME_HUNT_ISOLATE_REQUIRE", "0")
	if IsolateRequired() {
		t.Fatal("0 → off")
	}
}

func TestAFLEngineShardBindsHarnessDir(t *testing.T) {
	// Structural check: wrapBubblewrap path used by AFL must accept ExtraRo harness dir
	// without remounting the operator prefix (regression for H2 + C1).
	t.Setenv("HACKME_PREFIX", "/opt/hackme")
	tmp := t.TempDir()
	harnessDir := filepath.Join(tmp, "hunt-afl-bin")
	if err := os.MkdirAll(harnessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	harness := filepath.Join(harnessDir, "target.bin")
	if err := os.WriteFile(harness, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(tmp, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	argv, ok := wrapBubblewrap("/bin/true", []string{"--", harness}, work,
		[]string{work}, []string{harnessDir, "/opt/hackme"})
	if !ok {
		t.Skip("bwrap not on PATH")
	}
	foundHarness := false
	for i := 0; i+2 < len(argv); i++ {
		if argv[i] == "--ro-bind-try" || argv[i] == "--ro-bind" {
			if filepath.Clean(argv[i+1]) == filepath.Clean(harnessDir) {
				foundHarness = true
			}
			if filepath.Clean(argv[i+1]) == "/opt/hackme" {
				t.Fatalf("prefix must not be RO-bound: %v", argv)
			}
		}
		if argv[i] == "--bind" && filepath.Clean(argv[i+1]) == "/opt/hackme" {
			t.Fatalf("prefix must not be RW-bound: %v", argv)
		}
	}
	if !foundHarness {
		t.Fatalf("expected harness dir ExtraRoBind in argv: %v", argv)
	}
}

func TestIsolateStrictDefaultOn(t *testing.T) {
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "")
	t.Setenv("HACKME_HUNT_ISOLATE_STRICT", "")
	if !IsolateStrict() {
		t.Fatal("default ON")
	}
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "")
	t.Setenv("HACKME_HUNT_ISOLATE_STRICT", "0")
	if IsolateStrict() {
		t.Fatal("STRICT=0 must opt out")
	}
}

func TestBwrapCageFailedRTM(t *testing.T) {
	// Still classified for Start()-time decisions when STRICT is opted out.
	if !bwrapCageFailed(fmt.Errorf("exit status 1"), "bwrap: loopback: Failed RTM_NEWADDR: Operation not permitted") {
		t.Fatal("RTM_NEWADDR must count as cage failure")
	}
}

func TestBwrapSetupFailedRequiresBwrapPrefix(t *testing.T) {
	if !bwrapSetupFailed("bwrap: loopback: Failed RTM_NEWADDR: Operation not permitted") {
		t.Fatal("bwrap-prefixed RTM must count as setup failure")
	}
	if !bwrapSetupFailed("bwrap: setting up uid map: Permission denied") {
		t.Fatal("bwrap-prefixed uid_map must count as setup failure")
	}
	// Harness noise must not trigger unsandbox-after-Start.
	if bwrapSetupFailed("AddressSanitizer: permission denied") {
		t.Fatal("harness stderr must not count as bwrap setup failure")
	}
	if bwrapSetupFailed("operation not permitted") {
		t.Fatal("bare permission text without bwrap: must not unsandbox")
	}
	if !harnessLikelyRanInCage("bwrap: Permission denied\n==ERROR: AddressSanitizer: heap-buffer-overflow") {
		t.Fatal("ASAN after forged bwrap line must count as harness ran")
	}
	if harnessLikelyRanInCage("bwrap: loopback: Failed RTM_NEWADDR: Operation not permitted") {
		t.Fatal("pure bwrap setup stderr must not look like harness ran")
	}
}

func TestIsLibFuzzerPreflightErrAFLWallShort(t *testing.T) {
	if !isLibFuzzerPreflightErr(errors.New("afl_wall_short:elapsed_ms=6000 want>=45000")) {
		t.Fatal("afl_wall_short must soft-skip (Deep was lying Ran=true)")
	}
}

func TestJoinEngineErr(t *testing.T) {
	if got := joinEngineErr("a", "", "c"); got != "a; c" {
		t.Fatalf("got %q", got)
	}
	if got := joinEngineErr("", "mid", ""); got != "mid" {
		t.Fatalf("got %q", got)
	}
}

func TestInprocBuildWaitCaps(t *testing.T) {
	if got := inprocBuildWait(45); got != 15*time.Second {
		t.Fatalf("45s wall wait %s", got)
	}
	if got := inprocBuildWait(300); got != 50*time.Second {
		t.Fatalf("300s wall wait %s", got)
	}
	if got := inprocBuildWait(2); got != 0 {
		t.Fatalf("tiny wall wait %s", got)
	}
	if got := wallAfterWait(300, 43*time.Second); got != 257 {
		t.Fatalf("remain after 43s = %d", got)
	}
	if got := wallAfterWait(45, 500*time.Millisecond); got != 44 {
		t.Fatalf("remain after 0.5s = %d", got)
	}
}

func TestBuildWaitKeepsLeasePolicy(t *testing.T) {
	remain := wallAfterWait(180, 800*time.Millisecond)
	if remain != 179 {
		t.Fatalf("remain=%d", remain)
	}
	argv := strings.Join(libFuzzerWallArgs("/tmp/c", "/tmp/c/crash-", 180, remain, "", false, true), " ")
	if !strings.Contains(argv, "-max_total_time=179") {
		t.Fatalf("run time not shortened: %s", argv)
	}
	if !strings.Contains(argv, "-detect_leaks=1") || !strings.Contains(argv, "-reload=5") {
		t.Fatalf("lease policy dropped after wait: %s", argv)
	}
	short := strings.Join(libFuzzerWallArgs("/tmp/c", "/tmp/c/crash-", 120, wallAfterWait(120, time.Second), "", false, true), " ")
	if !strings.Contains(short, "-reload=5") || !strings.Contains(short, "-max_total_time=119") {
		t.Fatalf("120s lease lost reload: %s", short)
	}
	if !persistEmptyLooksBroken(179, 0) || persistEmptyLooksBroken(40, 0) {
		t.Fatal("empty persist corpus must follow the remaining run, not the original lease")
	}
}

func TestCatalogInprocWaitKeepsGoingWhileSlotHeld(t *testing.T) {
	held := inprocWaitInput{
		SlotHeld: true,
		Elapsed:  time.Second,
		Attempt:  inprocAttemptSkipped,
	}
	if got := catalogInprocWaitAction(held); got != inprocWaitPoll {
		t.Fatalf("another target holds clang: action %v", got)
	}
	select {
	case inprocWarmSlots <- struct{}{}:
		if !inprocWarmSlotHeld() {
			<-inprocWarmSlots
			t.Fatal("fake slot was not held")
		}
		held.SlotHeld = true
		if got := catalogInprocWaitAction(held); got != inprocWaitPoll {
			<-inprocWarmSlots
			t.Fatalf("real held slot: action %v", got)
		}
		<-inprocWarmSlots
	default:
		// A warm-up goroutine from another test still holds the one clang slot.
		// The SlotHeld input above is the same decision.
	}
	freed := inprocWaitInput{Elapsed: time.Second, Attempt: inprocAttemptSkipped}
	if got := catalogInprocWaitAction(freed); got != inprocWaitRetry {
		t.Fatalf("slot free after a skip: action %v, want retry of this target only", got)
	}
	failed := inprocWaitInput{Elapsed: time.Second, Attempt: inprocAttemptRan}
	if got := catalogInprocWaitAction(failed); got != inprocWaitGiveUp {
		t.Fatalf("compile finished with no binary: action %v", got)
	}
	ready := failed
	ready.HaveBin = true
	if got := catalogInprocWaitAction(ready); got != inprocWaitUseBin {
		t.Fatalf("cached binary: action %v", got)
	}
	if got := catalogInprocWaitAction(inprocWaitInput{Elapsed: 100 * time.Millisecond}); got != inprocWaitPoll {
		t.Fatalf("startup window: action %v", got)
	}
}

func TestWaitForCatalogInprocUsesCachedBinary(t *testing.T) {
	dir := t.TempDir()
	clone := filepath.Join(dir, ".cache", "oss-cve-clones", "jsmn")
	if err := os.MkdirAll(clone, 0o755); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = clone
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=hunt", "GIT_AUTHOR_EMAIL=hunt@example.invalid",
			"GIT_COMMITTER_NAME=hunt", "GIT_COMMITTER_EMAIL=hunt@example.invalid",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init")
	if err := os.WriteFile(filepath.Join(clone, "jsmn.h"), []byte("/* fixture */\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "jsmn.h")
	git("commit", "-m", "fixture")
	if catalogClonePresent(dir, "../jsmn") {
		t.Fatal("catalog id must not escape the clone dir")
	}
	if !catalogClonePresent(dir, "jsmn") {
		t.Fatal("local clone dir was not noticed")
	}
	bin := LibFuzzerImportBinPath(dir, "jsmn")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("not-an-elf"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeLibFuzzerBinKind(bin, libFuzzerBinKindDedicated); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inprocMarkerPath(bin), []byte("jsmn\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	driverDir := filepath.Join(dir, "tasks", "sources", "fuzz", "benchmark")
	if err := os.MkdirAll(driverDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(driverDir, "jsmn_libfuzzer.c"), []byte("int LLVMFuzzerTestOneInput(){return 0;}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stampLibFuzzerBinRev(dir, "jsmn", bin)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	waited, got, ok := waitForCatalogInproc(ctx, dir, "jsmn", 300)
	if !ok || got != bin {
		t.Fatalf("ok=%v bin=%q waited=%s", ok, got, waited)
	}
	if waited > time.Second {
		t.Fatalf("cached binary waited %s", waited)
	}
}
