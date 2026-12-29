package hunt

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLibFuzzerFleetSeedAndReload(t *testing.T) {
	if libFuzzerSeedFlag(0) != "" {
		t.Fatal("zero seed must stay random")
	}
	if libFuzzerSeedFlag(1) != "-seed=1" {
		t.Fatalf("seed flag %q", libFuzzerSeedFlag(1))
	}
	if libFuzzerSeedFlag(2) == libFuzzerSeedFlag(4) {
		t.Fatal("distinct shards collapsed to one seed")
	}
	if libFuzzerReloadSec(90) != 0 || libFuzzerReloadSec(120) != 5 {
		t.Fatalf("reload 90=%d 120=%d", libFuzzerReloadSec(90), libFuzzerReloadSec(120))
	}
}

// TestLibFuzzerLiveReloadOmitsFork is the argv the catalog pull actually
// starts. Pool walls are 300/360/600, all of which otherwise pass -fork.
// Fork mode never re-reads the live corpus, so a mid-wall seed needs one
// process and -reload. A wall that does not pull keeps -fork.
func TestLibFuzzerLiveReloadOmitsFork(t *testing.T) {
	t.Setenv("HACKME_HUNT_LF_FORK", "")
	// Lite/standard/heavy are the pool walls (300/360/600). Each one otherwise
	// passes -fork, which is the schedule this test keeps for a local wall.
	walls := []int{PoolEngineLeaseSecLite, PoolEngineLeaseSecStandard, PoolEngineLeaseSecHeavy}
	for _, wall := range walls {
		for _, stdin := range []bool{false, true} {
			argv := strings.Join(libFuzzerWallArgs("/tmp/c", "/tmp/c/crash-", wall, 0, "", stdin, true), " ")
			if strings.Contains(argv, "-fork=") || !strings.Contains(argv, "-reload=5") || !strings.Contains(argv, "-rss_limit_mb=2048") {
				t.Fatalf("wall %d stdin %v live argv: %s", wall, stdin, argv)
			}
			if !strings.HasPrefix(argv, "/tmp/c ") {
				t.Fatalf("corpus dir is not the output corpus: %s", argv)
			}
			plain := strings.Join(libFuzzerWallArgs("/tmp/c", "/tmp/c/crash-", wall, 0, "", stdin, false), " ")
			wantFork := libFuzzerSessionForkJobs(wall, stdin)
			if !strings.Contains(plain, fmt.Sprintf("-fork=%d", wantFork)) || strings.Contains(plain, "-reload=") {
				t.Fatalf("wall %d stdin %v no-pull argv: %s", wall, stdin, plain)
			}
		}
	}
	// An explicit fork override must not put -fork back on a live pull.
	t.Setenv("HACKME_HUNT_LF_FORK", "4")
	over := strings.Join(libFuzzerWallArgs("/tmp/c", "/tmp/c/crash-", 300, 0, "", false, true), " ")
	if strings.Contains(over, "-fork=") || !strings.Contains(over, "-reload=5") {
		t.Fatalf("override still forked: %s", over)
	}
	kept := strings.Join(libFuzzerWallArgs("/tmp/c", "/tmp/c/crash-", 300, 0, "", false, false), " ")
	if !strings.Contains(kept, "-fork=4") || strings.Contains(kept, "-reload=") {
		t.Fatalf("no-pull override: %s", kept)
	}
	// Below 120s a pull is not started, so fork stays and -reload stays off.
	short := strings.Join(libFuzzerWallArgs("/tmp/c", "/tmp/c/crash-", 90, 0, "", false, true), " ")
	if strings.Contains(short, "-reload=") || !strings.Contains(short, "-fork=4") {
		t.Fatalf("short pull argv: %s", short)
	}
}

// TestLibFuzzerReloadExecutesMidRunSeed runs the clang 18 libFuzzer this tree
// links. A unit written after INITED, under the name InstallEngineSeedFiles
// uses, must be executed. The token is random so a memcmp interceptor cannot
// invent it from the binary. The run stays under 20s.
func TestNoteLibFuzzerReloadAdvancesMtime(t *testing.T) {
	dir := t.TempDir()
	seed := filepath.Join(dir, "claim-seed-abc.bin")
	if err := os.WriteFile(seed, []byte("peer"), 0o644); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-2 * time.Second)
	if err := os.Chtimes(seed, past, past); err != nil {
		t.Fatal(err)
	}
	if err := noteLibFuzzerReload(dir); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(seed)
	if err != nil {
		t.Fatal(err)
	}
	if !st.ModTime().After(past) {
		t.Fatalf("claim seed mtime %s did not move", st.ModTime())
	}
	other := filepath.Join(dir, "fuzzer-owned")
	if err := os.WriteFile(other, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(other, past, past); err != nil {
		t.Fatal(err)
	}
	if err := noteLibFuzzerReload(dir); err != nil {
		t.Fatal(err)
	}
	st, err = os.Stat(other)
	if err != nil {
		t.Fatal(err)
	}
	if !st.ModTime().Equal(past) && st.ModTime().After(past.Add(time.Second)) {
		t.Fatalf("fuzzer-owned file was restamped: %s", st.ModTime())
	}
}

func TestNoteLibFuzzerReloadCapsFutureStampAndSkipsSymlink(t *testing.T) {
	dir := t.TempDir()
	seed := filepath.Join(dir, "claim-seed-abc.bin")
	if err := os.WriteFile(seed, []byte("peer"), 0o644); err != nil {
		t.Fatal(err)
	}
	hostile := time.Now().Add(time.Hour)
	if err := os.Chtimes(dir, hostile, hostile); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "not-a-seed")
	if err := os.WriteFile(target, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(target, past, past); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "claim-seed-link.bin")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := noteLibFuzzerReload(dir); err != nil {
		t.Fatal(err)
	}
	ceiling := time.Now().Add(2 * time.Second)
	for _, path := range []string{dir, seed} {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if st.ModTime().After(ceiling) {
			t.Fatalf("%s mtime %s followed a future directory stamp", path, st.ModTime())
		}
	}
	st, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if st.ModTime().After(past.Add(time.Second)) {
		t.Fatalf("symlink claim-seed was followed: target mtime %s", st.ModTime())
	}
}

// libFuzzer skips a file whose mtime is strictly older than the directory epoch.
// now+1 on the directory hides a unit written in the current second. Claim seeds
// stamped to that same second are still loaded.
func TestReloadEpochDoesNotHideSameSecondUnit(t *testing.T) {
	now := time.Unix(1_700_000_100, 400_000_000)
	dirEpoch, seedStamp := reloadStamps(now)
	unit := now.Truncate(time.Second)
	if dirEpoch.After(unit) {
		t.Fatalf("directory epoch %s is ahead of a same-second unit %s", dirEpoch, unit)
	}
	if !libFuzzerReloadWouldLoad(unit, dirEpoch) {
		t.Fatal("same-second fuzzer unit would be skipped")
	}
	if !libFuzzerReloadWouldLoad(seedStamp, dirEpoch) {
		t.Fatal("claim seed would be skipped")
	}
	if libFuzzerReloadWouldLoad(unit, dirEpoch.Add(time.Second)) {
		t.Fatal("premise: a now+1 directory epoch should hide the unit")
	}
}

func TestNoteLibFuzzerReloadDoesNotAdvancePastFreshUnit(t *testing.T) {
	dir := t.TempDir()
	unit := filepath.Join(dir, "fuzzer-owned")
	if err := os.WriteFile(unit, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	seed := filepath.Join(dir, "claim-seed-abc.bin")
	if err := os.WriteFile(seed, []byte("peer"), 0o644); err != nil {
		t.Fatal(err)
	}
	var dst, ust, sst os.FileInfo
	for attempt := 0; attempt < 3; attempt++ {
		want, _ := reloadStamps(time.Now())
		if err := os.Chtimes(unit, want, want); err != nil {
			t.Fatal(err)
		}
		if err := noteLibFuzzerReload(dir); err != nil {
			t.Fatal(err)
		}
		var err error
		dst, err = os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		ust, err = os.Stat(unit)
		if err != nil {
			t.Fatal(err)
		}
		sst, err = os.Stat(seed)
		if err != nil {
			t.Fatal(err)
		}
		if !dst.ModTime().Truncate(time.Second).After(want) {
			break
		}
		if attempt == 2 {
			t.Fatalf("dir %s stayed ahead of the current second %s", dst.ModTime(), want)
		}
	}
	if !libFuzzerReloadWouldLoad(ust.ModTime(), dst.ModTime()) {
		t.Fatalf("fuzzer unit %s hidden by dir %s", ust.ModTime(), dst.ModTime())
	}
	if !libFuzzerReloadWouldLoad(sst.ModTime(), dst.ModTime()) {
		t.Fatalf("claim seed %s hidden by dir %s", sst.ModTime(), dst.ModTime())
	}
}

func TestFastLibFuzzerDeathStopsDespiteExecs(t *testing.T) {
	stalls := 0
	stop := false
	for i := 0; i < 2; i++ {
		stalls, stop = noteFastLibFuzzerDeath(stalls, 1000, 0, 1200*time.Millisecond)
		if stop {
			t.Fatalf("stopped after %d fast deaths", i+1)
		}
	}
	stalls, stop = noteFastLibFuzzerDeath(stalls, 4000, 0, 1200*time.Millisecond)
	if stalls != 3 || !stop {
		t.Fatalf("three ~1.2s deaths with execs>=10 and moved=0: stalls=%d stop=%v", stalls, stop)
	}
	stalls, stop = noteFastLibFuzzerDeath(0, 10, 0, 2500*time.Millisecond)
	if stalls != 1 || stop {
		t.Fatalf("a death just over two seconds must still count: stalls=%d stop=%v", stalls, stop)
	}
	stalls, stop = noteFastLibFuzzerDeath(2, 0, 5, 5*time.Second)
	if stalls != 0 || stop {
		t.Fatalf("a life that ran must reset the streak: stalls=%d stop=%v", stalls, stop)
	}
}

func TestLibFuzzerReloadExecutesMidRunSeed(t *testing.T) {
	clang, err := exec.LookPath("clang")
	if err != nil {
		t.Skip("clang required")
	}
	token := reloadToken()
	dir := t.TempDir()
	src := filepath.Join(dir, "reload.c")
	// The filter constant is not the token. libFuzzer's cmp interceptor can
	// satisfy the filter with other bytes; only a reload of this file has the token.
	body := `#include <stddef.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
static uint32_t mix(const uint8_t *p, size_t n) {
  uint32_t h = 2166136261u;
  for (size_t i = 0; i < n; i++) { h ^= p[i]; h *= 16777619u; }
  return h;
}
int LLVMFuzzerTestOneInput(const uint8_t *Data, size_t Size) {
  if (Size != 32 || (mix(Data, 32) & 0xffff) != 0x3c91) return 0;
  const char *path = getenv("HUNT_RELOAD_MARKER");
  if (!path) return 0;
  FILE *f = fopen(path, "a");
  if (!f) return 0;
  for (size_t i = 0; i < Size; i++) fprintf(f, "%02x", Data[i]);
  fputc('\n', f);
  fclose(f);
  return 0;
}
`
	if err := os.WriteFile(src, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "reload-fuzzer")
	compileFixture(t, clang, bin, []string{"-fsanitize=fuzzer", "-O1", "-g0", "-o", bin, src})
	corpus := filepath.Join(dir, "corpus")
	if err := os.MkdirAll(corpus, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corpus, "seed"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "marker")
	logPath := filepath.Join(dir, "lf.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	cmd := exec.Command(bin, corpus,
		"-max_total_time=12",
		"-reload=1",
		"-verbosity=2",
		"-timeout=2",
		"-rss_limit_mb=512",
		"-detect_leaks=0",
		"-len_control=0",
		"-max_len=32",
	)
	cmd.Dir = dir
	cmd.Env = append(sanitizerEnv(nil), "HUNT_RELOAD_MARKER="+marker)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}()
	// 15s covers startup, one extra second so the corpus directory mtime moves
	// past libFuzzer's second-resolution epoch, and a reload tick.
	deadline := time.Now().Add(15 * time.Second)
	if !waitForFileSubstr(t, logPath, "INITED", deadline) {
		t.Fatalf("libFuzzer did not reach INITED\n%s", tailFile(logPath, 2000))
	}
	want := hex.EncodeToString(token)
	if fileContains(marker, want) {
		t.Fatal("token was already executed before the mid-run write")
	}
	// This target stops writing corpus files within a second. Wait that
	// out so the stamp is not immediately replaced by a fuzzer-owned create.
	time.Sleep(2 * time.Second)
	n, err := InstallEngineSeedFiles(corpus, [][]byte{token})
	if err != nil || n != 1 {
		t.Fatalf("install seed n=%d err=%v", n, err)
	}
	// Same helper the pull loop uses. Without it, a file written in the
	// same second as the last scan is skipped for the rest of the run.
	if err := noteLibFuzzerReload(corpus); err != nil {
		t.Fatal(err)
	}
	if !waitForFileSubstr(t, marker, want, deadline) {
		var names []string
		ents, _ := os.ReadDir(corpus)
		for _, e := range ents {
			names = append(names, e.Name())
		}
		t.Fatalf("mid-run seed was not executed token=%s corpus=%v marker=%q\n%s", want, names, tailFile(marker, 400), tailFile(logPath, 2500))
	}
}

func reloadToken() []byte {
	token := make([]byte, 32)
	for {
		if _, err := rand.Read(token); err != nil {
			panic(err)
		}
		if reloadMix(token)&0xffff == 0x3c91 {
			return token
		}
	}
}

func reloadMix(b []byte) uint32 {
	h := uint32(2166136261)
	for _, c := range b {
		h ^= uint32(c)
		h *= 16777619
	}
	return h
}

func fileContains(path, needle string) bool {
	b, err := os.ReadFile(path)
	return err == nil && strings.Contains(string(b), needle)
}

func waitForFileSubstr(t *testing.T, path, needle string, deadline time.Time) bool {
	t.Helper()
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(path)
		if err == nil && strings.Contains(string(b), needle) {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

func tailFile(path string, n int) string {
	f, err := os.Open(path)
	if err != nil {
		return err.Error()
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err.Error()
	}
	start := int64(0)
	if st.Size() > int64(n) {
		start = st.Size() - int64(n)
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return err.Error()
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return err.Error()
	}
	return string(b)
}

func TestPoolVsLocalInProcessBreakEven(t *testing.T) {
	// Same corpus argv shape. Pool heavy wall vs one local overnight process.
	// Numbers come from the flags, not from a fabricated exec count.
	wall := PoolEngineLeaseSecHeavy
	forks := libFuzzerSessionForkJobs(wall, false)
	localSec := LocalOvernightTimeLimitSec("hunt_heavy")
	pool := strings.Join(libFuzzerSessionArgs("/tmp/c", "/tmp/c/crash-", wall, 0, "", forks), " ")
	local := strings.Join(libFuzzerSessionArgs("/tmp/c", "/tmp/c/crash-", localSec, 0, "", 1), " ")
	if !strings.Contains(pool, fmt.Sprintf("-max_total_time=%d", wall)) || !strings.Contains(pool, "-fork=3") || !strings.Contains(pool, "-len_control=0") || !strings.Contains(pool, "-ignore_crashes=1") || !strings.Contains(pool, "-reduce_inputs=0") {
		t.Fatalf("pool heavy argv=%s", pool)
	}
	if strings.Contains(local, "-fork=") || strings.Contains(local, "-len_control=0") || !strings.Contains(local, "-max_total_time=43200") || !strings.Contains(local, "-timeout=25") {
		t.Fatalf("local overnight argv=%s", local)
	}
	// Job-seconds: one local overnight process vs wall x forks per shard. Derived from
	// the constants so a wall change reports the new break-even instead of failing on a
	// frozen number — a longer wall is supposed to lower it.
	ceilDiv := func(num, den int) int { return (num + den - 1) / den } // matches the helper
	wantHeavy := ceilDiv(localSec, wall*forks)
	if got := InProcessShardsToMatchLocal(wall, forks, localSec, 1); got != wantHeavy {
		t.Fatalf("heavy break-even=%d want %d", got, wantHeavy)
	}
	stdWall := PoolEngineLeaseSecStandard
	stdForks := libFuzzerSessionForkJobs(stdWall, false)
	stdLocal := LocalOvernightTimeLimitSec("hunt_standard")
	wantStd := ceilDiv(stdLocal, stdWall*stdForks)
	if got := InProcessShardsToMatchLocal(stdWall, stdForks, stdLocal, 1); got != wantStd {
		t.Fatalf("standard break-even=%d want %d", got, wantStd)
	}
	liteWall := PoolEngineLeaseSecLite
	liteForks := libFuzzerSessionForkJobs(liteWall, false)
	liteLocal := LocalOvernightTimeLimitSec("hunt_lite")
	wantLite := ceilDiv(liteLocal, liteWall*liteForks)
	if got := InProcessShardsToMatchLocal(liteWall, liteForks, liteLocal, 1); got != wantLite {
		t.Fatalf("lite break-even=%d want %d", got, wantLite)
	}
	// Stdin heavy stays at 2 jobs. Do not plug that into the in-process formula
	// and call it a win: the exec rate is a different class.
	if got := libFuzzerSessionForkJobs(wall, true); got != 2 {
		t.Fatalf("stdin heavy fork=%d", got)
	}
}

func TestLibFuzzerDriverPlan(t *testing.T) {
	t.Setenv("HACKME_REPO_ROOT", "")
	root := RepoRoot()
	// jsmn has no hand-written harness and used to fall to the fork wrapper for that
	// reason alone. It now runs in-process built from its own catalog stdin driver:
	// the wrapper costs two orders of magnitude and leaves libFuzzer instrumenting
	// itself rather than the target (zlib, measured: 92 -> 17,627 exec/s, 7 -> 263
	// edges). The dedicated-harness assertion stays, because it is the driver and not
	// a dedicated harness that enables the rail here.
	if in, reason := libFuzzerDriverPlan(root, "jsmn", false, false); !in || reason != "catalog" {
		t.Fatalf("jsmn in=%v reason=%s", in, reason)
	}
	if DedicatedLibFuzzerHarness(root, "jsmn") != "" {
		t.Fatal("jsmn has no dedicated LLVMFuzzerTestOneInput harness; the in-process rail must come from its stdin driver")
	}
	// An id with no driver on disk has nothing to build in-process and keeps the wrapper.
	if in, reason := libFuzzerDriverPlan(root, "no-such-target-id", false, false); in || reason != "stdin" {
		t.Fatalf("unknown id in=%v reason=%s", in, reason)
	}
	if in, reason := libFuzzerDriverPlan(root, "cjson", false, false); !in || reason != "catalog" {
		t.Fatalf("cjson in=%v reason=%s", in, reason)
	}
	if in, reason := libFuzzerDriverPlan(root, "jsmn", false, true); !in || reason != "published" {
		t.Fatalf("published ELF in=%v reason=%s", in, reason)
	}
	if in, reason := libFuzzerDriverPlan(root, "jsmn", true, false); !in || reason != "inventory" {
		t.Fatalf("inventory in=%v reason=%s", in, reason)
	}
	if catalogInProcessBinUsable("", "", nil) || catalogInProcessBinUsable("/no/such", "/stdin", nil) {
		t.Fatal("missing or stdin-paired bin must stay on the exec driver")
	}
	stub := filepath.Join(t.TempDir(), "stub")
	if err := os.WriteFile(stub, []byte("stdin_subprocess_libfuzzer.c"), 0o755); err != nil {
		t.Fatal(err)
	}
	if catalogInProcessBinUsable(stub, "", nil) {
		t.Fatal("subprocess stub must not count as in-process")
	}
	link := filepath.Join(t.TempDir(), "via-link")
	if err := os.Symlink(stub, link); err != nil {
		t.Fatal(err)
	}
	if catalogInProcessBinUsable(link, "", nil) {
		t.Fatal("symlink must not be selected as the in-process target")
	}
}

func TestBuildLibFuzzerImportReusesDedicatedCacheWithoutClang(t *testing.T) {
	root := t.TempDir()
	id := "cjson"
	harnessDir := filepath.Join(root, "tasks", "sources", "fuzz", "benchmark")
	if err := os.MkdirAll(harnessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(harnessDir, id+"_libfuzzer.c"), []byte("int LLVMFuzzerTestOneInput(){return 0;}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := LibFuzzerImportBinPath(root, id)
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("dedicated-catalog-bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin+".kind", []byte("dedicated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	got, stdin, err := BuildLibFuzzerImport(context.Background(), root, id)
	if err != nil {
		t.Fatal(err)
	}
	if got != bin || stdin != "" {
		t.Fatalf("bin=%s stdin=%s", got, stdin)
	}
	outside := filepath.Join(root, "outside")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(bin); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, bin); err != nil {
		t.Fatal(err)
	}
	if libFuzzerCacheMatchesClone(root, id, bin) {
		t.Fatal("a cache with no clone rev must not count as current")
	}
	if _, _, err := BuildLibFuzzerImport(context.Background(), root, id); err == nil {
		t.Fatal("symlink cache bin must not skip clang")
	}
	body, err := os.ReadFile(outside)
	if err != nil || string(body) != "secret" {
		t.Fatalf("symlink followed: %q err=%v", body, err)
	}
}

func TestLibFuzzerUBSANOptionsLeaseWallContinues(t *testing.T) {
	short := LibFuzzerUBSANOptions(360)
	if !strings.Contains(short, "halt_on_error=0") {
		t.Fatalf("lease wall must not abort on UB: %s", short)
	}
	long := LibFuzzerUBSANOptions(3600)
	if !strings.Contains(long, "halt_on_error=1") {
		t.Fatalf("long wall must still halt on UB: %s", long)
	}
}

func TestLibFuzzerASANOptionsCrashPath(t *testing.T) {
	for _, part := range []string{
		"abort_on_error=1", "halt_on_error=1", "symbolize=0",
		"detect_leaks=0", "allocator_may_return_null=1",
	} {
		if !strings.Contains(LibFuzzerASANOptions, part) {
			t.Fatalf("session asan missing %s: %s", part, LibFuzzerASANOptions)
		}
	}
	if strings.Contains(LibFuzzerASANOptions, "detect_leaks=1") || strings.Contains(LibFuzzerASANOptions, "abort_on_error=0") {
		t.Fatalf("session asan must abort and ignore leaks: %s", LibFuzzerASANOptions)
	}
	for _, part := range []string{"abort_on_error=0", "halt_on_error=0", "detect_leaks=0", "symbolize=0", "allocator_may_return_null=1"} {
		if !strings.Contains(ShowmapASANOptions, part) {
			t.Fatalf("showmap asan missing %s: %s", part, ShowmapASANOptions)
		}
	}
	if strings.Contains(ShowmapASANOptions, "abort_on_error=1") || strings.Contains(ShowmapASANOptions, "detect_leaks=1") {
		t.Fatalf("showmap must stay non-abort: %s", ShowmapASANOptions)
	}
}

func TestLibFuzzerSessionArgsDeeperOnLongWall(t *testing.T) {
	short := libFuzzerSessionArgs("/tmp/c", "/tmp/c/crash-", 90, 0, "", 1)
	long := libFuzzerSessionArgs("/tmp/c", "/tmp/c/crash-", 180, 0, "/tmp/c/libfuzzer.dict", 2)
	joinedShort := strings.Join(short, " ")
	joinedLong := strings.Join(long, " ")
	if !strings.Contains(joinedShort, "-mutate_depth=8") || !strings.Contains(joinedShort, "-entropic=1") || !strings.Contains(joinedShort, "-use_value_profile=1") || !strings.Contains(joinedShort, "-len_control=0") || !strings.Contains(joinedShort, "-detect_leaks=0") || !strings.Contains(joinedShort, "-timeout=5") || !strings.Contains(joinedShort, "-ignore_crashes=1") || !strings.Contains(joinedShort, "-reduce_inputs=0") {
		t.Fatalf("short args=%v", short)
	}
	if strings.Contains(joinedShort, "-fork=") {
		t.Fatalf("short wall must stay single-process: %v", short)
	}
	if !strings.Contains(joinedLong, "-mutate_depth=16") || !strings.Contains(joinedLong, "-dict=/tmp/c/libfuzzer.dict") || !strings.Contains(joinedLong, "-fork=2") || !strings.Contains(joinedLong, "-rss_limit_mb=1024") || !strings.Contains(joinedLong, "-timeout=10") || !strings.Contains(joinedLong, "-reduce_inputs=0") {
		t.Fatalf("long args=%v", long)
	}
	heavy := strings.Join(libFuzzerSessionArgs("/tmp/c", "/tmp/c/crash-", 300, 0, "", 1), " ")
	if !strings.Contains(heavy, "-mutate_depth=20") || !strings.Contains(heavy, "-timeout=10") || !strings.Contains(heavy, "-reduce_inputs=0") {
		t.Fatalf("heavy=%s", heavy)
	}
	heavyFork := strings.Join(libFuzzerSessionArgs("/tmp/c", "/tmp/c/crash-", 300, 0, "", 3), " ")
	if !strings.Contains(heavyFork, "-fork=3") || !strings.Contains(heavyFork, "-reduce_inputs=0") || !strings.Contains(heavyFork, "-rss_limit_mb=768") {
		t.Fatalf("in-process heavy fork=%s", heavyFork)
	}
	leaseEdge := strings.Join(libFuzzerSessionArgs("/tmp/c", "/tmp/c/crash-", 600, 0, "", 1), " ")
	if !strings.Contains(leaseEdge, "-reduce_inputs=0") || !strings.Contains(leaseEdge, "-len_control=0") {
		t.Fatalf("600s lease=%s", leaseEdge)
	}
	overnight := strings.Join(libFuzzerSessionArgs("/tmp/c", "/tmp/c/crash-", 3600, 0, "", 1), " ")
	if strings.Contains(overnight, "-len_control=0") || strings.Contains(overnight, "-ignore_crashes=1") || strings.Contains(overnight, "-reduce_inputs=0") || !strings.Contains(overnight, "-timeout=25") {
		t.Fatalf("overnight should keep length ramp, input reduction, and stop on crash: %s", overnight)
	}
	if libFuzzerTuneForWall(120) != 12 {
		t.Fatalf("mid depth=%d", libFuzzerTuneForWall(120))
	}
}

func TestLibFuzzerWallAtMost600KeepsLeaseFlags(t *testing.T) {
	t.Setenv("HACKME_HUNT_LF_FORK", "")
	cases := []struct {
		wall, fork, stdinFork, timeout, depth int
		leaseFlags                            bool
	}{
		{179, 1, 1, 5, 12, true},
		{180, 2, 2, 10, 16, true},
		{240, 2, 2, 10, 16, true},
		{299, 2, 2, 10, 16, true},
		{300, 3, 2, 10, 20, true},
		{600, 3, 2, 10, 20, true},
		{601, 3, 2, 25, 20, false},
	}
	for _, tc := range cases {
		if got := libFuzzerForkJobs(tc.wall); got != tc.fork {
			t.Fatalf("wall %d fork=%d want %d", tc.wall, got, tc.fork)
		}
		if got := libFuzzerSessionForkJobs(tc.wall, false); got != tc.fork {
			t.Fatalf("wall %d in-process fork=%d want %d", tc.wall, got, tc.fork)
		}
		if got := libFuzzerSessionForkJobs(tc.wall, true); got != tc.stdinFork {
			t.Fatalf("wall %d stdin fork=%d want %d", tc.wall, got, tc.stdinFork)
		}
		if got := libFuzzerUnitTimeoutSec(tc.wall); got != tc.timeout {
			t.Fatalf("wall %d timeout=%d want %d", tc.wall, got, tc.timeout)
		}
		if got := libFuzzerTuneForWall(tc.wall); got != tc.depth {
			t.Fatalf("wall %d mutate_depth=%d want %d", tc.wall, got, tc.depth)
		}
		argv := strings.Join(libFuzzerSessionArgs("/tmp/c", "/tmp/c/crash-", tc.wall, 0, "", libFuzzerSessionForkJobs(tc.wall, false)), " ")
		stdin := strings.Join(libFuzzerSessionArgs("/tmp/c", "/tmp/c/crash-", tc.wall, 0, "", libFuzzerSessionForkJobs(tc.wall, true)), " ")
		for _, flag := range []string{"-len_control=0", "-ignore_crashes=1", "-reduce_inputs=0"} {
			if tc.leaseFlags && !strings.Contains(argv, flag) {
				t.Fatalf("wall %d missing %s: %s", tc.wall, flag, argv)
			}
			if !tc.leaseFlags && strings.Contains(argv, flag) {
				t.Fatalf("wall %d kept %s: %s", tc.wall, flag, argv)
			}
		}
		// Leak hunting is wall-gated: a short wall protects the merge window, a
		// standard/heavy wall (>=180s) has the budget and a leak is a payable finding.
		// Measured on the selftest target: no leak present costs nothing, and the run
		// that hit one gave up about a third of its execs for the whole class.
		wantLeaks := "-detect_leaks=0"
		if tc.wall >= 180 {
			wantLeaks = "-detect_leaks=1"
		}
		if !strings.Contains(argv, wantLeaks) {
			t.Fatalf("wall %d missing %s: %s", tc.wall, wantLeaks, argv)
		}
		if !strings.Contains(argv, fmt.Sprintf("-timeout=%d", tc.timeout)) || !strings.Contains(argv, fmt.Sprintf("-mutate_depth=%d", tc.depth)) {
			t.Fatalf("wall %d argv=%s", tc.wall, argv)
		}
		if tc.fork > 1 && !strings.Contains(argv, fmt.Sprintf("-fork=%d", tc.fork)) {
			t.Fatalf("wall %d argv=%s", tc.wall, argv)
		}
		if tc.fork == 1 && strings.Contains(argv, "-fork=") {
			t.Fatalf("wall %d single-process argv=%s", tc.wall, argv)
		}
		if strings.Contains(stdin, "-fork=3") {
			t.Fatalf("wall %d stdin argv forked 3: %s", tc.wall, stdin)
		}
		if tc.stdinFork > 1 && !strings.Contains(stdin, fmt.Sprintf("-fork=%d", tc.stdinFork)) {
			t.Fatalf("wall %d stdin argv=%s", tc.wall, stdin)
		}
	}
}

func TestLibFuzzerForkJobs(t *testing.T) {
	t.Setenv("HACKME_HUNT_LF_FORK", "")
	if libFuzzerForkJobs(90) != 1 || libFuzzerForkJobs(180) != 2 || libFuzzerForkJobs(300) != 3 {
		t.Fatalf("auto fork 90=%d 180=%d 300=%d", libFuzzerForkJobs(90), libFuzzerForkJobs(180), libFuzzerForkJobs(300))
	}
	t.Setenv("HACKME_HUNT_LF_FORK", "4")
	if libFuzzerForkJobs(30) != 4 {
		t.Fatalf("override=%d", libFuzzerForkJobs(30))
	}
	t.Setenv("HACKME_HUNT_LF_FORK", "99")
	if libFuzzerForkJobs(30) != 4 {
		t.Fatalf("cap=%d", libFuzzerForkJobs(30))
	}
	t.Setenv("HACKME_HUNT_LF_FORK", "0")
	if libFuzzerForkJobs(180) != 1 {
		t.Fatalf("zero=%d", libFuzzerForkJobs(180))
	}
}

func TestLibFuzzerSessionForkJobsStdinCap(t *testing.T) {
	t.Setenv("HACKME_HUNT_LF_FORK", "")
	if libFuzzerSessionForkJobs(300, false) != 3 || libFuzzerSessionForkJobs(180, false) != 2 || libFuzzerSessionForkJobs(90, false) != 1 {
		t.Fatalf("in-process 300=%d 180=%d 90=%d", libFuzzerSessionForkJobs(300, false), libFuzzerSessionForkJobs(180, false), libFuzzerSessionForkJobs(90, false))
	}
	if libFuzzerSessionForkJobs(300, true) != 2 || libFuzzerSessionForkJobs(180, true) != 2 || libFuzzerSessionForkJobs(90, true) != 1 {
		t.Fatalf("stdin 300=%d 180=%d 90=%d", libFuzzerSessionForkJobs(300, true), libFuzzerSessionForkJobs(180, true), libFuzzerSessionForkJobs(90, true))
	}
	t.Setenv("HACKME_HUNT_LF_FORK", "4")
	if libFuzzerSessionForkJobs(300, false) != 4 {
		t.Fatalf("in-process override=%d", libFuzzerSessionForkJobs(300, false))
	}
	if libFuzzerSessionForkJobs(300, true) != 2 {
		t.Fatalf("stdin override must stay capped at 2, got %d", libFuzzerSessionForkJobs(300, true))
	}
	t.Setenv("HACKME_HUNT_LF_FORK", "1")
	if libFuzzerSessionForkJobs(300, true) != 1 {
		t.Fatalf("stdin explicit 1=%d", libFuzzerSessionForkJobs(300, true))
	}
}

func TestLibFuzzerExecutedUnits(t *testing.T) {
	stat := "INFO: seed\nstat::number_of_executed_units: 17\nstat::new_units_added: 2\n"
	if got := libFuzzerExecutedUnits(stat); got != 17 {
		t.Fatalf("stat=%d", got)
	}
	if got := libFuzzerExecutedUnits("stat::number_of_executed_units: 0\n"); got != 0 {
		t.Fatalf("explicit zero=%d", got)
	}
	// The number after '#' is libFuzzer's executed-input counter at that milestone,
	// so with no final stats in reach it is a valid lower bound — and a lower bound
	// beats 0. A fork run leaves only these lines in the parent's stderr (per-job
	// stats go to the job logs), which is why a stdin-driver lease used to report
	// execs=0 while its corpus was visibly growing. Final stats still win when present.
	if got := libFuzzerExecutedUnits("no stats\n#12\tpulse cov: 1 ft: 1\n"); got != 12 {
		t.Fatalf("progress line should give a lower bound of 12, got %d", got)
	}
	// Two job logs concatenated: each prints its own final stat.
	summed := "stat::number_of_executed_units: 10\nstat::number_of_executed_units: 7\n"
	if got := libFuzzerExecutedUnits(summed); got != 17 {
		t.Fatalf("sum=%d", got)
	}
	// Fork parent reprints a cumulative sum. Later lines are larger; do not add them.
	fork := "#10: cov: 1 ft: 2 corp: 1 exec/s: 5 oom/timeout/crash: 0/0/0 time: 1s job: 0 dft_time: 0\n" +
		"#40: cov: 3 ft: 4 corp: 2 exec/s: 8 oom/timeout/crash: 0/0/0 time: 2s job: 1 dft_time: 0\n"
	if got := libFuzzerExecutedUnits(fork); got != 40 {
		t.Fatalf("fork aggregate=%d", got)
	}
	both := "stat::number_of_executed_units: 9\n#100: cov: 1 ft: 1 corp: 1 exec/s: 1 oom/timeout/crash: 0/0/0 time: 1s job: 0 dft_time: 0\n"
	if got := libFuzzerExecutedUnits(both); got != 100 {
		t.Fatalf("fork sum must win over a partial stat, got %d", got)
	}
	if libFuzzerExecutedUnits("") != 0 {
		t.Fatal("empty log must be 0")
	}
}

func TestLibFuzzerSessionExecsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	stats := filepath.Join(dir, ".hunt-run", "session_stats.json")
	if err := writeLibFuzzerSessionStats(dir, stats, "t", 180, 1, 1, "stat::number_of_executed_units: 0\n"); err != nil {
		t.Fatal(err)
	}
	if got := readLibFuzzerSessionExecs(dir); got != 0 {
		t.Fatalf("zero execs must round-trip, got %d", got)
	}
	if err := writeLibFuzzerSessionStats(dir, stats, "t", 300, 2, 4, "#2500: cov: 9 ft: 12 corp: 4 exec/s: 400 oom/timeout/crash: 0/0/0 time: 8s job: 2 dft_time: 0\n"); err != nil {
		t.Fatal(err)
	}
	if got := readLibFuzzerSessionExecs(dir); got != 2500 {
		t.Fatalf("fork execs=%d", got)
	}
	if got := readLibFuzzerSessionExecs(t.TempDir()); got != 0 {
		t.Fatalf("missing stats=%d", got)
	}
	stale := time.Now().Add(2 * time.Second)
	if got := readLibFuzzerSessionExecsSince(dir, stale); got != 0 {
		t.Fatalf("stale stats counted as fresh execs=%d", got)
	}
	if got := readLibFuzzerSessionExecsSince(dir, time.Now().Add(-time.Minute)); got != 2500 {
		t.Fatalf("fresh stats=%d", got)
	}
}

func TestPublishedHarnessIsLibFuzzer(t *testing.T) {
	dir := t.TempDir()
	stdin := filepath.Join(dir, "stdin.bin")
	if err := os.WriteFile(stdin, []byte("ASAN stdin target no driver"), 0o755); err != nil {
		t.Fatal(err)
	}
	if PublishedHarnessIsLibFuzzer(stdin) {
		t.Fatal("stdin harness must stay on the exec driver")
	}
	stub := filepath.Join(dir, "stub.bin")
	if err := os.WriteFile(stub, []byte("LLVMFuzzerRunDriver HACKME_LF_STDIN_BIN"), 0o755); err != nil {
		t.Fatal(err)
	}
	if PublishedHarnessIsLibFuzzer(stub) {
		t.Fatal("subprocess driver must not be treated as the target")
	}
	real := filepath.Join(dir, "lf.bin")
	if err := os.WriteFile(real, []byte("ELF LLVMFuzzerRunDriver fuzzer main"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !PublishedHarnessIsLibFuzzer(real) {
		t.Fatal("linked libFuzzer binary should run in-process")
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("ELF LLVMFuzzerRunDriver planted"), 0o600); err != nil {
		t.Fatal(err)
	}
	planted := filepath.Join(dir, "planted")
	if err := os.Symlink(outside, planted); err != nil {
		t.Fatal(err)
	}
	if PublishedHarnessIsLibFuzzer(planted) {
		t.Fatal("a symlink must not be classified as an in-process libFuzzer binary")
	}
}

func TestInstallEngineSeedFilesCounted(t *testing.T) {
	dir := t.TempDir()
	seeds := [][]byte{[]byte("HWIR-wrap"), []byte("HWIR-wrap"), []byte{}, bytes.Repeat([]byte("A"), 70000)}
	n, err := InstallEngineSeedFiles(dir, seeds)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("written=%d want 1 (dup + empty + oversize dropped)", n)
	}
	got, err := countCorpusFiles(dir)
	if err != nil || got != 1 {
		t.Fatalf("corpus files=%d err=%v", got, err)
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var name string
	for _, e := range ents {
		if !e.IsDir() {
			name = e.Name()
		}
	}
	if !strings.HasPrefix(name, "claim-seed-") || !strings.HasSuffix(name, ".bin") {
		t.Fatalf("name=%s", name)
	}
}

func TestDedicatedLibFuzzerHarness(t *testing.T) {
	root := RepoRoot()
	if got := DedicatedLibFuzzerHarness(root, "cjson"); got == "" {
		t.Fatal("expected cjson dedicated harness")
	}
	if got := DedicatedLibFuzzerHarness(root, "nonexistent-target-xyz"); got != "" {
		t.Fatalf("unexpected harness: %s", got)
	}
}

func TestCacheHitRejectsSymlinkAndStdinStub(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(dir, "outside")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "cache.bin")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if cachedDedicatedLibFuzzerBin(link) {
		t.Fatal("symlink must not be a cache hit")
	}
	body, err := os.ReadFile(outside)
	if err != nil || string(body) != "secret" {
		t.Fatalf("cache hit followed the symlink: %q err=%v", body, err)
	}
	stub := filepath.Join(dir, "stub.bin")
	if err := os.WriteFile(stub, []byte("from stdin_subprocess_libfuzzer.c\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if cachedDedicatedLibFuzzerBin(stub) {
		t.Fatal("stdin stub must not be a cache hit")
	}
}

func TestIsSubprocessStubLibFuzzerBin(t *testing.T) {
	dir := t.TempDir()
	stub := filepath.Join(dir, "stub.bin")
	realish := filepath.Join(dir, "real.bin")
	if err := os.WriteFile(stub, []byte("xxstdin_subprocess_libfuzzer.c yy"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(realish, []byte("cwalk_libfuzzer LLVMFuzzerTestOneInput"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !isSubprocessStubLibFuzzerBin(stub) {
		t.Fatal("expected stub detection")
	}
	if isSubprocessStubLibFuzzerBin(realish) {
		t.Fatal("dedicated-style bin must not look like stub")
	}
}

// High: after harness unlinks+symlinks session.stderr, host must still read the open fd.
func TestReadOpenSessionLogIgnoresPathSymlinkSwap(t *testing.T) {
	if testing.Short() {
		// still cheap — keep on
	}
	dir := t.TempDir()
	stderrPath := filepath.Join(dir, "session.stderr")
	f, err := os.Create(stderrPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString("legit-session-output\n"); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(t.TempDir(), "secret.env")
	if err := os.WriteFile(secret, []byte("TOKEN=leak\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(stderrPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, stderrPath); err != nil {
		t.Fatal(err)
	}
	got := readOpenSessionLog(f)
	if got != "legit-session-output\n" {
		t.Fatalf("fd read must keep original content, got %q", got)
	}
	// Path re-open would follow the symlink — that is the bug class we refuse.
	b, err := os.ReadFile(stderrPath)
	if err != nil || string(b) != "TOKEN=leak\n" {
		t.Fatalf("precondition: path follow should see secret, got %q err=%v", b, err)
	}
	if isSubprocessStubLibFuzzerBin(stderrPath) {
		t.Fatal("symlink cache bin must not be treated as regular stub")
	}
}

func TestLibFuzzerSeedDirPaths(t *testing.T) {
	dir := t.TempDir()
	target := "jsmn"
	if got := LibFuzzerSeedDir(dir, target); got != filepath.Join(dir, ".cache", "hunt-lf-seeds", target) {
		t.Fatalf("seed dir=%q", got)
	}
	if got := LibFuzzerImportBinPath(dir, target); got != filepath.Join(dir, ".cache", "hunt-lf-import", target+"-libfuzzer-asan") {
		t.Fatalf("bin path=%q", got)
	}
	if got := PersistentLibFuzzerCorpusDir(dir, target); got != filepath.Join(dir, "reports", "oss-cve-libfuzzer", target, "corpus") {
		t.Fatalf("persist corpus=%q", got)
	}
}

func TestCatalogTargetSegmentRejectsTraversal(t *testing.T) {
	if catalogTargetSegment("../evil") != "_" {
		t.Fatalf("traversal must collapse to _")
	}
	if catalogTargetSegment("jsmn/../x") != "_" {
		t.Fatalf("embedded sep must collapse to _")
	}
	if DedicatedLibFuzzerHarness(RepoRoot(), "../evil") != "" {
		t.Fatal("dedicated harness must reject traversal ids")
	}
	if _, _, err := BuildLibFuzzerImport(context.Background(), RepoRoot(), "../../etc"); err == nil {
		t.Fatal("BuildLibFuzzerImport must reject invalid target id")
	}
}

func TestBuildSubprocessLibFuzzer(t *testing.T) {
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang not available")
	}
	t.Setenv("HACKME_HUNT_ISOLATE_STRICT", "0")
	t.Setenv("HACKME_HUNT_BUILD_SANDBOX", "0")
	root := RepoRoot()
	dir := t.TempDir()
	out := filepath.Join(dir, "subprocess-fuzzer")
	ctx := context.Background()
	if err := buildSubprocessLibFuzzer(ctx, root, out); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(out)
	if err != nil || st.Size() == 0 {
		t.Fatalf("missing fuzzer binary: %v", err)
	}
}

func TestRunLibFuzzerImportSessionSynthetic(t *testing.T) {
	dir := t.TempDir()
	target := "gate-jsmn"
	corpusDir := LibFuzzerImportCorpusDir(dir, target)
	if err := os.MkdirAll(corpusDir, 0o755); err != nil {
		t.Fatal(err)
	}
	seeds := [][]byte{[]byte(`{"a":1}`), []byte(`{"b":2}`), []byte("x")}
	for i, b := range seeds {
		if err := os.WriteFile(filepath.Join(corpusDir, fmtSeedName(i)), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	n, err := ExportLibFuzzerSeeds(dir, target, seeds)
	if err != nil || n != 3 {
		t.Fatalf("export=%d err=%v", n, err)
	}
	cfg := map[string]any{}
	merged, err := MergeLibFuzzerSeedCorpus(cfg, dir, target)
	if err != nil || merged != 3 {
		t.Fatalf("merge=%d err=%v cfg=%+v", merged, err, cfg)
	}
	if cfg["hunt_corpus_guided"] != true {
		t.Fatalf("expected guided defaults: %+v", cfg)
	}

	dir2 := t.TempDir()
	target2 := "session-import"
	corpus2 := LibFuzzerImportCorpusDir(dir2, target2)
	if err := os.MkdirAll(corpus2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corpus2, "a.bin"), []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Pre-seed AFL artifact that must survive LF import merge (no wipe).
	aflDir := LibFuzzerSeedDir(dir2, target2)
	if err := os.MkdirAll(aflDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(aflDir, "afl-keep.bin"), []byte("afl-keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	n2, err := ImportLibFuzzerCorpusFromSession(dir2, target2)
	if err != nil || n2 != 1 {
		t.Fatalf("session import=%d err=%v", n2, err)
	}
	if _, err := os.Stat(filepath.Join(aflDir, "afl-keep.bin")); err != nil {
		t.Fatalf("AFL seed wiped by LF import: %v", err)
	}
}

func fmtSeedName(i int) string {
	return fmt.Sprintf("seed-%02d.bin", i)
}

func TestLibFuzzerRespawnSkipsForkParent(t *testing.T) {
	// -fork keeps a parent alive across child aborts. Respawn would start a
	// second wall. Overnight runs do not pass -ignore_crashes, so they stop.
	forked := libFuzzerWallArgs("/tmp/c", "/tmp/c/crash-", 300, 0, "", false, false)
	if libFuzzerRespawn(forked) {
		t.Fatalf("fork parent must not respawn: %v", forked)
	}
	single := libFuzzerWallArgs("/tmp/c", "/tmp/c/crash-", 300, 0, "", false, true)
	if !libFuzzerRespawn(single) {
		t.Fatalf("reload is one process and dies on the first ASAN abort: %v", single)
	}
	short := libFuzzerWallArgs("/tmp/c", "/tmp/c/crash-", 90, 0, "", false, false)
	if !libFuzzerRespawn(short) {
		t.Fatalf("a wall under 180s is one process: %v", short)
	}
	overnight := libFuzzerSessionArgs("/tmp/c", "/tmp/c/crash-", 700, 0, "", 1)
	if libFuzzerRespawn(overnight) {
		t.Fatalf("overnight must stop on the first bug: %v", overnight)
	}
	rewritten := withMaxTotalTime(single, 12)
	if !strings.Contains(strings.Join(rewritten, " "), "-max_total_time=12") || strings.Contains(strings.Join(rewritten, " "), "-max_total_time=300") {
		t.Fatalf("leftover wall not applied: %v", rewritten)
	}
}

func TestQuarantineRestoresMatchingCorpusUnit(t *testing.T) {
	corpus := filepath.Join(t.TempDir(), "corpus")
	crashDir := filepath.Join(corpus, ".hunt-run", "crashes")
	if err := os.MkdirAll(crashDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const uaf = "AL\x13U"
	if err := os.WriteFile(filepath.Join(corpus, "uaf.bin"), []byte(uaf), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corpus, "ok.bin"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(crashDir, "crash-crash-abc"), []byte(uaf), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(corpus, "ok.bin"), filepath.Join(corpus, "link.bin")); err != nil {
		t.Fatal(err)
	}
	quar := filepath.Join(corpus, ".hunt-run", "quarantine")
	if n := quarantineCrashedCorpusUnits(corpus, quar, nil); n != 1 {
		t.Fatalf("moved %d corpus files, want 1", n)
	}
	if _, err := os.Lstat(filepath.Join(corpus, "uaf.bin")); !os.IsNotExist(err) {
		t.Fatal("crashing unit still in the live corpus")
	}
	if _, err := os.Lstat(filepath.Join(corpus, "ok.bin")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(corpus, "link.bin")); err != nil {
		t.Fatal("symlink should stay put")
	}
	restoreQuarantinedCorpus(corpus, quar)
	b, err := os.ReadFile(filepath.Join(corpus, "uaf.bin"))
	if err != nil || string(b) != uaf {
		t.Fatalf("restore got %q err=%v", b, err)
	}
}

func TestQuarantineRestoreKeepsADifferentTail(t *testing.T) {
	corpus := filepath.Join(t.TempDir(), "corpus")
	quar := filepath.Join(corpus, ".hunt-run", "quarantine")
	if err := os.MkdirAll(quar, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corpus, "uaf.bin"), []byte("live-tail"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(quar, "uaf.bin"), []byte("crash-tail"), 0o600); err != nil {
		t.Fatal(err)
	}
	restoreQuarantinedCorpus(corpus, quar)
	live, err := os.ReadFile(filepath.Join(corpus, "uaf.bin"))
	if err != nil || string(live) != "live-tail" {
		t.Fatalf("live file changed: %q %v", live, err)
	}
	found := false
	ents, err := os.ReadDir(corpus)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		b, rerr := os.ReadFile(filepath.Join(corpus, e.Name()))
		if rerr == nil && string(b) == "crash-tail" {
			found = true
		}
	}
	if !found {
		t.Fatal("quarantined bytes were dropped because the basename was taken")
	}
}

func TestPullSkipsQuarantinedBytes(t *testing.T) {
	s := &libFuzzerShare{}
	s.hold([]byte("A"))
	s.hold([]byte("A"))
	got := s.withoutHeld([][]byte{[]byte("A"), []byte("B"), []byte("A")})
	if len(got) != 1 || string(got[0]) != "B" {
		t.Fatalf("pull kept quarantined bytes: %q", got)
	}
	corpus := filepath.Join(t.TempDir(), "corpus")
	if err := os.MkdirAll(corpus, 0o755); err != nil {
		t.Fatal(err)
	}
	written, err := s.installPulled(corpus, [][]byte{[]byte("A"), []byte("B")})
	if err != nil {
		t.Fatal(err)
	}
	if written != 1 {
		t.Fatalf("install wrote %d", written)
	}
	if _, err := os.Stat(filepath.Join(corpus, "claim-seed-0.bin")); err == nil {
		// InstallEngineSeedFiles names files itself; just require B landed and A did not.
	}
	foundA, foundB := false, false
	ents, err := os.ReadDir(corpus)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		b, rerr := os.ReadFile(filepath.Join(corpus, e.Name()))
		if rerr != nil {
			continue
		}
		if string(b) == "A" {
			foundA = true
		}
		if string(b) == "B" {
			foundB = true
		}
	}
	if foundA || !foundB {
		t.Fatalf("install held=%v fresh=%v", foundA, foundB)
	}
}

func TestQuarantineRestoreReplacesUnsafeDestination(t *testing.T) {
	corpus := filepath.Join(t.TempDir(), "corpus")
	quar := filepath.Join(corpus, ".hunt-run", "quarantine")
	if err := os.MkdirAll(quar, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.bin")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(quar, "uaf.bin"), []byte("crash-tail"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(corpus, "uaf.bin")); err != nil {
		t.Fatal(err)
	}
	restoreQuarantinedCorpus(corpus, quar)
	if _, err := os.Lstat(filepath.Join(quar, "uaf.bin")); !os.IsNotExist(err) {
		t.Fatal("quarantine copy stayed behind a planted symlink")
	}
	found := false
	ents, err := os.ReadDir(corpus)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if e.IsDir() || e.Name() == "uaf.bin" {
			continue
		}
		b, rerr := os.ReadFile(filepath.Join(corpus, e.Name()))
		if rerr == nil && string(b) == "crash-tail" {
			found = true
		}
	}
	if !found {
		t.Fatal("quarantined bytes were not restored under a new name")
	}
	got, err := os.ReadFile(outside)
	if err != nil || string(got) != "outside" {
		t.Fatalf("restore followed the symlink: %q %v", got, err)
	}
}

// A single libFuzzer process with abort_on_error dies on the first ASAN bug
// even with -ignore_crashes=1 (LLVM 18 only honors that flag in the fork
// parent). The wall has to keep going, and the crash file has to stay.
func TestLibFuzzerRespawnContinuesAfterASANCrash(t *testing.T) {
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang not installed")
	}
	t.Setenv("HACKME_HUNT_ISOLATE_STRICT", "0")
	root := RepoRoot()
	selftest := filepath.Join(root, "tasks", "sources", "fuzz", "selftest")
	shim := filepath.Join(root, "tasks", "sources", "fuzz", "benchmark", "stdin_inproc_libfuzzer.c")
	for _, p := range []string{shim, filepath.Join(selftest, "asanlab.c"), filepath.Join(selftest, "asanlab_stdin.c")} {
		if _, err := os.Stat(p); err != nil {
			t.Skipf("missing %s", p)
		}
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "asanlab")
	build := exec.Command("clang", "-g", "-O1", "-fsanitize=address,fuzzer", "-fno-omit-frame-pointer",
		"-Dmain=hackme_stdin_main", "-I", selftest,
		shim, filepath.Join(selftest, "asanlab.c"), filepath.Join(selftest, "asanlab_stdin.c"),
		"-o", bin)
	if out, err := build.CombinedOutput(); err != nil {
		t.Skipf("asanlab build unavailable: %v: %s", err, out)
	}
	corpus := filepath.Join(dir, "corpus")
	crashDir := filepath.Join(corpus, ".hunt-run", "crashes")
	if err := os.MkdirAll(crashDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const uaf = "AL\x13U"
	if err := os.WriteFile(filepath.Join(corpus, "uaf.bin"), []byte(uaf), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corpus, "ok.bin"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	logFile, err := os.Create(filepath.Join(corpus, ".hunt-run", "session.stderr"))
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	quar := filepath.Join(corpus, ".hunt-run", "quarantine")
	args := []string{
		corpus,
		"-max_total_time=8",
		"-timeout=5",
		"-rss_limit_mb=2048",
		"-max_len=64",
		"-detect_leaks=0",
		"-mutate_depth=8",
		"-entropic=1",
		"-use_value_profile=1",
		"-len_control=0",
		"-ignore_crashes=1",
		"-reduce_inputs=0",
		"-reload=5",
		"-artifact_prefix=" + filepath.Join(crashDir, "crash-"),
		"-print_final_stats=1",
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	log, _ := runLibFuzzerWall(ctx, libFuzzerWall{
		Bin: bin, Args: args,
		Env: []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + os.Getenv("HOME"),
			"ASAN_OPTIONS=" + LibFuzzerASANOptions,
			"UBSAN_OPTIONS=halt_on_error=0:print_stacktrace=0",
		},
		CorpusDir: corpus, QuarantineDir: quar, Log: logFile,
		Budget: 8 * time.Second,
	})
	execs := libFuzzerExecutedUnits(log)
	if execs < 1 {
		t.Fatalf("execs=%d, wall did not run\n%s", execs, tail(log, 1500))
	}
	if strings.Contains(log, "[respawn] lives=") {
		var lives int
		if _, err := fmt.Sscanf(log[strings.Index(log, "[respawn] lives="):], "[respawn] lives=%d", &lives); err != nil || lives > 4 {
			t.Fatalf("fast deaths respawned lives=%d\n%s", lives, tail(log, 800))
		}
	}
	crashes, _ := os.ReadDir(crashDir)
	nCrash := 0
	for _, e := range crashes {
		if !e.IsDir() {
			nCrash++
		}
	}
	if nCrash == 0 {
		t.Fatal("crash artifact was not written")
	}
	if _, err := os.Lstat(filepath.Join(corpus, "uaf.bin")); !os.IsNotExist(err) {
		t.Fatal("crashing seed was executed again from the live corpus")
	}
	restoreQuarantinedCorpus(corpus, quar)
	got, err := os.ReadFile(filepath.Join(corpus, "uaf.bin"))
	if err != nil || string(got) != uaf {
		t.Fatalf("corpus seed not restored: %q err=%v", got, err)
	}
}

func TestLibFuzzerCacheMatchesCloneRev(t *testing.T) {
	root := t.TempDir()
	id := "jsmn"
	clone := filepath.Join(root, ".cache", "oss-cve-clones", id)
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
	if err := os.WriteFile(filepath.Join(clone, "jsmn.h"), []byte("int a;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "jsmn.h")
	git("commit", "-m", "old")
	driverDir := filepath.Join(root, "tasks", "sources", "fuzz", "oss")
	if err := os.MkdirAll(driverDir, 0o755); err != nil {
		t.Fatal(err)
	}
	driver := filepath.Join(driverDir, "jsmn_stdin.c")
	if err := os.WriteFile(driver, []byte("int jsmn_driver;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := LibFuzzerImportBinPath(root, id)
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("dedicated"), 0o755); err != nil {
		t.Fatal(err)
	}
	head := catalogCloneHEAD(root, id)
	if head == "" {
		t.Fatal("fixture clone has no HEAD")
	}
	if err := os.WriteFile(libFuzzerBinRevPath(bin), []byte(head+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if libFuzzerCacheMatchesClone(root, id, bin) {
		t.Fatal("clone rev without a driver stamp must rebuild")
	}
	stampLibFuzzerBinRev(root, id, bin)
	if !libFuzzerCacheMatchesClone(root, id, bin) {
		t.Fatal("matching rev should reuse the cache")
	}
	if err := os.WriteFile(filepath.Join(clone, "jsmn.h"), []byte("int b;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "jsmn.h")
	git("commit", "-m", "new")
	if libFuzzerCacheMatchesClone(root, id, bin) {
		t.Fatal("a binary built from the previous clone must be rebuilt")
	}
	stampLibFuzzerBinRev(root, id, bin)
	if !libFuzzerCacheMatchesClone(root, id, bin) {
		t.Fatal("restamped cache should match the new clone")
	}
	if err := os.WriteFile(driver, []byte("int jsmn_driver_fixed;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if libFuzzerCacheMatchesClone(root, id, bin) {
		t.Fatal("a driver edit must rebuild even when the clone HEAD is unchanged")
	}
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}
