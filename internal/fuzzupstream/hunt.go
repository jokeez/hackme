package fuzzupstream

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// HuntOptions configures a CVE hunt run.
type HuntOptions struct {
	RepoRoot         string
	OutDir           string
	TargetIDs        []string
	BudgetIterations int
	TimeLimitSec     int
	MaxInputBytes    int
	PriorityMax      int
	// ShareWall divides TimeLimitSec across targets (legacy). Default false:
	// each target gets the full TimeLimitSec wall clock.
	ShareWall bool
	// MutatorDictFn supplies a domain dictionary per target id (optional).
	// Wired from hunt.MutatorDictForTarget by oss_cve_hunt to avoid import cycles.
	MutatorDictFn func(targetID string) []byte
	// CorpusRoot overrides per-target corpus dir parent (default OutDir).
	CorpusRoot string
	// HarnessVariant selects shallow vs deep_v1 drivers (env HACKME_OSS_HARNESS_VARIANT).
	HarnessVariant string
	// Runner, when set, executes each research harness input under the Hunt isolate.
	Runner HarnessRunner
	// FailClosed refuses CLEAN when any exec/isolate/timeout fails.
	FailClosed bool
	// RequireIsolate fail-closes RunHunt when Runner is missing. Hub/coordinator
	// OSS research sets this; a local desk CLI may leave it off.
	RequireIsolate bool
	// ExecErrorLog, when set, receives the text of infra errors. It stays out of
	// ROLLUP.json, which feeds published reports.
	ExecErrorLog io.Writer
}

func clipLogText(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// ShareWallFromEnv returns true when HACKME_OSS_SHARE_WALL is a truthy value.
func ShareWallFromEnv() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_OSS_SHARE_WALL")))
	switch v {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// huntParentSlackSec covers build lookups, corpus loading and the last in-flight
// exec of each target. Without it the parent deadline fired during the final
// target's exec, and fail-closed Hunt counted that as an infra error.
const huntParentSlackSec = 60

// huntParentWallSec bounds the whole run so each target ends on its own deadline.
func huntParentWallSec(limitSec, targets int, shareWall bool) int {
	if limitSec <= 0 {
		limitSec = 600
	}
	if targets < 1 {
		targets = 1
	}
	total := limitSec * targets
	if shareWall && targets > 1 {
		per := limitSec / targets
		if per < 30 {
			per = 30
		}
		total = per * targets
		if total < limitSec {
			total = limitSec
		}
	}
	if total < limitSec {
		total = limitSec
	}
	return total + huntParentSlackSec*targets
}

// RunHunt builds and fuzzes OSS targets; writes per-target + rollup JSON.
func RunHunt(ctx context.Context, opts HuntOptions) (rollup *RollupReport, err error) {
	if opts.RepoRoot == "" {
		opts.RepoRoot = "."
	}
	manifest, err := LoadManifest(opts.RepoRoot)
	if err != nil {
		return nil, err
	}
	if opts.BudgetIterations <= 0 {
		opts.BudgetIterations = manifest.Defaults.BudgetIterations
	}
	if opts.TimeLimitSec <= 0 {
		opts.TimeLimitSec = manifest.Defaults.TimeLimitSec
	}
	if opts.MaxInputBytes <= 0 {
		opts.MaxInputBytes = manifest.Defaults.MaxInputBytes
	}
	if opts.OutDir == "" {
		opts.OutDir = filepath.Join(opts.RepoRoot, "reports", "oss-cve", time.Now().UTC().Format("20060102T150405Z"))
	}
	if err := os.MkdirAll(opts.OutDir, 0o755); err != nil {
		return nil, err
	}
	if opts.RequireIsolate && opts.Runner == nil {
		return nil, fmt.Errorf("fuzzupstream: OSS research Hunt requires the isolate runner")
	}
	if opts.CorpusRoot == "" {
		opts.CorpusRoot = opts.OutDir
	}

	targets := selectTargets(manifest, opts)
	if len(targets) == 0 {
		return nil, fmt.Errorf("fuzzupstream: no hunt targets selected")
	}
	seeds := seedsFromManifest(manifest)

	shareWall := opts.ShareWall || ShareWallFromEnv()
	parentSec := huntParentWallSec(opts.TimeLimitSec, len(targets), shareWall)
	ctx, cancel := context.WithTimeout(ctx, time.Duration(parentSec)*time.Second)
	defer cancel()

	rollup = &RollupReport{
		StartedAt: time.Now().UTC().Format(time.RFC3339),
		OutDir:    opts.OutDir,
		Targets:   []HuntReport{},
		Verdict:   "CLEAN",
	}

	for _, t := range targets {
		t = ApplyHarnessVariant(t, opts.HarnessVariant)
		bin, clone, berr := BuildTarget(ctx, opts.RepoRoot, t)
		if berr != nil {
			rollup.BuildErrors = append(rollup.BuildErrors, fmt.Sprintf("%s: %v", t.ID, berr))
			continue
		}
		perTarget := opts.TimeLimitSec
		if perTarget <= 0 {
			perTarget = 600
		}
		if shareWall && len(targets) > 1 {
			perTarget = opts.TimeLimitSec / len(targets)
			if perTarget < 30 {
				perTarget = 30
			}
		}
		runOpts := HuntRunOptions{
			DetectLeaks: DetectLeaksEnabled(),
			CorpusDir:   filepath.Join(opts.CorpusRoot, t.ID, "corpus"),
			Runner:      opts.Runner,
			FailClosed:  opts.FailClosed || opts.RequireIsolate,
		}
		if opts.Runner != nil {
			runOpts.PersistentBatch = false
		}
		if w := opts.ExecErrorLog; w != nil {
			id := t.ID
			runOpts.OnExecError = func(i int, err error, tail string) {
				fmt.Fprintf(w, "infra error: %s iter=%d at=%s err=%q output=%q\n", id, i,
					time.Now().UTC().Format(time.RFC3339), clipLogText(err.Error(), 400), clipLogText(tail, 300))
			}
		}
		if opts.MutatorDictFn != nil {
			runOpts.MutatorDict = opts.MutatorDictFn(t.ID)
		}
		// Also pull persistent research corpus (libFuzzer / prior nights) when present.
		if extra := loadExtraSeedDirs(opts.RepoRoot, t.ID); len(extra) > 0 {
			runOpts.ExtraSeedDirs = extra
		}
		runOpts.ClonePath = clone
		rep, herr := HuntWithOptions(ctx, opts.RepoRoot, t, bin, seeds, opts.BudgetIterations, opts.MaxInputBytes, perTarget, runOpts)
		if herr != nil {
			rollup.BuildErrors = append(rollup.BuildErrors, fmt.Sprintf("%s hunt: %v", t.ID, herr))
			// Keep a confirmed crash even when a later exec/isolate failure
			// aborted the rest of the budget. Dropping it would hide HOLD.
			if rep == nil || (len(rep.Crashes) == 0 && rep.Verdict != "CVE_CANDIDATE") {
				continue
			}
		}
		rep.ClonePath = clone
		rep.BinaryPath = bin
		rep.HarnessVariant = t.HarnessVariant
		rep.Driver = t.Driver
		crashDir := filepath.Join(opts.OutDir, t.ID, "crashes")
		for i := range rep.Crashes {
			p, _ := SaveCrashArtifact(crashDir, rep.Crashes[i])
			rep.Crashes[i].ArtifactPath = p
		}
		targetPath := filepath.Join(opts.OutDir, t.ID, "HUNT_REPORT.json")
		b, _ := json.MarshalIndent(rep, "", "  ")
		_ = os.WriteFile(targetPath, append(b, '\n'), 0o644)
		rollup.Targets = append(rollup.Targets, *rep)
		if rep.Verdict == "CVE_CANDIDATE" {
			rollup.Verdict = "CVE_CANDIDATE"
			rollup.CVECandidates = append(rollup.CVECandidates, t.ID)
		} else if herr != nil {
			// Incomplete target stays out of CleanTargets.
		} else if rep.Verdict == "INFORMATIONAL" {
			rollup.InformationalTargets = append(rollup.InformationalTargets, t.ID)
		} else {
			rollup.CleanTargets = append(rollup.CleanTargets, t.ID)
		}
	}
	rollup.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	if err := finishHuntRollup(rollup); err != nil {
		rb, _ := json.MarshalIndent(rollup, "", "  ")
		_ = os.WriteFile(filepath.Join(opts.OutDir, "ROLLUP.json"), append(rb, '\n'), 0o644)
		return rollup, err
	}
	rb, _ := json.MarshalIndent(rollup, "", "  ")
	_ = os.WriteFile(filepath.Join(opts.OutDir, "ROLLUP.json"), append(rb, '\n'), 0o644)
	return rollup, nil
}

// finishHuntRollup sets the wave verdict from completed targets. A target that
// failed build or exec is not CLEAN, even when another target finished with no
// ASAN crash. CVE_CANDIDATE still wins so disclosure HOLD is not dropped.
func finishHuntRollup(rollup *RollupReport) error {
	if rollup == nil {
		return fmt.Errorf("fuzzupstream: missing hunt rollup")
	}
	if len(rollup.Targets) == 0 {
		rollup.Verdict = "ERROR"
		rollup.Summary = "ERROR — no target completed successfully (build/exec failures)."
		return fmt.Errorf("fuzzupstream: no hunt targets completed: %v", rollup.BuildErrors)
	}
	if rollup.Verdict == "CVE_CANDIDATE" {
		rollup.Summary = "HOLD — native CVE candidate(s). Responsible disclosure required before publish."
	} else if len(rollup.InformationalTargets) > 0 {
		rollup.Verdict = "INFORMATIONAL"
		rollup.Summary = "INFORMATIONAL — UBSan-only findings (not CVE-class). See per-target reports."
	} else {
		rollup.Verdict = "CLEAN"
		rollup.Summary = "CLEAN — no ASAN crash in budget. Publish as methodology case study."
	}
	if len(rollup.BuildErrors) == 0 {
		return nil
	}
	if rollup.Verdict == "CVE_CANDIDATE" {
		rollup.Summary = "HOLD — native CVE candidate(s). Responsible disclosure required before publish. Some targets failed build/exec; this wave is not CLEAN."
		return nil
	}
	rollup.Verdict = "ERROR"
	rollup.Summary = "ERROR — hunt incomplete (build/exec failures). CLEAN is not claimed."
	return nil
}

// RollupReport aggregates multi-target hunt.
type RollupReport struct {
	StartedAt            string       `json:"started_at"`
	FinishedAt           string       `json:"finished_at"`
	OutDir               string       `json:"out_dir"`
	Verdict              string       `json:"verdict"`
	Summary              string       `json:"summary"`
	CVECandidates        []string     `json:"cve_candidates,omitempty"`
	InformationalTargets []string     `json:"informational_targets,omitempty"`
	CleanTargets         []string     `json:"clean_targets,omitempty"`
	BuildErrors          []string     `json:"build_errors,omitempty"`
	Targets              []HuntReport `json:"targets"`
}

func selectTargets(m *Manifest, opts HuntOptions) []Target {
	if len(opts.TargetIDs) > 0 {
		var out []Target
		for _, id := range opts.TargetIDs {
			t, err := m.TargetByID(id)
			if err == nil {
				out = append(out, t)
			}
		}
		return out
	}
	var out []Target
	for _, t := range m.Targets {
		if opts.PriorityMax > 0 && t.Priority > opts.PriorityMax {
			continue
		}
		out = append(out, t)
	}
	return out
}

func seedsFromManifest(m *Manifest) [][]byte {
	var seeds [][]byte
	for _, s := range m.Seeds {
		seeds = append(seeds, []byte(s))
	}
	return seeds
}

// TargetIDsFromFlags parses comma-separated target list.
func TargetIDsFromFlags(s string) []string {
	if strings.TrimSpace(s) == "" || strings.EqualFold(s, "all") {
		return nil
	}
	parts := strings.Split(s, ",")
	var out []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// NightlyTargetIDs picks count targets from rotation queue by day offset.
func (m *Manifest) NightlyTargetIDs(dayOffset int, count int) []string {
	if m == nil || m.Rotation == nil || len(m.Rotation.Queue) == 0 {
		return nil
	}
	if count <= 0 {
		count = 2
	}
	q := m.Rotation.Queue
	n := len(q)
	start := dayOffset % n
	if start < 0 {
		start = -start
	}
	var out []string
	for i := 0; i < count && i < n; i++ {
		out = append(out, q[(start+i)%n])
	}
	return out
}
