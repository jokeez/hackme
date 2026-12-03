package fuzzupstream

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// persistE2EDriver has the same shape as the 63 real drivers: int main(void)
// reading stdin with fread. It overflows a heap buffer on exactly "BOOM" so a
// crash can be planted at a known position in a batch.
const persistE2EDriver = `#include <stdio.h>
#include <stdlib.h>
#include <string.h>
int main(void) {
	static char buf[65537];
	size_t n = fread(buf, 1, 65536, stdin);
	if (n == 0) return 0;
	buf[n] = '\0';
	if (n == 4 && memcmp(buf, "BOOM", 4) == 0) {
		char *h = malloc(8);
		memcpy(h, "0123456789ABCDEF", 16);
		int r = h[12];
		free(h);
		return r;
	}
	return 0;
}
`

func buildPersistE2E(t *testing.T) string {
	t.Helper()
	cc := ""
	for _, name := range []string{"afl-clang-fast", "clang", "gcc"} {
		if p, err := exec.LookPath(name); err == nil {
			cc = p
			break
		}
	}
	if cc == "" {
		t.Skip("no C compiler with sanitizer support on PATH")
	}
	dir := t.TempDir()
	drv := filepath.Join(dir, "drv.c")
	if err := os.WriteFile(drv, []byte(persistE2EDriver), 0o600); err != nil {
		t.Fatal(err)
	}
	wrapper := persistMainSource(repoRootForTest())
	if _, err := os.Stat(wrapper); err != nil {
		t.Skipf("persist wrapper not found: %v", err)
	}
	bin := filepath.Join(dir, "persist.bin")
	args := []string{
		"-fno-omit-frame-pointer", "-g", "-O1", "-fsanitize=address",
		"-Dmain=hackme_driver_once",
		"-o", bin, drv, wrapper,
	}
	out, err := exec.Command(cc, args...).CombinedOutput()
	if err != nil {
		t.Skipf("persist build unavailable here: %v (%s)", err, out)
	}
	return bin
}

func repoRootForTest() string {
	// the package sits at internal/fuzzupstream
	wd, err := os.Getwd()
	if err != nil {
		return "."
	}
	return filepath.Join(wd, "..", "..")
}

// The whole point of the ack protocol: a crash in the middle of a batch is
// attributed to the exact input, not to the batch.
func TestPersistentBatchAttributesTheCrashingInput(t *testing.T) {
	bin := buildPersistE2E(t)
	const n, plant = 300, 137
	inputs := make([][]byte, n)
	for i := range inputs {
		inputs[i] = []byte(fmt.Sprintf(`{"a":%d}`, i))
	}
	inputs[plant] = []byte("BOOM")

	// one batch at a time, so the planted index is the one under test
	res, err := RunBatchPersistent(context.Background(), bin, inputs[:MaxPersistBatch], RunInputOpts{MaxInput: 65536})
	if err != nil {
		t.Fatalf("batch: %v", err)
	}
	if res.Clean != plant {
		t.Fatalf("batch cleared %d inputs, want %d: the acks must stop at the crash", res.Clean, plant)
	}
	if res.Suspect != plant {
		t.Fatalf("suspect = %d, want %d", res.Suspect, plant)
	}
}

// A batch with nothing wrong in it must clear every input, or the hunt would
// re-run clean inputs one by one and lose the speedup it exists for.
func TestPersistentBatchClearsACleanBatch(t *testing.T) {
	bin := buildPersistE2E(t)
	inputs := make([][]byte, 128)
	for i := range inputs {
		inputs[i] = []byte(fmt.Sprintf(`{"ok":%d}`, i))
	}
	res, err := RunBatchPersistent(context.Background(), bin, inputs, RunInputOpts{MaxInput: 65536})
	if err != nil {
		t.Fatalf("batch: %v", err)
	}
	if res.Clean != len(inputs) || res.Suspect != -1 {
		t.Fatalf("clean=%d suspect=%d, want clean=%d suspect=-1", res.Clean, res.Suspect, len(inputs))
	}
}

// The failure mode worth guarding: a driver that does not read stdin compiles and
// runs fine in the wrapper and consumes nothing. Acking those inputs would report
// "did not crash" for inputs that were never tested, i.e. a fuzzer that checks
// nothing and calls the target CLEAN. The wrapper must notice and refuse.
const persistE2EIgnoresInput = `#include <stdio.h>
int main(void) { return 0; }
`

func TestPersistentBatchRefusesADriverThatIgnoresInput(t *testing.T) {
	cc := ""
	for _, name := range []string{"afl-clang-fast", "clang", "gcc"} {
		if p, err := exec.LookPath(name); err == nil {
			cc = p
			break
		}
	}
	if cc == "" {
		t.Skip("no C compiler on PATH")
	}
	wrapper := persistMainSource(repoRootForTest())
	if _, err := os.Stat(wrapper); err != nil {
		t.Skipf("persist wrapper not found: %v", err)
	}
	dir := t.TempDir()
	drv := filepath.Join(dir, "noread.c")
	if err := os.WriteFile(drv, []byte(persistE2EIgnoresInput), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "noread.bin")
	out, err := exec.Command(cc, "-g", "-O1", "-Dmain=hackme_driver_once", "-o", bin, drv, wrapper).CombinedOutput()
	if err != nil {
		t.Skipf("build unavailable here: %v (%s)", err, out)
	}
	_, err = RunBatchPersistent(context.Background(), bin, [][]byte{[]byte("abc"), []byte("def")}, RunInputOpts{MaxInput: 4096})
	if !errors.Is(err, ErrPersistDriverIgnoredInput) {
		t.Fatalf("got %v, want ErrPersistDriverIgnoredInput: a driver that reads nothing must not have its inputs reported clean", err)
	}
}

// A target too slow to work through a batch inside the wall must stop batching,
// not keep handing back an unfinished input as a suspect. Carrying on would burn
// the full wall on every batch and finish slower than one process per input, and
// the one-shot replay of each false suspect would be pure waste.
const persistE2ESlow = `#include <stdio.h>
#include <unistd.h>
int main(void) {
	static char buf[65537];
	size_t n = fread(buf, 1, 65536, stdin);
	if (n == 0) return 0;
	sleep(30);
	return 0;
}
`

func TestPersistentBatchStopsOnATargetTooSlowToBatch(t *testing.T) {
	cc := ""
	for _, name := range []string{"afl-clang-fast", "clang", "gcc"} {
		if p, err := exec.LookPath(name); err == nil {
			cc = p
			break
		}
	}
	if cc == "" {
		t.Skip("no C compiler on PATH")
	}
	wrapper := persistMainSource(repoRootForTest())
	if _, err := os.Stat(wrapper); err != nil {
		t.Skipf("persist wrapper not found: %v", err)
	}
	dir := t.TempDir()
	drv := filepath.Join(dir, "slow.c")
	if err := os.WriteFile(drv, []byte(persistE2ESlow), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "slow.bin")
	out, err := exec.Command(cc, "-g", "-O1", "-Dmain=hackme_driver_once", "-o", bin, drv, wrapper).CombinedOutput()
	if err != nil {
		t.Skipf("build unavailable here: %v (%s)", err, out)
	}
	// one input, so the wall is the 8s one-shot budget plus a slice: well under
	// the driver's 30s sleep
	_, err = RunBatchPersistent(context.Background(), bin, [][]byte{[]byte("abc")}, RunInputOpts{MaxInput: 4096})
	if !errors.Is(err, ErrPersistBatchTimeout) {
		t.Fatalf("got %v, want ErrPersistBatchTimeout", err)
	}
}

// LeakSanitizer reports at process exit, not during an input, so a leaking driver
// acks every input in the batch and only then fails. An earlier draft ignored that
// exit code and reported all inputs clean, which would have meant batch mode found
// no leaks at all while the one-shot path classifies the same report as an lsan
// crash.
//
// This fixture simulates the exit-time report with an atexit handler rather than a
// real leak: a toy leak is unreliable to detect here (clang at -O1 elides an
// allocation nothing observes, and LeakSanitizer scans the stack conservatively so
// a dead pointer slot keeps the block reachable). What is under test is this
// package's handling - acked everything, non-zero exit, sanitizer text on stderr -
// not LeakSanitizer itself.
const persistE2EExitFinding = `#include <stdio.h>
#include <stdlib.h>
#include <unistd.h>

static void report_at_exit(void) {
	fputs("==1234==ERROR: LeakSanitizer: detected memory leaks\n", stderr);
	fputs("Direct leak of 4096 byte(s) in 1 object(s) allocated from:\n", stderr);
	fflush(stderr);
	_exit(23);
}

int main(void) {
	static int armed;
	static char buf[65537];
	size_t n = fread(buf, 1, 65536, stdin);
	if (n == 0) return 0;
	if (!armed) {
		armed = 1;
		atexit(report_at_exit);
	}
	return 0;
}
`

func TestPersistentBatchRefusesAnExitTimeFinding(t *testing.T) {
	cc := ""
	for _, name := range []string{"afl-clang-fast", "clang", "gcc"} {
		if p, err := exec.LookPath(name); err == nil {
			cc = p
			break
		}
	}
	if cc == "" {
		t.Skip("no C compiler on PATH")
	}
	wrapper := persistMainSource(repoRootForTest())
	if _, err := os.Stat(wrapper); err != nil {
		t.Skipf("persist wrapper not found: %v", err)
	}
	dir := t.TempDir()
	drv := filepath.Join(dir, "exitfinding.c")
	if err := os.WriteFile(drv, []byte(persistE2EExitFinding), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "exitfinding.bin")
	out, err := exec.Command(cc, "-g", "-O1", "-Dmain=hackme_driver_once", "-o", bin, drv, wrapper).CombinedOutput()
	if err != nil {
		t.Skipf("build unavailable here: %v (%s)", err, out)
	}
	inputs := [][]byte{[]byte("aa"), []byte("bb"), []byte("cc")}
	res, err := RunBatchPersistent(context.Background(), bin, inputs, RunInputOpts{
		MaxInput:    4096,
		DetectLeaks: true,
	})
	if !errors.Is(err, ErrPersistExitFinding) {
		t.Fatalf("got (%+v, %v), want ErrPersistExitFinding: a batch that exits with a sanitizer report must not report its inputs clean", res, err)
	}
}
