package hunt

import (
	"context"
	"fmt"
	"strings"
	"time"

	"hackme/internal/fuzzengine"
	"hackme/internal/fuzzupstream"
)

// LocalAutorunState is persisted in campaign summary_json between autorunner ticks.
type LocalAutorunState struct {
	IterationsDone int    `json:"hunt_local_iterations"`
	CrashesFound   int    `json:"hunt_local_crashes"`
	Verdict        string `json:"hunt_local_verdict,omitempty"`
	StartedAt      int64  `json:"hunt_local_started_at"`
	Completed      bool   `json:"hunt_local_done"`
	LastTickAt     int64  `json:"hunt_local_last_tick_at"`
}

// ParseLocalAutorunState reads overnight progress from campaign summary.
func ParseLocalAutorunState(summary map[string]any) LocalAutorunState {
	st := LocalAutorunState{}
	if summary == nil {
		return st
	}
	st.IterationsDone = int(cfgInt(summary, "hunt_local_iterations"))
	st.CrashesFound = int(cfgInt(summary, "hunt_local_crashes"))
	st.Verdict = strings.TrimSpace(cfgString(summary, "hunt_local_verdict"))
	st.StartedAt = int64(cfgInt(summary, "hunt_local_started_at"))
	st.LastTickAt = int64(cfgInt(summary, "hunt_local_last_tick_at"))
	st.Completed = cfgTruthy(summary["hunt_local_done"])
	return st
}

// LocalAutorunStateToSummary merges state into summary map for DB persistence.
func LocalAutorunStateToSummary(summary map[string]any, st LocalAutorunState) map[string]any {
	if summary == nil {
		summary = map[string]any{}
	}
	summary["hunt_local_iterations"] = st.IterationsDone
	summary["hunt_local_crashes"] = st.CrashesFound
	summary["hunt_local_verdict"] = st.Verdict
	summary["hunt_local_started_at"] = st.StartedAt
	summary["hunt_local_last_tick_at"] = st.LastTickAt
	summary["hunt_local_done"] = st.Completed
	summary["runs_done"] = st.IterationsDone
	return summary
}

// LocalAutorunTick runs one batch of node-local Hunt iterations for overnight mode.
func LocalAutorunTick(ctx context.Context, repoRoot string, cfg map[string]any, st LocalAutorunState, now int64) (LocalAutorunState, *fuzzupstream.HuntReport, error) {
	defer withForcedHuntCage()()
	if st.Completed {
		return st, nil, nil
	}
	targetID := strings.TrimSpace(cfgString(cfg, "upstream_target_id"))
	if targetID == "" {
		return st, nil, fmt.Errorf("hunt local autorun: upstream_target_id required")
	}
	pkgKey := PackageKeyFromConfig(cfg)
	if IsMSANHunt(cfg) || IsMSANPackage(pkgKey) {
		rep, err := LocalMSANRun(ctx, repoRoot, targetID, LocalRunTimeLimitFromConfig(cfg, pkgKey))
		if err != nil {
			return st, nil, err
		}
		if st.StartedAt == 0 {
			st.StartedAt = now
		}
		st.IterationsDone += rep.Iterations
		st.CrashesFound += len(rep.Crashes)
		st.Verdict = rep.Verdict
		st.LastTickAt = now
		st.Completed = true
		return st, rep, nil
	}
	if st.StartedAt == 0 {
		st.StartedAt = now
	}
	budgetTotal := LocalRunBudgetFromConfig(cfg, pkgKey)
	wallSec := LocalRunTimeLimitFromConfig(cfg, pkgKey)
	tickIter := cfgInt(cfg, "hunt_local_tick_iterations")
	if tickIter <= 0 {
		tickIter = huntLocalTickIter
	}
	remaining := budgetTotal - st.IterationsDone
	if remaining <= 0 {
		st.Completed = true
		return st, nil, nil
	}
	if tickIter > remaining {
		tickIter = remaining
	}
	if wallSec > 0 && st.StartedAt > 0 && now-st.StartedAt >= int64(wallSec) {
		st.Completed = true
		return st, nil, nil
	}

	if !IsInventoryHunt(cfg) && HuntEngineFromConfig(cfg) != EngineByte {
		// Catalog coverage Hunt is a wall, not a byte-iteration budget. Counting
		// libFuzzer execs against the 200k overnight budget would finish an 8h
		// Standard run after the first tick.
		tickWall := localInventoryTickWallSec
		if wallSec > 0 && st.StartedAt > 0 {
			if left := int64(wallSec) - (now - st.StartedAt); left < int64(tickWall) {
				tickWall = int(left)
			}
		}
		if tickWall <= 0 {
			st.Completed = true
			return st, nil, nil
		}
		rep, err := localCatalogCoverageTick(ctx, repoRoot, targetID, cfg, tickWall)
		if err != nil {
			return st, nil, err
		}
		st.IterationsDone += rep.Iterations
		st.CrashesFound += len(rep.Crashes)
		if st.Verdict != "CVE_CANDIDATE" {
			st.Verdict = rep.Verdict
		}
		st.LastTickAt = now
		if wallSec > 0 && time.Now().Unix()-st.StartedAt >= int64(wallSec) {
			st.Completed = true
		}
		return st, rep, nil
	}
	if IsInventoryHunt(cfg) {
		// Customer's own harness: wall-clock libFuzzer sessions, budget = package time limit.
		tickWall := localInventoryTickWallSec
		if wallSec > 0 {
			if left := int64(wallSec) - (now - st.StartedAt); left < int64(tickWall) {
				tickWall = int(left)
			}
		}
		rep, err := localInventoryTick(ctx, repoRoot, cfg, tickWall)
		if err != nil {
			return st, nil, err
		}
		st.IterationsDone += rep.Iterations
		st.CrashesFound += len(rep.Crashes)
		if st.Verdict != "FOUND" {
			st.Verdict = rep.Verdict
		}
		st.LastTickAt = now
		if wallSec > 0 && time.Now().Unix()-st.StartedAt >= int64(wallSec) {
			st.Completed = true
		}
		return st, rep, nil
	}
	rep, err := LocalRunWithConfig(ctx, LocalRunOptions{
		RepoRoot:         repoRoot,
		TargetID:         targetID,
		BudgetIterations: tickIter,
		TimeLimitSec:     120,
		Config:           cfg,
	})
	if err != nil {
		return st, nil, err
	}
	st.IterationsDone += rep.Iterations
	st.CrashesFound += len(rep.Crashes)
	st.Verdict = rep.Verdict
	st.LastTickAt = now
	if st.IterationsDone >= budgetTotal {
		st.Completed = true
	}
	if wallSec > 0 && st.StartedAt > 0 && now-st.StartedAt >= int64(wallSec) {
		st.Completed = true
	}
	return st, rep, nil
}

// HuntRunOptionsFromConfig builds fuzzupstream Hunt options from campaign config.
func HuntRunOptionsFromConfig(cfg map[string]any) fuzzupstream.HuntRunOptions {
	opts := fuzzupstream.HuntRunOptions{DetectLeaks: DetectLeaksFromConfig(cfg)}
	if cfg != nil {
		opts.MutatorDict = fuzzengine.ParseMutatorDict(cfg)
	}
	// Local byte Hunt must cage harness execs the same way coordinator prove
	// does. Persistent batch is a bare process stream and is not used here.
	opts.Runner = IsolatedHarnessRunner()
	opts.FailClosed = true
	opts.PersistentBatch = false
	return opts
}

// PersistentBatchEnabled turns the batch pre-screen on for this project's own
// upstream C drivers. It is on unless HACKME_HUNT_PERSISTENT_BATCH is explicitly
// falsy, because the one-shot path spends ~89% of a hunt hour on process spawn and
// sanitizer init: the nightly rotate was reporting 55-72 exec/s against ~16k for
// the same driver batched.
//
// Turning it off costs only speed — the batch never classifies anything, it only
// says which inputs did not crash, and anything it stops at is replayed through
// the ordinary one-shot path before it can become a finding.
func PersistentBatchEnabled() bool {
	return !falsyEnv("HACKME_HUNT_PERSISTENT_BATCH")
}

// HuntRunOptionsForTarget builds hunt options with domain dict + optional corpus dir.
func HuntRunOptionsForTarget(cfg map[string]any, targetID, corpusDir string) fuzzupstream.HuntRunOptions {
	opts := HuntRunOptionsFromConfig(cfg)
	if len(opts.MutatorDict) == 0 {
		opts.MutatorDict = MutatorDictForTarget(targetID)
	}
	opts.CorpusDir = corpusDir
	return opts
}
