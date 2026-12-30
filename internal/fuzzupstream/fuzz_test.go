package fuzzupstream

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// warmPersistentRequested reports whether the caller wants persistent-batch
// binaries built alongside the one-shot ones. build_oss_cve_pack.sh sets it;
// a plain `go test` does not, and must not pay for it.
func warmPersistentRequested() bool {
	v := strings.TrimSpace(os.Getenv("HACKME_PACK_WARM_PERSISTENT"))
	return v != "" && v != "0" && !strings.EqualFold(v, "false")
}

func TestBuildAllTargets(t *testing.T) {
	root := repoRoot(t)
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, tgt := range m.Targets {
		tgt := tgt
		t.Run(tgt.ID, func(t *testing.T) {
			t.Parallel()
			driverSrc := DriverSourcePath(root, tgt)
			if _, err := os.Stat(driverSrc); err != nil {
				t.Skipf("driver not in repo: %s", tgt.Driver)
			}
			if TargetLanguage(tgt) == "rust" {
				if !RustNightlyASANAvailable() {
					t.Skip("rustc +nightly unavailable")
				}
			} else if _, err := exec.LookPath("clang"); err != nil {
				t.Skip("clang not installed")
			}
			bin, clone, err := BuildTarget(ctx, root, tgt)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(bin); err != nil {
				t.Fatalf("binary: %v", err)
			}
			if _, err := os.Stat(clone); err != nil {
				t.Fatalf("clone: %v", err)
			}

			// Warm the persistent-batch binary here too.
			//
			// The hunt builds it lazily on first use, inside the run's own
			// deadline. On a busy machine that build does not finish, the batch
			// screen turns itself off, the hunt falls back to one process spawn
			// per input - 55-81 exec/s against ~16k - and because the build never
			// completed, nothing is cached and the next run repeats it. The cache
			// held exactly one persistent binary, cjson, while every other driver
			// had run slow for weeks.
			//
			// Building it in the pack step, where there is no run deadline to
			// lose, is what stops that cycle. Not fatal: a driver that cannot
			// build as a batch variant must still ship its one-shot binary.
			//
			// Only when the pack step asks. An ordinary `go test ./...` must not
			// start 45 more clang builds at 70-155 s each: that is how this test
			// went from fitting the default 10-minute budget to panicking on it.
			if warmPersistentRequested() && TargetLanguage(tgt) != "rust" {
				if pbin, perr := BuildTargetPersistent(ctx, root, tgt); perr != nil {
					t.Logf("persistent batch unavailable for %s: %v (hunt will run ~100x slower)", tgt.ID, perr)
				} else if _, err := os.Stat(pbin); err != nil {
					t.Logf("persistent batch binary missing for %s: %v", tgt.ID, err)
				}
			}
		})
	}
}

func TestHuntSerdeJSONSmoke(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
	if !RustNightlyASANAvailable() {
		t.Skip("rustc +nightly unavailable")
	}
	root := repoRoot(t)
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	tgt, err := m.TargetByID("serde_json")
	if err != nil {
		t.Skip("serde_json not in catalog")
	}
	if TargetLanguage(tgt) != "rust" {
		t.Fatalf("expected language=rust, got %q", tgt.Language)
	}
	ctx := context.Background()
	bin, _, err := BuildTarget(ctx, root, tgt)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := Hunt(ctx, root, tgt, bin, seedsFromManifest(m), 500, 4096, 45)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Language != "rust" {
		t.Fatalf("report language=%q", rep.Language)
	}
	if rep.Iterations < 50 {
		t.Fatalf("expected iterations, got %d", rep.Iterations)
	}
	t.Logf("serde_json smoke: iterations=%d crashes=%d verdict=%s lang=%s", rep.Iterations, len(rep.Crashes), rep.Verdict, rep.Language)
}

func TestHuntMemchrSmoke(t *testing.T) {
	smokeRustTarget(t, "memchr", 300, 30)
}

func TestHuntQuickXMLSmoke(t *testing.T) {
	smokeRustTarget(t, "quick_xml", 300, 30)
}

func smokeRustTarget(t *testing.T, id string, budget, wallSec int) {
	t.Helper()
	if testing.Short() {
		t.Skip("short")
	}
	if !RustNightlyASANAvailable() {
		t.Skip("rustc +nightly unavailable")
	}
	root := repoRoot(t)
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	tgt, err := m.TargetByID(id)
	if err != nil {
		t.Skipf("%s not in catalog", id)
	}
	if TargetLanguage(tgt) != "rust" {
		t.Fatalf("%s language=%q want rust", id, tgt.Language)
	}
	ctx := context.Background()
	bin, _, err := BuildTarget(ctx, root, tgt)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := Hunt(ctx, root, tgt, bin, seedsFromManifest(m), budget, 4096, wallSec)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Language != "rust" {
		t.Fatalf("report language=%q", rep.Language)
	}
	if rep.Iterations < 20 {
		t.Fatalf("expected iterations, got %d", rep.Iterations)
	}
	t.Logf("%s smoke: iterations=%d crashes=%d verdict=%s", id, rep.Iterations, len(rep.Crashes), rep.Verdict)
}

func TestTargetLanguage(t *testing.T) {
	if TargetLanguage(Target{}) != "c" {
		t.Fatal("default c")
	}
	if TargetLanguage(Target{Language: "Rust"}) != "rust" {
		t.Fatal("rust")
	}
}

func TestHuntJsmnSmoke(t *testing.T) {
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang not installed")
	}
	if testing.Short() {
		t.Skip("short")
	}
	root := repoRoot(t)
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	tgt, err := m.TargetByID("jsmn")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	bin, _, err := BuildTarget(ctx, root, tgt)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := Hunt(ctx, root, tgt, bin, seedsFromManifest(m), 2000, 4096, 30)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Iterations < 100 {
		t.Fatalf("expected iterations, got %d", rep.Iterations)
	}
	t.Logf("jsmn smoke: iterations=%d crashes=%d verdict=%s", rep.Iterations, len(rep.Crashes), rep.Verdict)
}

func writeBinScript(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "target.sh")
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunInputExitZeroEchoIsNotCrash(t *testing.T) {
	bin := writeBinScript(t, "#!/bin/sh\ncat\nexit 0\n")
	crash, info, _, err := RunInputDetailed(context.Background(), bin, []byte("unknown field 'heap-buffer-overflow' ignored\n"), DefaultRunInputOpts())
	if err != nil {
		t.Fatal(err)
	}
	if crash || info.Security {
		t.Fatalf("exit 0 echo must not be an ASAN crash: crash=%v info=%+v", crash, info)
	}
}

func TestRunInputNonZeroWithoutBannerIsNotBounty(t *testing.T) {
	bin := writeBinScript(t, "#!/bin/sh\necho heap-buffer-overflow\nexit 1\n")
	crash, info, _, err := RunInputDetailed(context.Background(), bin, nil, DefaultRunInputOpts())
	if err != nil {
		t.Fatal(err)
	}
	if crash || info.Security || info.Class == "asan" {
		t.Fatalf("exit 1 plus a bare substring must stay clean: crash=%v info=%+v", crash, info)
	}
}

func TestRunInputSignalWithoutBannerNeedsTriage(t *testing.T) {
	bin := writeBinScript(t, "#!/bin/sh\nkill -ABRT $$\n")
	crash, info, _, err := RunInputDetailed(context.Background(), bin, nil, DefaultRunInputOpts())
	if err != nil {
		t.Fatal(err)
	}
	if !crash || info.Security || info.Subtype != "needs_triage" {
		t.Fatalf("signal without banner: crash=%v info=%+v", crash, info)
	}
}

func TestRunInputBwrapStyleSignalExitNeedsTriage(t *testing.T) {
	bin := writeBinScript(t, "#!/bin/sh\nexit 139\n")
	crash, info, _, err := RunInputDetailed(context.Background(), bin, nil, DefaultRunInputOpts())
	if err != nil {
		t.Fatal(err)
	}
	if !crash || info.Security || info.Class != "signal" || info.Subtype != "needs_triage" {
		t.Fatalf("bwrap-style 128+signal exit must not be CLEAN: crash=%v info=%+v", crash, info)
	}
}

func TestRunInputASANBannerIsSecurityCrash(t *testing.T) {
	bin := writeBinScript(t, "#!/bin/sh\necho '==1==ERROR: AddressSanitizer: heap-buffer-overflow'\nexit 1\n")
	crash, info, _, err := RunInputDetailed(context.Background(), bin, nil, DefaultRunInputOpts())
	if err != nil {
		t.Fatal(err)
	}
	if !crash || !info.Security || info.Class != "asan" {
		t.Fatalf("canonical ASAN banner: crash=%v info=%+v", crash, info)
	}
}

func TestRunInputDetailedRejectsOverflowInsteadOfTruncating(t *testing.T) {
	opts := DefaultRunInputOpts()
	opts.MaxInput = 16
	crash, _, _, err := RunInputDetailed(context.Background(), filepath.Join(t.TempDir(), "no-such-bin"), bytes.Repeat([]byte("A"), 17), opts)
	if err == nil {
		t.Fatal("oversized Hunt input must fail closed instead of truncating")
	}
	if crash {
		t.Fatal("overflow must not report crash")
	}
}

func TestRunInputDetailedMissingBinaryDoesNotFailOpen(t *testing.T) {
	crash, _, _, err := RunInputDetailed(context.Background(), filepath.Join(t.TempDir(), "no-such-bin"), []byte("{}"), DefaultRunInputOpts())
	if crash {
		t.Fatal("missing binary must not report crash")
	}
	if err == nil {
		t.Fatal("missing binary must return error (not CLEAN fail-open)")
	}
}

func TestRunInputDetailedLibFuzzerUsesFileOnce(t *testing.T) {
	// Fake cargo-fuzz/libFuzzer driver: marker in the script body triggers detection;
	// hang forever on empty argv (stdin mode), exit 0 when given a file + -runs=1.
	bin := writeBinScript(t, `#!/bin/sh
# SUMMARY: libFuzzer: timeout
if [ -n "$1" ] && [ "$2" = "-runs=1" ]; then
  cat "$1" >/dev/null
  exit 0
fi
sleep 30
exit 1
`)
	if !binaryLooksLikeLibFuzzer(bin) {
		t.Fatal("expected libFuzzer marker detection")
	}
	start := time.Now()
	crash, _, _, err := RunInputDetailed(context.Background(), bin, []byte("AAAA"), DefaultRunInputOpts())
	if err != nil {
		t.Fatal(err)
	}
	if crash {
		t.Fatal("fake libFuzzer one-shot must be CLEAN")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("libFuzzer one-shot took too long: %v", time.Since(start))
	}
}

func TestRunInputDetailedUBSANContinueKeepsClean(t *testing.T) {
	clang, err := exec.LookPath("clang")
	if err != nil {
		t.Skip("clang required")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "ub.c")
	if err := os.WriteFile(src, []byte(`
int main(void) {
	int *p = 0;
	int *q = p + 0;
	return q == 0 ? 0 : 1;
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "ub")
	cmd := exec.Command(clang, "-fsanitize=undefined", "-fno-omit-frame-pointer", "-g", "-O0", "-o", bin, src)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compile: %v\n%s", err, out)
	}

	crash, info, _, err := RunInputDetailed(context.Background(), bin, []byte("x"), DefaultRunInputOpts())
	if err != nil {
		t.Fatal(err)
	}
	if !crash || info.Class != "ubsan" || info.Security {
		t.Fatalf("halt_on_error=1 UBSan must classify as informational crash: crash=%v info=%+v", crash, info)
	}
	if trap := FormatHuntTrap(info); trap != "hunt_sanitizer:ubsan/null-deref" && !strings.HasPrefix(trap, "hunt_sanitizer:ubsan/") {
		t.Fatalf("trap=%q", trap)
	}

	opts := DefaultRunInputOpts()
	opts.UBSANContinue = true
	crash, info, _, err = RunInputDetailed(context.Background(), bin, []byte("x"), opts)
	if err != nil {
		t.Fatal(err)
	}
	if crash || info.Class != "" {
		t.Fatalf("coverage-prove UBSan continue must stay CLEAN: crash=%v info=%+v", crash, info)
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := wd
	for i := 0; i < 8; i++ {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	t.Fatal("go.mod not found")
	return ""
}
