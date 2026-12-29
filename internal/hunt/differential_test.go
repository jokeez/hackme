package hunt

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func restoreDiffHooks(t *testing.T) {
	t.Helper()
	prevReplay := DiffReplayInput
	prevEnsure := DiffEnsureCatalogHarness
	t.Cleanup(func() {
		DiffReplayInput = prevReplay
		DiffEnsureCatalogHarness = prevEnsure
	})
}

func TestReplayDifferentialMatch(t *testing.T) {
	restoreDiffHooks(t)
	DiffReplayInput = func(ctx context.Context, harness string, input []byte) (DiffSideObs, error) {
		return DiffSideObs{}, nil
	}
	files := []regressFile{
		{sha: hex.EncodeToString(sumSHA([]byte("a"))), bytes: []byte("a")},
		{sha: hex.EncodeToString(sumSHA([]byte("b"))), bytes: []byte("b")},
	}
	got, err := ReplayDifferential(context.Background(), "/left.bin", "/right.bin", files, 5*time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Complete || got.Replayed != 2 || got.Divergences != 0 {
		t.Fatalf("match: %+v", got)
	}
	if got.Verdict != "no_divergence_on_inputs" {
		t.Fatalf("verdict=%q", got.Verdict)
	}
	if got.AssuranceNote == "" || got.Verdict == "clean" || got.Verdict == "CLEAN" {
		t.Fatalf("match must not be sold as CLEAN/equivalence: %+v", got)
	}
}

func TestReplayDifferentialOneSidedCrash(t *testing.T) {
	restoreDiffHooks(t)
	DiffReplayInput = func(ctx context.Context, harness string, input []byte) (DiffSideObs, error) {
		if harness == "/left.bin" && string(input) == "boom" {
			return DiffSideObs{Crash: true, Bucket: "crash|asan|heap-buffer-overflow", SanitizerClass: "asan"}, nil
		}
		return DiffSideObs{}, nil
	}
	files := []regressFile{
		{sha: hex.EncodeToString(sumSHA([]byte("ok"))), bytes: []byte("ok")},
		{sha: hex.EncodeToString(sumSHA([]byte("boom"))), bytes: []byte("boom")},
	}
	got, err := ReplayDifferential(context.Background(), "/left.bin", "/right.bin", files, 5*time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Complete || got.Divergences != 1 || got.Verdict != "divergence" {
		t.Fatalf("one-sided crash: %+v", got)
	}
	if len(got.Kinds) != 1 || got.Kinds[0] != "sanitizer" {
		t.Fatalf("one-sided ASAN must record sanitizer, kinds=%v", got.Kinds)
	}
}

func TestReplayDifferentialOneSidedBareCrash(t *testing.T) {
	restoreDiffHooks(t)
	DiffReplayInput = func(ctx context.Context, harness string, input []byte) (DiffSideObs, error) {
		if harness == "/left.bin" && string(input) == "boom" {
			return DiffSideObs{Crash: true, Bucket: "crash|generic"}, nil
		}
		return DiffSideObs{}, nil
	}
	files := []regressFile{
		{sha: hex.EncodeToString(sumSHA([]byte("boom"))), bytes: []byte("boom")},
	}
	got, err := ReplayDifferential(context.Background(), "/left.bin", "/right.bin", files, 5*time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Kinds) != 1 || got.Kinds[0] != "crash_class" {
		t.Fatalf("bare crash without sanitizer class stays crash_class, kinds=%v", got.Kinds)
	}
}

func TestReplayDifferentialOutputMismatch(t *testing.T) {
	restoreDiffHooks(t)
	DiffReplayInput = func(ctx context.Context, harness string, input []byte) (DiffSideObs, error) {
		if harness == "/left.bin" {
			return DiffSideObs{OutputSHA256: "aaa", OutputLen: 3}, nil
		}
		return DiffSideObs{OutputSHA256: "bbb", OutputLen: 3}, nil
	}
	files := []regressFile{{sha: hex.EncodeToString(sumSHA([]byte("x"))), bytes: []byte("x")}}
	got, err := ReplayDifferential(context.Background(), "/left.bin", "/right.bin", files, 5*time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Divergences != 1 || got.Kinds[0] != "output" {
		t.Fatalf("output mismatch: %+v", got)
	}
}

func TestReplayDifferentialIncompleteFailClosed(t *testing.T) {
	restoreDiffHooks(t)
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	DiffReplayInput = func(ctx context.Context, harness string, input []byte) (DiffSideObs, error) {
		calls++
		if calls >= 2 {
			cancel()
		}
		return DiffSideObs{}, nil
	}
	files := []regressFile{
		{sha: hex.EncodeToString(sumSHA([]byte("a"))), bytes: []byte("a")},
		{sha: hex.EncodeToString(sumSHA([]byte("b"))), bytes: []byte("b")},
	}
	got, err := ReplayDifferential(ctx, "/left.bin", "/right.bin", files, 5*time.Second, nil)
	if err == nil && got.Complete {
		t.Fatalf("incomplete replay must not complete: %+v", got)
	}
	if got.Verdict == "no_divergence_on_inputs" || got.Verdict == "CLEAN" {
		t.Fatalf("incomplete must not be CLEAN: %+v err=%v", got, err)
	}
	if got.Complete {
		t.Fatalf("complete=%v", got.Complete)
	}
}

func TestReplayDifferentialTimeoutFailClosed(t *testing.T) {
	restoreDiffHooks(t)
	DiffReplayInput = func(ctx context.Context, harness string, input []byte) (DiffSideObs, error) {
		return DiffSideObs{}, context.DeadlineExceeded
	}
	files := []regressFile{{sha: hex.EncodeToString(sumSHA([]byte("a"))), bytes: []byte("a")}}
	got, err := ReplayDifferential(context.Background(), "/left.bin", "/right.bin", files, 5*time.Second, nil)
	if err == nil {
		t.Fatal("timeout must fail closed")
	}
	if got.Complete || got.Verdict == "no_divergence_on_inputs" {
		t.Fatalf("timeout sold as match: %+v", got)
	}
}

func TestReplayDifferentialIgnoresWorkerReport(t *testing.T) {
	restoreDiffHooks(t)
	DiffReplayInput = func(ctx context.Context, harness string, input []byte) (DiffSideObs, error) {
		if harness == "/right.bin" {
			return DiffSideObs{Crash: true, Bucket: "crash|asan|use-after-free", SanitizerClass: "asan"}, nil
		}
		return DiffSideObs{}, nil
	}
	worker := &DiffWorkerReport{Verdict: "no_divergence_on_inputs", Note: "worker says match"}
	complete := true
	worker.Complete = &complete
	files := []regressFile{{sha: hex.EncodeToString(sumSHA([]byte("boom"))), bytes: []byte("boom")}}
	got, err := ReplayDifferential(context.Background(), "/left.bin", "/right.bin", files, 5*time.Second, worker)
	if err != nil {
		t.Fatal(err)
	}
	if !got.WorkerReportIgnored {
		t.Fatal("worker report must be marked ignored")
	}
	if got.Divergences != 1 || got.Verdict != "divergence" {
		t.Fatalf("worker CLEAN must not hide coordinator divergence: %+v", got)
	}
}

func TestReplayDifferentialWorkerClaimedDivergenceIgnoredOnMatch(t *testing.T) {
	restoreDiffHooks(t)
	DiffReplayInput = func(ctx context.Context, harness string, input []byte) (DiffSideObs, error) {
		return DiffSideObs{}, nil
	}
	worker := &DiffWorkerReport{Verdict: "divergence", Divergences: []byte(`[{"kind":"crash_class"}]`)}
	files := []regressFile{{sha: hex.EncodeToString(sumSHA([]byte("ok"))), bytes: []byte("ok")}}
	got, err := ReplayDifferential(context.Background(), "/left.bin", "/right.bin", files, 5*time.Second, worker)
	if err != nil {
		t.Fatal(err)
	}
	if got.Divergences != 0 || got.Verdict != "no_divergence_on_inputs" {
		t.Fatalf("worker divergence claim must not be recorded: %+v", got)
	}
}

func TestRejectDiffPaidOrPool(t *testing.T) {
	if err := RejectDiffPaidOrPool(DiffRequest{PoolDistributed: true}); err == nil {
		t.Fatal("pool differential must be rejected")
	}
	if err := RejectDiffPaidOrPool(DiffRequest{BudgetHMC: 20}); err == nil {
		t.Fatal("paid differential must be rejected")
	}
	if err := RejectDiffPaidOrPool(DiffRequest{}); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareDifferentialRejectsCatalogFamilyMismatch(t *testing.T) {
	restoreDiffHooks(t)
	DiffEnsureCatalogHarness = func(ctx context.Context, repoRoot, targetID string) (string, error) {
		t.Fatal("mismatched family must fail before harness build")
		return "", nil
	}
	root := RepoRoot()
	_, _, _, _, err := PrepareDifferential(context.Background(), root, t.TempDir(), DiffRequest{
		LeftTargetID: "yajl", RightTargetID: "cjson",
	})
	if err == nil {
		t.Fatal("yajl vs cjson must fail family check")
	}
}

func TestPrepareDifferentialAcceptsYajlPair(t *testing.T) {
	restoreDiffHooks(t)
	DiffEnsureCatalogHarness = func(ctx context.Context, repoRoot, targetID string) (string, error) {
		return filepath.Join(t.TempDir(), targetID+".bin"), nil
	}
	root := RepoRoot()
	fam, err := DiffCatalogFamily(root, "yajl", "yajl-210")
	if err != nil {
		t.Fatal(err)
	}
	if fam != "yajl_stdin" {
		t.Fatalf("family=%q", fam)
	}
	prep, left, right, files, err := PrepareDifferential(context.Background(), root, t.TempDir(), DiffRequest{
		LeftTargetID: "yajl", RightTargetID: "yajl-210",
	})
	if err != nil {
		t.Fatal(err)
	}
	if prep.Family != "yajl_stdin" || left == "" || right == "" || len(files) == 0 {
		t.Fatalf("prep=%+v files=%d", prep, len(files))
	}
	seeds, err := loadDiffCatalogSeeds(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(seeds) <= 12 {
		t.Fatalf("catalog differential must replay the frozen product seeds, got %d (silent 12-seed sample)", len(seeds))
	}
	if len(files) != len(seeds) {
		t.Fatalf("catalog prepare files=%d seeds=%d", len(files), len(seeds))
	}
}

func TestPrepareDifferentialRejectsInputOverflow(t *testing.T) {
	restoreDiffHooks(t)
	DiffEnsureCatalogHarness = func(ctx context.Context, repoRoot, targetID string) (string, error) {
		return filepath.Join(t.TempDir(), targetID+".bin"), nil
	}
	hexes := make([]string, 0, diffMaxFiles+1)
	for i := 0; i < diffMaxFiles+1; i++ {
		hexes = append(hexes, hex.EncodeToString([]byte{byte(i + 1)}))
	}
	_, _, _, _, err := PrepareDifferential(context.Background(), RepoRoot(), t.TempDir(), DiffRequest{
		LeftTargetID: "yajl", RightTargetID: "yajl-210", InputsHex: hexes,
	})
	if err == nil {
		t.Fatal("inputs_hex overflow must fail closed instead of dropping later inputs")
	}

	data := t.TempDir()
	corpus := filepath.Join(data, "corpus")
	if err := os.Mkdir(corpus, 0o755); err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	left := filepath.Join(repo, "left.bin")
	right := filepath.Join(repo, "right.bin")
	if err := os.WriteFile(left, []byte("left"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(right, []byte("right"), 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < diffMaxFiles+1; i++ {
		name := filepath.Join(corpus, hex.EncodeToString([]byte{byte(i + 1)}))
		if err := os.WriteFile(name, []byte{byte(i + 1)}, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	_, _, _, _, err = PrepareDifferential(context.Background(), repo, data, DiffRequest{
		Family: "demo", LeftHarness: left, RightHarness: right, CorpusDir: corpus,
	})
	if err == nil {
		t.Fatal("corpus_dir overflow must fail closed instead of dropping later inputs")
	}

	oversize := t.TempDir()
	corpus2 := filepath.Join(oversize, "corpus")
	if err := os.Mkdir(corpus2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corpus2, "ok.bin"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corpus2, "too-big.bin"), make([]byte, diffMaxFileBytes+1), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, _, _, err = PrepareDifferential(context.Background(), repo, oversize, DiffRequest{
		Family: "demo", LeftHarness: left, RightHarness: right, CorpusDir: corpus2,
	})
	if err == nil {
		t.Fatal("oversized corpus file must fail closed instead of being skipped")
	}
}

func TestPrepareDifferentialLocalHarnessEscape(t *testing.T) {
	data := t.TempDir()
	repo := t.TempDir()
	outside := filepath.Join(t.TempDir(), "evil.bin")
	if err := os.WriteFile(outside, []byte("not-a-harness"), 0o755); err != nil {
		t.Fatal(err)
	}
	left := filepath.Join(repo, "left.bin")
	if err := os.WriteFile(left, []byte("left"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, _, _, err := PrepareDifferential(context.Background(), repo, data, DiffRequest{
		Family: "demo", LeftHarness: left, RightHarness: outside,
		InputsHex: []string{hex.EncodeToString([]byte("seed"))},
	})
	if err == nil {
		t.Fatal("harness outside repo/data must be rejected")
	}
}

func TestReplayDifferentialDeskOptOutCannotMatchWithoutCage(t *testing.T) {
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
	left := filepath.Join(dir, "left.bin")
	right := filepath.Join(dir, "right.bin")
	for _, bin := range []string{left, right} {
		cmd := exec.Command("clang", "-O0", "-o", bin, src)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("clang: %v\n%s", err, out)
		}
	}
	files := []regressFile{{sha: hex.EncodeToString(sumSHA([]byte("ok"))), bytes: []byte("ok")}}
	got, err := ReplayDifferential(context.Background(), left, right, files, 10*time.Second, nil)
	if err == nil {
		t.Fatalf("differential replay with desk isolate opt-out must not match without a cage: %+v", got)
	}
	if got.Complete || got.Verdict == "no_divergence_on_inputs" {
		t.Fatalf("unsandboxed differential marked complete: %+v", got)
	}
	low := strings.ToLower(err.Error())
	if !strings.Contains(low, "bwrap") && !strings.Contains(low, "isolate") && !strings.Contains(low, "sandbox") {
		t.Fatalf("differential replay must fail closed on the cage, got %v", err)
	}
}

func TestCampaignConfigRejectsHuntDiffWithoutSides(t *testing.T) {
	_, _, err := CampaignConfig(context.Background(), RepoRoot(), CreateRequest{
		Package: DiffPackageKey, TargetID: "yajl", Catalog: true, BudgetHMC: 20,
	})
	if err == nil {
		t.Fatal("hunt_diff must fail closed without two catalog ids or two harnesses")
	}
}

func TestPaidDiffCampaignConfigCatalogPair(t *testing.T) {
	cfg, title, err := CampaignConfig(context.Background(), RepoRoot(), CreateRequest{
		Package: DiffPackageKey, LeftTargetID: "yajl", RightTargetID: "yajl-210",
		InputsHex: []string{"7b7d"}, BudgetHMC: 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg["hunt_package"] != DiffPackageKey {
		t.Fatalf("package=%v", cfg["hunt_package"])
	}
	if cfg["pool_distributed"] != false || cfg["hunt_diff_coordinator_recheck"] != true {
		t.Fatalf("paid differential must stay on coordinator recheck: %#v", cfg)
	}
	if title == "" {
		t.Fatal("missing title")
	}
	files, err := PaidDiffFilesFromConfig(cfg)
	if err != nil || len(files) != 1 {
		t.Fatalf("frozen inputs: %v %d", err, len(files))
	}
}

func TestPaidDiffCampaignConfigRejectsOverflowAndFamily(t *testing.T) {
	hexes := make([]string, 0, diffMaxFiles+1)
	for i := 0; i < diffMaxFiles+1; i++ {
		hexes = append(hexes, hex.EncodeToString([]byte{byte(i + 1)}))
	}
	_, _, err := CampaignConfig(context.Background(), RepoRoot(), CreateRequest{
		Package: DiffPackageKey, LeftTargetID: "yajl", RightTargetID: "yajl-210", InputsHex: hexes,
	})
	if err == nil {
		t.Fatal("cap overflow must fail closed")
	}
	_, _, err = CampaignConfig(context.Background(), RepoRoot(), CreateRequest{
		Package: DiffPackageKey, LeftTargetID: "yajl", RightTargetID: "cjson", InputsHex: []string{"7b7d"},
	})
	if err == nil {
		t.Fatal("mismatched family must fail closed")
	}
}

func TestCustomerDiffResultIsNotEquivalence(t *testing.T) {
	got := CustomerDiffResult(DiffResult{Verdict: "no_divergence_on_inputs", Complete: true, Family: "yajl_stdin"})
	if got["equivalent"] != false {
		t.Fatalf("no-divergence labeled equivalent: %#v", got)
	}
	if got["verdict"] != "no_divergence_on_inputs" {
		t.Fatalf("verdict=%v", got["verdict"])
	}
	note, _ := got["assurance_note"].(string)
	if !strings.Contains(strings.ToLower(note), "not equivalence") && !strings.Contains(strings.ToLower(note), "not a proof") {
		t.Fatalf("assurance=%q", note)
	}
}

func sumSHA(b []byte) []byte {
	s := sha256.Sum256(b)
	return s[:]
}
