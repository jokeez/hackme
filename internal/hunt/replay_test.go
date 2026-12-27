package hunt

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureHarnessBinaryCached(t *testing.T) {
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang required")
	}
	t.Setenv("HACKME_HUNT_ISOLATE_STRICT", "0")
	t.Setenv("HACKME_HUNT_BUILD_SANDBOX", "0")
	root := RepoRoot()
	hash, err := CatalogHarnessHash(root, "jsmn")
	if err != nil {
		t.Skip(err)
	}
	ctx := context.Background()
	p1, err := EnsureHarnessBinary(ctx, root, "jsmn", hash)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := EnsureHarnessBinary(ctx, root, "jsmn", hash)
	if err != nil || p1 != p2 {
		t.Fatalf("cache miss p1=%q p2=%q err=%v", p1, p2, err)
	}
	if _, err := os.Stat(p1); err != nil {
		t.Fatal(err)
	}
}

func TestReplayShardCoverageProveLuaUBSanDoesNotHalt(t *testing.T) {
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang required")
	}
	skipUnlessHuntCage(t)
	t.Setenv("HACKME_HUNT_ISOLATE_STRICT", "0")
	t.Setenv("HACKME_HUNT_BUILD_SANDBOX", "0")
	root := RepoRoot()
	hash, err := CatalogHarnessHash(root, "lua")
	if err != nil {
		t.Skip(err)
	}
	bin, err := EnsureHarnessBinary(context.Background(), root, "lua", hash)
	if err != nil {
		t.Skip(err)
	}
	input := []byte("return 1\n")
	// Probe whether this cached harness actually raises the lua pointer-overflow UB.
	probe := exec.Command(bin)
	probe.Stdin = strings.NewReader(string(input))
	probe.Env = append(os.Environ(),
		"ASAN_OPTIONS=detect_leaks=0:abort_on_error=1:halt_on_error=1:symbolize=0",
		"UBSAN_OPTIONS=halt_on_error=1:print_stacktrace=1",
	)
	out, runErr := probe.CombinedOutput()
	ubsan := strings.Contains(string(out), "runtime error:") && strings.Contains(string(out), "null pointer")
	if runErr == nil || !ubsan {
		t.Skip("cached lua harness does not halt on the ltable pointer-overflow UB")
	}

	rep, err := ReplayShard(context.Background(), ReplayShardOpts{
		RepoRoot: root, TargetID: "lua", HarnessHash: hash,
		Input: input, MaxInput: 256, ExecPer: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Crash || !strings.HasPrefix(rep.Trap, "hunt_sanitizer:ubsan/") {
		t.Fatalf("crash-confirm replay must still see UBSan halt: crash=%v trap=%q", rep.Crash, rep.Trap)
	}

	rep, err = ReplayShard(context.Background(), ReplayShardOpts{
		RepoRoot: root, TargetID: "lua", HarnessHash: hash,
		Input: input, MaxInput: 256, ExecPer: 1, CoverageProve: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Crash {
		t.Fatalf("coverage-prove replay must stay CLEAN on informational UBSan: trap=%q", rep.Trap)
	}
}

func TestReplayShardCleanInput(t *testing.T) {
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang required")
	}
	skipUnlessHuntCage(t)
	t.Setenv("HACKME_HUNT_ISOLATE_STRICT", "0")
	t.Setenv("HACKME_HUNT_BUILD_SANDBOX", "0")
	root := RepoRoot()
	hash, err := CatalogHarnessHash(root, "jsmn")
	if err != nil {
		t.Skip(err)
	}
	input := []byte(`{"a":1}`)
	progress := 0
	rep, err := ReplayShard(context.Background(), ReplayShardOpts{
		RepoRoot: root, TargetID: "jsmn", HarnessHash: hash,
		Input: input, MaxInput: 256, ExecPer: 2,
		OnExecProgress: func(done int) { progress = done },
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Crash {
		t.Fatalf("unexpected crash trap=%q", rep.Trap)
	}
	if rep.ExecDone != 2 {
		t.Fatalf("execDone=%d", rep.ExecDone)
	}
	if progress != 2 {
		t.Fatalf("OnExecProgress last=%d want 2", progress)
	}
}

func TestReplayShardMutatingSegmentDetectsAnchorCrash(t *testing.T) {
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang required")
	}
	skipUnlessHuntCage(t)
	t.Setenv("HACKME_HUNT_ISOLATE_STRICT", "0")
	t.Setenv("HACKME_HUNT_BUILD_SANDBOX", "0")
	dir := t.TempDir()
	root := RepoRoot()
	campaignID := "replay-mut-camp"
	inputN := uint64(3)
	cfg := map[string]any{
		"upstream_target_id":   "intentional-vuln",
		"iterations_per_shard": 4,
		"max_input_bytes":      256,
		"depth_tier":           "oss_cve",
	}
	anchor := ShardAnchorBytes(campaignID, inputN, cfg)
	src := filepath.Join(dir, "fuzz_target.c")
	body := fmt.Sprintf(`int LLVMFuzzerTestOneInput(const unsigned char *d, unsigned long n) {
		if (n >= 4 && d[0]==0x%02x && d[1]==0x%02x && d[2]==0x%02x && d[3]==0x%02x) {
			*(volatile int*)0 = 1;
		}
		return 0;
	}`, anchor[0], anchor[1], anchor[2], anchor[3])
	if err := os.WriteFile(src, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	pin := &RepoPinResult{Path: dir, CommitSHA: "testsha"}
	build, err := BuildInventoryHarness(context.Background(), root, HarnessBuildRequest{
		Pin: pin, SourceRel: "fuzz_target.c",
	})
	if err != nil {
		t.Fatal(err)
	}
	rep, err := ReplayShard(context.Background(), ReplayShardOpts{
		RepoRoot: root, HarnessHash: build.HarnessHash,
		Spec:       HarnessSpec{Source: "inventory", HarnessHash: build.HarnessHash, SourceRel: "fuzz_target.c"},
		CampaignID: campaignID,
		InputN:     inputN,
		Config:     cfg,
		MaxInput:   256,
		ExecPer:    4,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Crash {
		t.Fatalf("expected ASAN crash trap=%q", rep.Trap)
	}
	if !strings.HasPrefix(rep.Trap, "hunt_crash:") {
		t.Fatalf("trap=%q", rep.Trap)
	}
	if rep.ExecDone != 1 {
		t.Fatalf("expected crash on anchor exec 0, execDone=%d", rep.ExecDone)
	}
}

func TestReplayShardDetectsIntentionalCrash(t *testing.T) {
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang required")
	}
	skipUnlessHuntCage(t)
	t.Setenv("HACKME_HUNT_ISOLATE_STRICT", "0")
	t.Setenv("HACKME_HUNT_BUILD_SANDBOX", "0")
	dir := t.TempDir()
	src := filepath.Join(dir, "fuzz_target.c")
	body := `int LLVMFuzzerTestOneInput(const unsigned char *d, unsigned long n) {
		if (n > 4 && d[0]=='c' && d[1]=='r' && d[2]=='a' && d[3]=='s' && d[4]=='h') {
			*(volatile int*)0 = 1;
		}
		return 0;
	}`
	if err := os.WriteFile(src, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	root := RepoRoot()
	pin := &RepoPinResult{Path: dir, CommitSHA: "testsha"}
	build, err := BuildInventoryHarness(context.Background(), root, HarnessBuildRequest{
		Pin: pin, SourceRel: "fuzz_target.c",
	})
	if err != nil {
		t.Fatal(err)
	}
	rep, err := ReplayShard(context.Background(), ReplayShardOpts{
		RepoRoot: root, HarnessHash: build.HarnessHash,
		Spec:  HarnessSpec{Source: "inventory", HarnessHash: build.HarnessHash, SourceRel: "fuzz_target.c"},
		Input: []byte("crash"), MaxInput: 256, ExecPer: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Crash {
		t.Fatalf("expected ASAN crash trap=%q", rep.Trap)
	}
	if !strings.HasPrefix(rep.Trap, "hunt_crash:") {
		t.Fatalf("trap=%q", rep.Trap)
	}
}
