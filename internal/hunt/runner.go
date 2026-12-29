package hunt

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"hackme/internal/fuzzupstream"
)

// LocalRunOptions configures a single-target Hunt smoke on the node.
type LocalRunOptions struct {
	RepoRoot         string
	TargetID         string
	OutDir           string
	BudgetIterations int
	TimeLimitSec     int
	Config           map[string]any
}

// LocalRun executes one catalog OSS target hunt (node-local, no pool shards).
func LocalRun(ctx context.Context, opts LocalRunOptions) (*fuzzupstream.HuntReport, error) {
	return LocalRunWithConfig(ctx, opts)
}

// LocalRunWithConfig executes Hunt with optional campaign config (dict, leaks, package budgets).
func LocalRunWithConfig(ctx context.Context, opts LocalRunOptions) (*fuzzupstream.HuntReport, error) {
	defer withForcedHuntCage()()
	if opts.RepoRoot == "" {
		opts.RepoRoot = RepoRoot()
	}
	if strings.TrimSpace(opts.TargetID) == "" {
		return nil, fmt.Errorf("hunt run: target_id required")
	}
	cfg := opts.Config
	if cfg == nil {
		cfg = map[string]any{"upstream_target_id": opts.TargetID}
	}
	pkgKey := PackageKeyFromConfig(cfg)
	if opts.BudgetIterations <= 0 {
		opts.BudgetIterations = LocalRunBudgetFromConfig(cfg, pkgKey)
	}
	if opts.TimeLimitSec <= 0 {
		opts.TimeLimitSec = LocalRunTimeLimitFromConfig(cfg, pkgKey)
	}
	if opts.BudgetIterations <= 0 {
		opts.BudgetIterations = 2000
	}
	if opts.TimeLimitSec <= 0 {
		opts.TimeLimitSec = 120
	}
	if opts.OutDir == "" {
		opts.OutDir = filepath.Join(opts.RepoRoot, "reports", "hunt-local", time.Now().UTC().Format("20060102T150405Z"))
	}
	ApplyHuntMutatorDict(cfg, opts.TargetID)
	if IsMSANHunt(cfg) || IsMSANPackage(pkgKey) {
		ApplyMSANDefaults(cfg)
		return LocalMSANRun(ctx, opts.RepoRoot, opts.TargetID, opts.TimeLimitSec)
	}
	ApplySanitizerDefaults(cfg, pkgKey)
	ApplyCoverageEngineDefaults(cfg, pkgKey)
	if IsInventoryHunt(cfg) {
		return localInventoryTick(ctx, opts.RepoRoot, cfg, opts.TimeLimitSec)
	}
	if HuntEngineFromConfig(cfg) != EngineByte {
		return localCatalogCoverageTick(ctx, opts.RepoRoot, opts.TargetID, cfg, opts.TimeLimitSec)
	}
	if _, err := MergeLibFuzzerSeedCorpus(cfg, opts.RepoRoot, opts.TargetID); err != nil {
		return nil, err
	}

	manifest, err := fuzzupstream.LoadManifest(opts.RepoRoot)
	if err != nil {
		return nil, err
	}
	t, err := manifest.TargetByID(opts.TargetID)
	if err != nil {
		return nil, err
	}
	binPath, _, err := fuzzupstream.BuildTarget(ctx, opts.RepoRoot, t)
	if err != nil {
		return nil, err
	}
	maxInput := manifest.Defaults.MaxInputBytes
	if maxInput <= 0 {
		maxInput = 65536
	}
	return fuzzupstream.HuntWithOptions(ctx, opts.RepoRoot, t, binPath, nil, opts.BudgetIterations, maxInput, opts.TimeLimitSec, HuntRunOptionsFromConfig(cfg))
}
