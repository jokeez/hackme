package hunt

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRegressionReplayFailsOnlyOnNewCrash(t *testing.T) {
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang required")
	}
	skipUnlessHuntCage(t)
	t.Setenv("HACKME_HUNT_ISOLATE_STRICT", "0")
	t.Setenv("HACKME_HUNT_BUILD_SANDBOX", "0")

	dir := t.TempDir()
	src := filepath.Join(dir, "regress.c")
	body := `#include <stdlib.h>
#include <string.h>
#include <unistd.h>
int main(void) {
	unsigned char buf[64];
	ssize_t n = read(0, buf, sizeof buf);
	if (n >= 5 && memcmp(buf, "CRASH", 5) == 0) {
		char *p = (char *)malloc(8);
		free(p);
		free(p);
	}
	return 0;
}
`
	if err := os.WriteFile(src, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "regress.bin")
	cmd := exec.Command("clang", "-fsanitize=address", "-O0", "-o", bin, src)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("clang: %v\n%s", err, out)
	}

	corpus := filepath.Join(dir, "corpus")
	if err := os.Mkdir(corpus, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corpus, "clean"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corpus, "boom"), []byte("CRASH"), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	first, err := ReplayRegressionCorpus(ctx, bin, corpus, nil, 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Complete || first.Replayed != 2 {
		t.Fatalf("replay incomplete: %+v", first)
	}
	if first.NewCrashes != 1 || len(first.NewBuckets) != 1 {
		t.Fatalf("want one new crash, got %+v", first)
	}

	second, err := ReplayRegressionCorpus(ctx, bin, corpus, first.NewBuckets, 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if second.NewCrashes != 0 || second.KnownCrashes != 1 {
		t.Fatalf("known crash must not count as new: %+v", second)
	}

	cleanOnly := filepath.Join(dir, "clean-corpus")
	if err := os.Mkdir(cleanOnly, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cleanOnly, "clean"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	clean, err := ReplayRegressionCorpus(ctx, bin, cleanOnly, nil, 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !clean.Complete || clean.NewCrashes != 0 || clean.KnownCrashes != 0 {
		t.Fatalf("clean corpus: %+v", clean)
	}
}

func TestRegressionReplayDeskOptOutCannotCleanWithoutCage(t *testing.T) {
	if BubblewrapWorking() {
		t.Skip("cage works; fail-closed path is for hosts that cannot bwrap")
	}
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang required")
	}
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "")
	t.Setenv("HACKME_HUNT_ISOLATE_STRICT", "0")
	t.Setenv("HACKME_HUNT_BUILD_SANDBOX", "0")
	dir := t.TempDir()
	src := filepath.Join(dir, "clean.c")
	if err := os.WriteFile(src, []byte("int main(void){return 0;}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "clean.bin")
	cmd := exec.Command("clang", "-O0", "-o", bin, src)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("clang: %v\n%s", err, out)
	}
	corpus := filepath.Join(dir, "corpus")
	if err := os.Mkdir(corpus, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corpus, "ok"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := ReplayRegressionCorpus(context.Background(), bin, corpus, nil, 10*time.Second)
	if err == nil {
		t.Fatalf("CI replay with desk isolate opt-out must not CLEAN without a cage: %+v", got)
	}
	if got.Complete {
		t.Fatalf("unsandboxed CI replay marked complete: %+v", got)
	}
}

func TestResolveRegressionHarnessDeskOptOutCannotBuildWithoutCage(t *testing.T) {
	if BubblewrapWorking() {
		t.Skip("cage works; fail-closed path is for hosts that cannot bwrap")
	}
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang required")
	}
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "")
	t.Setenv("HACKME_HUNT_ISOLATE_STRICT", "0")
	t.Setenv("HACKME_HUNT_BUILD_SANDBOX", "0")
	pin := t.TempDir()
	src := `int LLVMFuzzerTestOneInput(const unsigned char *d, unsigned long n) {
	(void)d; (void)n;
	return 0;
}
`
	if err := os.WriteFile(filepath.Join(pin, "fuzz_target.c"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := ResolveRegressionHarness(context.Background(), RepoRoot(), RegressionBaseline{
		TargetID:      "regress-demo",
		HarnessSource: "inventory",
		PinPath:       pin,
		SourceRel:     "fuzz_target.c",
		CommitSHA:     "testsha",
	})
	if err == nil {
		t.Fatalf("CI harness rebuild with desk cage opt-out must not succeed without a cage: %s", got)
	}
	low := strings.ToLower(err.Error())
	if !strings.Contains(low, "bwrap") && !strings.Contains(low, "isolate") && !strings.Contains(low, "sandbox") {
		t.Fatalf("CI harness rebuild must fail closed on the cage, got %v", err)
	}
}

func TestFreezeRegressionBaselineCopiesCorpus(t *testing.T) {
	data := t.TempDir()
	repo := t.TempDir()
	corpus := filepath.Join(data, "src-corpus")
	if err := os.Mkdir(corpus, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corpus, "a"), []byte("seed-a"), 0o644); err != nil {
		t.Fatal(err)
	}
	spec, err := FreezeRegressionBaseline(data, repo, RegressionBaseline{
		ID: "base-1", TargetID: "demo", HarnessSource: "catalog",
		KnownBuckets: []string{"crash|demo"},
	}, corpus)
	if err != nil {
		t.Fatal(err)
	}
	if spec.CorpusFiles != 1 || spec.CorpusSHA256 == "" {
		t.Fatalf("freeze: %+v", spec)
	}
	got, corpusDir, err := LoadRegressionBaseline(data, "base-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.TargetID != "demo" || len(got.KnownBuckets) != 1 {
		t.Fatalf("load: %+v", got)
	}
	files, err := loadRegressionCorpus(corpusDir)
	if err != nil || len(files) != 1 || string(files[0].bytes) != "seed-a" {
		t.Fatalf("frozen corpus: %v %+v", err, files)
	}
	if err := os.WriteFile(filepath.Join(corpus, "b"), []byte("seed-b"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := FreezeRegressionBaseline(data, repo, RegressionBaseline{
		ID: "base-2", TargetID: "demo", HarnessSource: "catalog",
	}, corpus); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadRegressionBaseline(data, "base-2"); err != nil {
		t.Fatalf("two-file baseline must reload: %v", err)
	}
	if _, err := FreezeRegressionBaseline(data, repo, RegressionBaseline{
		ID: "escape", TargetID: "demo",
	}, "/etc"); err == nil {
		t.Fatal("corpus outside repo/data must be rejected")
	}
}

func TestFreezeRegressionBaselineRejectsSymlinkEscape(t *testing.T) {
	data := t.TempDir()
	repo := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("host-secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(data, "corpus-link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if _, err := FreezeRegressionBaseline(data, repo, RegressionBaseline{
		ID: "symlink-escape", TargetID: "demo", HarnessSource: "catalog",
	}, link); err == nil {
		t.Fatal("symlink corpus_dir outside repo/data must be rejected")
	}
}

func TestFreezeRegressionBaselineRejectsOverflowAndUnreadable(t *testing.T) {
	data := t.TempDir()
	repo := t.TempDir()
	corpus := filepath.Join(data, "src-corpus")
	if err := os.Mkdir(corpus, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < DeliverableMaxCorpus+1; i++ {
		name := filepath.Join(corpus, fmt.Sprintf("s%03d", i))
		if err := os.WriteFile(name, []byte(fmt.Sprintf("seed-%d", i)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := FreezeRegressionBaseline(data, repo, RegressionBaseline{
		ID: "overflow-1", TargetID: "demo", HarnessSource: "catalog",
	}, corpus); err == nil {
		t.Fatalf("%d unique corpus files must fail closed instead of freezing a %d-file subset", DeliverableMaxCorpus+1, DeliverableMaxCorpus)
	}

	small := filepath.Join(data, "small-corpus")
	if err := os.Mkdir(small, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(small, "ok"), []byte("seed-ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(small, "big"), bytes.Repeat([]byte("A"), regressMaxFileBytes+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := FreezeRegressionBaseline(data, repo, RegressionBaseline{
		ID: "oversize-1", TargetID: "demo", HarnessSource: "catalog",
	}, small); err == nil {
		t.Fatal("oversized corpus file must fail closed instead of being skipped")
	}

	linked := filepath.Join(data, "link-corpus")
	if err := os.Mkdir(linked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(linked, "ok"), []byte("seed-ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("host-secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(linked, "planted")); err != nil {
		t.Fatal(err)
	}
	if _, err := FreezeRegressionBaseline(data, repo, RegressionBaseline{
		ID: "symlink-file-1", TargetID: "demo", HarnessSource: "catalog",
	}, linked); err == nil {
		t.Fatal("symlink corpus file must fail closed instead of being skipped")
	}
}

func TestLoadRegressionBaselineDetectsCorpusTamper(t *testing.T) {
	data := t.TempDir()
	repo := t.TempDir()
	corpus := filepath.Join(data, "src-corpus")
	if err := os.Mkdir(corpus, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corpus, "a"), []byte("seed-a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := FreezeRegressionBaseline(data, repo, RegressionBaseline{
		ID: "tamper-1", TargetID: "demo", HarnessSource: "catalog",
	}, corpus); err != nil {
		t.Fatal(err)
	}
	frozen := filepath.Join(data, "hunt-regression", "tamper-1", "corpus")
	entries, err := os.ReadDir(frozen)
	if err != nil || len(entries) != 1 {
		t.Fatalf("frozen corpus: %v %#v", err, entries)
	}
	if err := os.WriteFile(filepath.Join(frozen, entries[0].Name()), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadRegressionBaseline(data, "tamper-1"); err == nil {
		t.Fatal("tampered corpus must fail closed")
	}
}

func TestKnownBucketsSkipGenericAndHygiene(t *testing.T) {
	if got := KnownBucketsFromFindingDetail("native_crash", map[string]any{"stable_crash_key": "crash|generic"}); got != "" {
		t.Fatalf("generic bucket must not become a known baseline key: %q", got)
	}
	if got := KnownBucketsFromFindingDetail("native_crash", map[string]any{"stable_crash_key": "hygiene|ubsan/shift"}); got != "" {
		t.Fatalf("hygiene key must not become a known crash-class bucket: %q", got)
	}
	if got := KnownBucketsFromFindingDetail("sanitizer_informational", map[string]any{"stable_crash_key": "crash|uaf|foo"}); got != "" {
		t.Fatalf("informational finding leaked a crash key: %q", got)
	}
}

func TestRegressionReplaySignalCrashIsNotHygiene(t *testing.T) {
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang required")
	}
	skipUnlessHuntCage(t)
	t.Setenv("HACKME_HUNT_ISOLATE_STRICT", "0")
	t.Setenv("HACKME_HUNT_BUILD_SANDBOX", "0")

	dir := t.TempDir()
	src := filepath.Join(dir, "signal.c")
	body := `#include <string.h>
#include <unistd.h>
int main(void) {
	unsigned char buf[16];
	ssize_t n = read(0, buf, sizeof buf);
	if (n >= 4 && memcmp(buf, "BOOM", 4) == 0) {
		volatile int *p = 0;
		*p = 1;
	}
	return 0;
}
`
	if err := os.WriteFile(src, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "signal.bin")
	cmd := exec.Command("clang", "-O0", "-o", bin, src)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("clang: %v\n%s", err, out)
	}
	corpus := filepath.Join(dir, "corpus")
	if err := os.Mkdir(corpus, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corpus, "boom"), []byte("BOOM"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	got, err := ReplayRegressionCorpus(ctx, bin, corpus, []string{"crash|generic"}, 15*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Complete || got.NewCrashes != 1 || got.Hygiene != 0 {
		t.Fatalf("signal crash must fail the crash-class gate: %+v", got)
	}
}
