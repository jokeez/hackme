package hunt

import (
	"context"
	"fmt"
	"os"
	"strings"

	"hackme/internal/fuzzupstream"
)

const (
	// MSANPackageKey is the explicit paid MemorySanitizer Hunt SKU.
	MSANPackageKey = "hunt_msan"
	// MSANBudgetHMC is the conservative list price. MSAN work is a coordinator
	// rebuild + corpus replay, not ASAN coverage-guided pool Hunt.
	MSANBudgetHMC = 40.0
	// MSANMinBudgetHMC is the create floor for hunt_msan.
	MSANMinBudgetHMC = 30.0
	msanBudgetShards = 256
	msanLocalIter    = 256
	msanLocalSec     = 3600
	msanTriageNote   = "MSAN hits are triage-only. Verdict is never CVE_CANDIDATE and never an automatic bounty. Uninstrumented libc/libstdc++ often yields false positives — confirm before any claim. ASAN showmap remains the coverage deliverable."
)

// EnsureMSANHarness rebuilds the catalog MSAN driver. Tests replace this.
var EnsureMSANHarness = defaultEnsureMSANHarness

// ReplayMSANInput rebuilds the MSAN harness and replays one input. Tests replace this.
var ReplayMSANInput = defaultReplayMSANInput

// PaidMSANHarnessRunner is the isolate runner for paid local MSAN replay.
// Tests replace this. Catalog MSAN must never bare-exec on the hub/node.
var PaidMSANHarnessRunner = IsolatedHarnessRunner

// MSANPoolSchedulingEnabled reports the reserved pool flag. Default off.
// This release still refuses pool_distributed MSAN even when the flag is on,
// because ASAN pool workers must not be sold as MSAN.
func MSANPoolSchedulingEnabled() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_HUNT_MSAN_POOL")))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

// IsMSANPackage reports the explicit MSAN Hunt SKU.
func IsMSANPackage(pkg string) bool {
	switch strings.TrimSpace(strings.ToLower(pkg)) {
	case MSANPackageKey, "msan":
		return true
	default:
		return false
	}
}

// IsMSANHunt reports a campaign that requested the MSAN lane.
func IsMSANHunt(cfg map[string]any) bool {
	if cfg == nil {
		return false
	}
	if IsMSANPackage(cfgString(cfg, "hunt_package")) {
		return true
	}
	for _, key := range []string{"hunt_sanitizer", "hunt_lane", "sanitizer", "lane"} {
		if strings.EqualFold(strings.TrimSpace(cfgString(cfg, key)), "msan") {
			return true
		}
	}
	profile := strings.ToLower(strings.TrimSpace(cfgString(cfg, "hunt_sanitizer_profile")))
	return profile == "msan" || strings.HasPrefix(profile, "msan+")
}

// ResolveHuntCreatePackage picks the Hunt SKU from package / sanitizer / lane.
// Default Hunt stays hunt_lite ASAN. MSAN requires an explicit request.
func ResolveHuntCreatePackage(req CreateRequest) (string, error) {
	pkg := strings.TrimSpace(strings.ToLower(req.Package))
	san := strings.TrimSpace(strings.ToLower(req.Sanitizer))
	lane := strings.TrimSpace(strings.ToLower(req.Lane))
	if san == "tsan" || lane == "tsan" || pkg == "hunt_tsan" || pkg == "tsan" {
		return "", fmt.Errorf("hunt: TSAN is not a paid Hunt lane")
	}
	if IsDiffPackage(pkg) || lane == "differential" || lane == "diff" {
		if san == "msan" || lane == "msan" {
			return "", fmt.Errorf("hunt: hunt_diff stays ASAN coordinator recheck; MSAN is a separate triage SKU")
		}
		return DiffPackageKey, nil
	}
	if IsHirePackage(pkg) || lane == "harness" || lane == "hire" {
		if san == "msan" || lane == "msan" || IsMSANPackage(pkg) {
			return "", fmt.Errorf("hunt: hunt_harness stays ASAN Hunt Lite after the harness build; MSAN is a separate triage SKU")
		}
		return HirePackageKey, nil
	}
	wantMSAN := san == "msan" || lane == "msan" || IsMSANPackage(pkg)
	if !wantMSAN {
		if pkg == "" {
			return "hunt_lite", nil
		}
		return pkg, nil
	}
	if pkg != "" && !IsMSANPackage(pkg) {
		return "", fmt.Errorf("hunt: MSAN requires package hunt_msan (got %q); ASAN packages stay ASAN", req.Package)
	}
	if san != "" && san != "msan" {
		return "", fmt.Errorf("hunt: hunt_msan cannot use sanitizer %q", req.Sanitizer)
	}
	if lane != "" && lane != "msan" {
		return "", fmt.Errorf("hunt: hunt_msan cannot use lane %q", req.Lane)
	}
	return MSANPackageKey, nil
}

// ApplyMSANDefaults stamps the MSAN triage lane. It does not enable ASAN coverage engines.
func ApplyMSANDefaults(cfg map[string]any) {
	if cfg == nil {
		return
	}
	cfg["hunt_package"] = MSANPackageKey
	cfg["hunt_sanitizer"] = "msan"
	cfg["hunt_lane"] = "msan"
	cfg["hunt_sanitizer_profile"] = "msan"
	cfg["hunt_detect_leaks"] = false
	cfg["triage_only"] = true
	cfg["hunt_msan_pool"] = false
	cfg["coverage_proven"] = false
	cfg["showmap_instrumented"] = false
	cfg["hunt_edge_pay"] = "none"
	cfg["showmap_instrument_note"] = "MSAN does not sell coverage. ASAN showmap proof stays the coverage deliverable."
	cfg["hunt_msan_note"] = msanTriageNote
	cfg["bounty_requires_native"] = true
	if _, ok := cfg["hunt_trim"]; !ok {
		cfg["hunt_trim"] = true
	}
}

// PrepareMSANHunt fail-closes unless the target is catalog C/C++ and the MSAN harness builds.
func PrepareMSANHunt(ctx context.Context, repoRoot string, req CreateRequest, cfg map[string]any, targetID, sourceRel, huntSource string) error {
	if req.PoolDistributed {
		return fmt.Errorf("hunt: MSAN pool scheduling is off (HACKME_HUNT_MSAN_POOL default off); this release is coordinator MSAN replay only — refusing pool_distributed so ASAN is not sold as MSAN")
	}
	if huntSource == "inventory" || (req.Inventory != nil && strings.TrimSpace(req.Inventory.Path) != "") {
		lang := SourceLanguage(sourceRel)
		if lang == "rust" {
			return fmt.Errorf("hunt: MSAN lane is C/C++ only")
		}
		return fmt.Errorf("hunt: MSAN Hunt is catalog C/C++ only in this release")
	}
	t, err := CatalogTarget(repoRoot, targetID)
	if err != nil {
		return err
	}
	if fuzzupstream.TargetLanguage(t) == "rust" {
		return fmt.Errorf("hunt: MSAN lane is C/C++ only")
	}
	if _, _, err := EnsureMSANHarness(ctx, repoRoot, t); err != nil {
		return fmt.Errorf("hunt: MSAN harness build failed (no ASAN fallback): %w", err)
	}
	if cfg != nil {
		cfg["msan_harness_ready"] = true
	}
	return nil
}

func defaultEnsureMSANHarness(ctx context.Context, repoRoot string, t fuzzupstream.Target) (string, string, error) {
	if fuzzupstream.TargetLanguage(t) == "rust" {
		return "", "", fmt.Errorf("fuzzupstream: MSAN lane is C/C++ only")
	}
	return fuzzupstream.BuildTargetMSAN(ctx, repoRoot, t)
}

func defaultReplayMSANInput(ctx context.Context, repoRoot, targetID string, input []byte) (ReplayShardResult, error) {
	defer withForcedHuntCage()()
	out := ReplayShardResult{}
	targetID = strings.TrimSpace(targetID)
	if targetID == "" {
		return out, fmt.Errorf("hunt msan replay: target_id required")
	}
	if len(input) == 0 {
		return out, fmt.Errorf("hunt msan replay: empty input")
	}
	t, err := CatalogTarget(repoRoot, targetID)
	if err != nil {
		return out, err
	}
	if fuzzupstream.TargetLanguage(t) == "rust" {
		return out, fmt.Errorf("hunt: MSAN lane is C/C++ only")
	}
	bin, _, err := EnsureMSANHarness(ctx, repoRoot, t)
	if err != nil {
		return out, fmt.Errorf("hunt msan replay: MSAN harness build failed (no ASAN fallback): %w", err)
	}
	opts := fuzzupstream.DefaultRunInputOpts()
	opts.DetectLeaks = false
	opts.MaxInput = 65536
	opts.Runner = IsolatedHarnessRunner()
	crash, info, tail, runErr := fuzzupstream.RunInputDetailed(ctx, bin, input, opts)
	out.ExecDone = 1
	if runErr != nil && !crash {
		return out, fmt.Errorf("hunt msan replay run: %w", runErr)
	}
	if !crash {
		return out, nil
	}
	if info.Class == "" {
		info = fuzzupstream.ClassifySanitizer(tail)
	}
	if info.Class == "" {
		info.Class = "msan"
		info.Subtype = "signal"
	}
	info.Security = false
	out.Crash = true
	out.SanitizerInfo = info
	out.Sanitizer = strings.TrimSpace(info.Raw)
	if out.Sanitizer == "" {
		out.Sanitizer = "msan"
	}
	out.Trap = fuzzupstream.FormatHuntTrap(info)
	out.CrashInput = append([]byte(nil), input...)
	out.CrashInputOriginalLen = len(input)
	return out, nil
}

// LocalMSANRun rebuilds the MSAN harness and replays the seed corpus. Hits stay triage-only.
// Paid local replay uses the same isolate runner as coordinator Hunt replay and
// fail-closes on exec/runtime errors so a skipped seed cannot settle as CLEAN.
func LocalMSANRun(ctx context.Context, repoRoot, targetID string, wallSec int) (*fuzzupstream.HuntReport, error) {
	defer withForcedHuntCage()()
	t, err := CatalogTarget(repoRoot, targetID)
	if err != nil {
		return nil, err
	}
	if fuzzupstream.TargetLanguage(t) == "rust" {
		return nil, fmt.Errorf("hunt: MSAN lane is C/C++ only")
	}
	if wallSec <= 0 {
		wallSec = 120
	}
	bin, clonePath, err := EnsureMSANHarness(ctx, repoRoot, t)
	if err != nil {
		return nil, fmt.Errorf("hunt: MSAN harness build failed (no ASAN fallback): %w", err)
	}
	runner := PaidMSANHarnessRunner()
	if runner == nil {
		return nil, fmt.Errorf("hunt: paid MSAN replay requires the isolate runner")
	}
	msan, err := fuzzupstream.RunMSANCorpusSessionOpts(ctx, repoRoot, t, "", 256, wallSec, fuzzupstream.MSANSessionOpts{
		Runner:      runner,
		FailClosed:  true,
		BinaryPath:  bin,
		ClonePath:   clonePath,
		DetectLeaks: false,
	})
	if err != nil {
		return nil, fmt.Errorf("hunt: MSAN harness build or replay failed (no ASAN fallback): %w", err)
	}
	return huntReportFromMSAN(t, msan), nil
}

func huntReportFromMSAN(t fuzzupstream.Target, msan *fuzzupstream.MSANReport) *fuzzupstream.HuntReport {
	rep := &fuzzupstream.HuntReport{
		TargetID: t.ID,
		Title:    t.Title,
		Repo:     t.Repo,
		Language: fuzzupstream.TargetLanguage(t),
		Driver:   t.Driver,
		Verdict:  "CLEAN",
	}
	if msan == nil {
		return rep
	}
	rep.Iterations = msan.SeedsTried
	rep.ElapsedSec = msan.ElapsedSec
	rep.BinaryPath = msan.BinaryPath
	rep.HarnessVariant = msan.HarnessVariant
	rep.Crashes = append([]fuzzupstream.CrashFinding(nil), msan.Hits...)
	switch strings.TrimSpace(msan.Verdict) {
	case "MSAN_TRIAGE", "MSAN_FP_SUSPECT":
		rep.Verdict = msan.Verdict
	default:
		if len(msan.Hits) > 0 {
			rep.Verdict = "MSAN_TRIAGE"
		} else {
			rep.Verdict = "CLEAN"
		}
	}
	return rep
}

// MSANTriageNote is customer-facing copy for reports and create responses.
func MSANTriageNote() string {
	return msanTriageNote
}
