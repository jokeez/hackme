package hunt

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hackme/internal/fuzzupstream"
)

func stubMSANHarness(t *testing.T, fail error) {
	t.Helper()
	prev := EnsureMSANHarness
	EnsureMSANHarness = func(ctx context.Context, repoRoot string, tgt fuzzupstream.Target) (string, string, error) {
		if fail != nil {
			return "", "", fail
		}
		if fuzzupstream.TargetLanguage(tgt) == "rust" {
			return "", "", fmt.Errorf("fuzzupstream: MSAN lane is C/C++ only")
		}
		return "/tmp/msan-stub.bin", "", nil
	}
	t.Cleanup(func() { EnsureMSANHarness = prev })
}

func stubMSANHarnessFile(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "msan-stub.bin")
	if err := os.WriteFile(bin, []byte("not-an-executable"), 0o644); err != nil {
		t.Fatal(err)
	}
	prev := EnsureMSANHarness
	EnsureMSANHarness = func(ctx context.Context, repoRoot string, tgt fuzzupstream.Target) (string, string, error) {
		if fuzzupstream.TargetLanguage(tgt) == "rust" {
			return "", "", fmt.Errorf("fuzzupstream: MSAN lane is C/C++ only")
		}
		return bin, "", nil
	}
	t.Cleanup(func() { EnsureMSANHarness = prev })
	return bin
}

func stubPaidMSANRunner(t *testing.T, fn fuzzupstream.HarnessRunner) *atomic.Int32 {
	t.Helper()
	var calls atomic.Int32
	prev := PaidMSANHarnessRunner
	PaidMSANHarnessRunner = func() fuzzupstream.HarnessRunner {
		return func(ctx context.Context, bin string, args []string, env []string, stdin []byte, wall time.Duration) (string, error) {
			calls.Add(1)
			if fn != nil {
				return fn(ctx, bin, args, env, stdin, wall)
			}
			return "", nil
		}
	}
	t.Cleanup(func() { PaidMSANHarnessRunner = prev })
	return &calls
}

func TestDefaultHuntPackageStaysASAN(t *testing.T) {
	pkg, err := ResolveHuntCreatePackage(CreateRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if pkg != "hunt_lite" {
		t.Fatalf("default package=%q", pkg)
	}
	cfg, _, err := CampaignConfig(context.Background(), RepoRoot(), CreateRequest{
		TargetID: "jsmn", Catalog: true, Title: "default asan",
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg["hunt_package"] != "hunt_lite" {
		t.Fatalf("package=%v", cfg["hunt_package"])
	}
	if got := SanitizerProfileLabel(cfg); got != "asan+ubsan+lsan" && got != "asan+ubsan" {
		t.Fatalf("default sanitizer=%q", got)
	}
	if IsMSANHunt(cfg) {
		t.Fatal("default Hunt must stay ASAN")
	}
}

func TestMSANCreateIsExplicit(t *testing.T) {
	stubMSANHarness(t, nil)
	pkg, err := ResolveHuntCreatePackage(CreateRequest{Package: "hunt_msan"})
	if err != nil || pkg != MSANPackageKey {
		t.Fatalf("package hunt_msan: %q %v", pkg, err)
	}
	pkg, err = ResolveHuntCreatePackage(CreateRequest{Sanitizer: "msan"})
	if err != nil || pkg != MSANPackageKey {
		t.Fatalf("sanitizer msan: %q %v", pkg, err)
	}
	pkg, err = ResolveHuntCreatePackage(CreateRequest{Lane: "msan"})
	if err != nil || pkg != MSANPackageKey {
		t.Fatalf("lane msan: %q %v", pkg, err)
	}
	if _, err := ResolveHuntCreatePackage(CreateRequest{Package: "hunt_standard", Sanitizer: "msan"}); err == nil {
		t.Fatal("ASAN Standard must not silently become MSAN")
	}
	if _, err := ResolveHuntCreatePackage(CreateRequest{Package: "hunt_msan", Lane: "hire"}); err == nil {
		t.Fatal("hunt_msan must not become hunt_harness via lane hire")
	}
	cfg, title, err := CampaignConfig(context.Background(), RepoRoot(), CreateRequest{
		Package: "hunt_msan", TargetID: "jsmn", Catalog: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(title, "MSAN") {
		t.Fatalf("title=%q", title)
	}
	if cfg["hunt_sanitizer_profile"] != "msan" || cfg["triage_only"] != true {
		t.Fatalf("cfg sanitizer=%v triage=%v", cfg["hunt_sanitizer_profile"], cfg["triage_only"])
	}
	if cfg["pool_distributed"] == true {
		t.Fatal("MSAN create must not be pool distributed")
	}
	if cfg["coverage_proven"] == true {
		t.Fatal("MSAN must not stamp coverage_proven")
	}
}

func TestMSANNonCFailsClosed(t *testing.T) {
	stubMSANHarness(t, nil)
	_, _, err := CampaignConfig(context.Background(), RepoRoot(), CreateRequest{
		Package: "hunt_msan", TargetID: "serde_json", Catalog: true,
	})
	if err == nil || !strings.Contains(err.Error(), "C/C++ only") {
		t.Fatalf("rust catalog: %v", err)
	}
	_, _, err = CampaignConfig(context.Background(), RepoRoot(), CreateRequest{
		Package:   "hunt_msan",
		Inventory: &TargetSummary{Path: "src/lib.rs", Title: "rust inv"},
	})
	if err == nil {
		t.Fatal("rust inventory must fail closed")
	}
}

func TestMSANBuildFailClosedNoASANFallback(t *testing.T) {
	stubMSANHarness(t, fmt.Errorf("msan clang failed"))
	_, _, err := CampaignConfig(context.Background(), RepoRoot(), CreateRequest{
		Package: "hunt_msan", TargetID: "jsmn", Catalog: true,
	})
	if err == nil || !strings.Contains(err.Error(), "no ASAN fallback") {
		t.Fatalf("build fail: %v", err)
	}
}

func TestMSANPoolDistributedRejected(t *testing.T) {
	stubMSANHarness(t, nil)
	t.Setenv("HACKME_HUNT_MSAN_POOL", "1")
	_, _, err := CampaignConfig(context.Background(), RepoRoot(), CreateRequest{
		Package: "hunt_msan", TargetID: "jsmn", Catalog: true, PoolDistributed: true,
	})
	if err == nil || !strings.Contains(err.Error(), "pool") {
		t.Fatalf("pool MSAN: %v", err)
	}
	if MSANPoolSchedulingEnabled() != true {
		t.Fatal("flag should read on")
	}
	t.Setenv("HACKME_HUNT_MSAN_POOL", "")
	if MSANPoolSchedulingEnabled() {
		t.Fatal("flag default off")
	}
}

func TestMSANBudgetAndPackage(t *testing.T) {
	p := PackageByKey("hunt_msan")
	if p == nil || p.BudgetHMC != MSANBudgetHMC {
		t.Fatalf("sku=%+v", p)
	}
	budget, shards, key, err := BudgetForCreate(CreateRequest{Package: "hunt_msan"})
	if err != nil {
		t.Fatal(err)
	}
	if key != MSANPackageKey || budget != MSANBudgetHMC || shards != msanBudgetShards {
		t.Fatalf("budget=%v shards=%d key=%s", budget, shards, key)
	}
}

func TestHuntReportFromMSANNeverCVE(t *testing.T) {
	rep := huntReportFromMSAN(fuzzupstream.Target{ID: "jsmn", Title: "jsmn"}, &fuzzupstream.MSANReport{
		Verdict: "MSAN_TRIAGE",
		Hits:    []fuzzupstream.CrashFinding{{SanitizerClass: "msan"}},
	})
	if rep.Verdict == "CVE_CANDIDATE" {
		t.Fatal("MSAN verdict must never be CVE_CANDIDATE")
	}
	if rep.Verdict != "MSAN_TRIAGE" {
		t.Fatalf("verdict=%s", rep.Verdict)
	}
}

func TestLocalMSANRunUsesIsolateRunner(t *testing.T) {
	stubMSANHarnessFile(t)
	calls := stubPaidMSANRunner(t, nil)
	rep, err := LocalMSANRun(context.Background(), RepoRoot(), "jsmn", 5)
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() == 0 {
		t.Fatal("paid local MSAN replay must execute through the isolate runner")
	}
	if IsolatedHarnessRunner() == nil {
		t.Fatal("isolate runner missing")
	}
	if rep == nil || rep.Verdict != "CLEAN" {
		t.Fatalf("report=%+v", rep)
	}
}

func TestLocalMSANExecFailureIsNotClean(t *testing.T) {
	stubMSANHarnessFile(t)
	stubPaidMSANRunner(t, func(ctx context.Context, bin string, args []string, env []string, stdin []byte, wall time.Duration) (string, error) {
		return "", fmt.Errorf("msan isolate exec failed")
	})
	rep, err := LocalMSANRun(context.Background(), RepoRoot(), "jsmn", 5)
	if err == nil {
		t.Fatalf("exec failure must fail closed, got report=%+v", rep)
	}
	if rep != nil && strings.EqualFold(rep.Verdict, "CLEAN") {
		t.Fatal("exec failure must not complete as CLEAN")
	}
}

func TestMSANInventoryRejectedBeforePinRepo(t *testing.T) {
	stubMSANHarness(t, nil)
	_, _, err := CampaignConfig(context.Background(), RepoRoot(), CreateRequest{
		Package: "hunt_msan",
		Inventory: &TargetSummary{
			Path:  "src/parse.c",
			Title: "inv",
		},
		Repo: &RepoPinRequest{GitURL: "https://invalid.invalid/does-not-exist.git"},
	})
	if err == nil {
		t.Fatal("inventory MSAN must fail closed")
	}
	if !strings.Contains(err.Error(), "catalog C/C++ only") {
		t.Fatalf("inventory MSAN must reject before PinRepo: %v", err)
	}
}

func TestDefaultASANHuntUnchangedByMSANLane(t *testing.T) {
	cfg, _, err := CampaignConfig(context.Background(), RepoRoot(), CreateRequest{
		TargetID: "jsmn", Catalog: true, Title: "default asan local",
	})
	if err != nil {
		t.Fatal(err)
	}
	if IsMSANHunt(cfg) || IsMSANPackage(PackageKeyFromConfig(cfg)) {
		t.Fatal("default Hunt must stay ASAN")
	}
	if got := SanitizerProfileLabel(cfg); got != "asan+ubsan+lsan" && got != "asan+ubsan" {
		t.Fatalf("default sanitizer=%q", got)
	}
}

func TestDefaultRegressionBaselineStaysASAN(t *testing.T) {
	data := t.TempDir()
	repo := t.TempDir()
	corpus := filepath.Join(data, "src-corpus")
	if err := os.Mkdir(corpus, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corpus, "a"), []byte("seed"), 0o644); err != nil {
		t.Fatal(err)
	}
	spec, err := FreezeRegressionBaseline(data, repo, RegressionBaseline{
		ID: "asan-default", TargetID: "demo", HarnessSource: "catalog",
	}, corpus)
	if err != nil {
		t.Fatal(err)
	}
	if spec.Sanitizer != "" {
		t.Fatalf("default CI baseline sanitizer=%q", spec.Sanitizer)
	}
}
