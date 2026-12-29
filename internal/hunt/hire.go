package hunt

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"hackme/internal/fuzzengine"
	"hackme/internal/fuzzescrow"
)

const (
	HirePackageKey    = "hunt_harness"
	HireBudgetHMC     = 20.0
	HireMinBudgetHMC  = 15.0
	hireMaxTargetDesc = 500
	hireAssuranceNote = "Harness-for-hire pins one commit, produces one C/C++ LLVMFuzzer harness on the hub or the customer node, publishes the harness hash, and starts Hunt Lite. Pool workers receive only the published harness under an active lease. The tree, harness bytes, and corpus stay off public listings. The customer either supplies a file that already exports LLVMFuzzerTestOneInput, or names a header, a C symbol, and a call shape so Hunt writes that entry. Hunt does not discover a function from prose, does not compile arbitrary crates, and does not run CMake/Meson/Make project builds. A synth harness links only the companion sources inventory Hunt already knows how to find; a missing symbol fails closed. CLEAN is a Hunt Lite budget statement, not a CVE claim and not better than OSS-Fuzz."
)

var reCommitSHA = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)

// HirePinCommit clones or opens a pin and checks out one commit SHA.
// Tests may replace this hook.
var HirePinCommit = PinRepoCommit

// HireBuild compiles one C/C++ inventory harness. Tests may replace this hook.
var HireBuild = BuildInventoryHarness

// IsHirePackage reports the paid harness-for-hire SKU.
func IsHirePackage(pkg string) bool {
	switch strings.TrimSpace(strings.ToLower(pkg)) {
	case HirePackageKey, "harness_for_hire", "hunt_hire", "harness-for-hire":
		return true
	default:
		return false
	}
}

// HireAssurance is the customer-facing honesty line for hunt_harness.
func HireAssurance() string { return hireAssuranceNote }

// IsHireHunt reports a campaign that bought harness-for-hire.
func IsHireHunt(cfg map[string]any) bool {
	if cfg == nil {
		return false
	}
	return IsHirePackage(cfgString(cfg, "hunt_package")) || truthyConfig(cfg["hunt_hire"])
}

// ValidateCommitSHA requires a 40 hex git object id. Branch names are not a pin.
func ValidateCommitSHA(commit string) (string, error) {
	commit = strings.TrimSpace(commit)
	if commit == "" {
		return "", fmt.Errorf("hunt hire: commit pin required")
	}
	if strings.HasPrefix(commit, "-") || strings.ContainsAny(commit, " \t\n\r;|&$`\\\"'") {
		return "", fmt.Errorf("hunt hire: commit pin rejected")
	}
	if !reCommitSHA.MatchString(commit) {
		return "", fmt.Errorf("hunt hire: commit must be a 40 hex SHA")
	}
	return strings.ToLower(commit), nil
}

// ValidateHireSourceRel rejects absolute paths and traversal. The hub never
// accepts a customer filesystem path.
func ValidateHireSourceRel(sourceRel string) (string, error) {
	sourceRel = strings.TrimSpace(sourceRel)
	if sourceRel == "" {
		return "", fmt.Errorf("hunt hire: source_rel required to build a harness")
	}
	if strings.ContainsRune(sourceRel, 0) {
		return "", fmt.Errorf("hunt hire: source_rel rejected")
	}
	if strings.HasPrefix(sourceRel, "/") || strings.HasPrefix(sourceRel, `\`) || (len(sourceRel) >= 2 && sourceRel[1] == ':') {
		return "", fmt.Errorf("hunt hire: source_rel must be relative to the pinned tree")
	}
	if strings.Contains(sourceRel, "..") {
		return "", fmt.Errorf("hunt hire: source_rel path traversal rejected")
	}
	for _, r := range sourceRel {
		if r == '\\' || unicode.IsControl(r) {
			return "", fmt.Errorf("hunt hire: source_rel rejected")
		}
	}
	lang := SourceLanguage(sourceRel)
	if lang == "rust" {
		return "", fmt.Errorf("hunt hire: Rust inventory auto-build is not this SKU — catalog Rust targets or a customer-built harness hash only")
	}
	if lang != "c" && lang != "cpp" {
		return "", fmt.Errorf("hunt hire: C/C++ source_rel required")
	}
	return sourceRel, nil
}

func hireCommitFromRequest(req CreateRequest) (string, error) {
	if c := strings.TrimSpace(req.Commit); c != "" {
		return ValidateCommitSHA(c)
	}
	if req.Repo != nil {
		if c := strings.TrimSpace(req.Repo.Ref); c != "" && reCommitSHA.MatchString(c) {
			return ValidateCommitSHA(c)
		}
	}
	return "", fmt.Errorf("hunt hire: commit pin required")
}

func hireTargetDesc(req CreateRequest) (string, error) {
	desc := strings.TrimSpace(req.TargetDesc)
	if desc == "" {
		return "", fmt.Errorf("hunt hire: target_desc required")
	}
	if len(desc) > hireMaxTargetDesc {
		return "", fmt.Errorf("hunt hire: target_desc too long")
	}
	return desc, nil
}

// HireCampaignConfig builds a paid hunt_harness campaign. Build happens here,
// before escrow. Hub callers must not pass a customer filesystem path.
func HireCampaignConfig(ctx context.Context, repoRoot string, req CreateRequest) (map[string]any, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if repoRoot == "" {
		repoRoot = RepoRoot()
	}
	if req.Inventory != nil && strings.TrimSpace(req.Inventory.Path) != "" {
		return nil, "", fmt.Errorf("hunt hire: inventory.path is not accepted; name source_rel under a commit pin or attach a published harness hash")
	}
	commit, err := hireCommitFromRequest(req)
	if err != nil {
		return nil, "", err
	}
	desc, err := hireTargetDesc(req)
	if err != nil {
		return nil, "", err
	}
	budget := req.BudgetHMC
	if budget <= 0 {
		budget = HireBudgetHMC
	}
	if budget < HireMinBudgetHMC {
		return nil, "", fmt.Errorf("hunt: budget_hmc below minimum %.0f for %s", HireMinBudgetHMC, HirePackageKey)
	}

	cfg := map[string]any{
		"campaign_type":          "hunt",
		"work_kind":              "hunt_shard",
		"depth_tier":             string(fuzzengine.DepthOSSCVE),
		"input_mode":             "bytes",
		"native_repro_mode":      "oss_upstream",
		"escrow_split":           fuzzescrow.EscrowSplit5050,
		"hunt_package":           HirePackageKey,
		"hunt_hire":              true,
		"hunt_source":            "inventory",
		"upstream_target":        "inventory",
		"pool_distributed":       req.PoolDistributed,
		"auto_runner":            hireAutoRunner(req.PoolDistributed),
		"bounty_requires_native": true,
		"hunt_local_runner":      !req.PoolDistributed,
		"hunt_pin_sha":           commit,
		"hunt_commit":            commit,
		"hunt_target_desc":       desc,
		"public_proof":           false,
		"hunt_private_repo":      true,
		"hunt_hire_note":         hireAssuranceNote,
		"check_semantics":        "native_crash",
		"hunt_segment_mutating":  true,
		"budget_hmc":             budget,
	}

	wantHash := strings.ToLower(strings.TrimSpace(req.HarnessHash))
	if wantHash != "" {
		if !req.PoolDistributed {
			return nil, "", fmt.Errorf("hunt hire: local attach of a published hash is not supported; build on this node or use pool_distributed")
		}
		if err := attachHirePublishedHarness(ctx, repoRoot, req, cfg, commit, wantHash); err != nil {
			return nil, "", err
		}
	} else {
		if err := buildHireHarness(ctx, repoRoot, req, cfg, commit); err != nil {
			return nil, "", err
		}
	}

	ApplySanitizerDefaults(cfg, "hunt_lite")
	ApplyPackageDepthDefaults(cfg, "hunt_lite", req.PoolDistributed)
	ApplyCoverageEngineDefaults(cfg, "hunt_lite")
	targetID := strings.TrimSpace(cfgString(cfg, "upstream_target_id"))
	if targetID == "" {
		targetID = "inv_hire"
		cfg["upstream_target_id"] = targetID
	}
	ApplyHuntMutatorDict(cfg, targetID)
	if req.PoolDistributed {
		cfg["hunt_engine"] = EngineLibFuzzer
		cfg["engine_lease_sec"] = PoolEngineLeaseSecForPackage("hunt_lite")
		if n := intFromAny(cfg["pool_corpus_max"]); n < 512 {
			cfg["pool_corpus_max"] = 512
		}
		ApplyPoolGuidedDefaults(cfg, targetID)
		ApplyHuntPowerScheduling(cfg, "hunt_lite")
	}
	EnsureLibFuzzerDict(cfg, targetID)
	StampPrivateRepoBoundary(cfg)
	cfg["public_proof"] = false

	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = "Harness for hire · " + commit
	}
	return cfg, title, nil
}

func hireAutoRunner(pool bool) string {
	if pool {
		return "0"
	}
	return "1"
}

func attachHirePublishedHarness(ctx context.Context, repoRoot string, req CreateRequest, cfg map[string]any, commit, wantHash string) error {
	if !ValidHarnessHash(wantHash) {
		return fmt.Errorf("hunt hire: invalid harness_hash")
	}
	wantContent := strings.ToLower(strings.TrimSpace(req.HarnessContentSHA256))
	if wantContent == "" {
		return fmt.Errorf("hunt hire: harness_content_sha256 required to attach a published harness")
	}
	if !ValidContentSHA256(wantContent) {
		return fmt.Errorf("hunt hire: invalid harness_content_sha256")
	}
	ok, contentSHA := ProbeCoordinatorHarnessAttested(ctx, wantHash, wantContent)
	if !ok {
		ok, contentSHA = ProbeCoordinatorHarness(ctx, wantHash)
	}
	if !ok {
		return fmt.Errorf("hunt hire: harness_hash %s not fetchable from coordinator — publish first", wantHash)
	}
	gotContent := strings.ToLower(strings.TrimSpace(contentSHA))
	if gotContent == "" {
		return fmt.Errorf("hunt hire: coordinator harness probe missing content sha256")
	}
	if wantContent != gotContent {
		return fmt.Errorf("hunt hire: harness_content_sha256 mismatch")
	}
	if err := CheckHireHarnessOwner(repoRoot, wantHash, req.OwnerRef); err != nil {
		return err
	}
	cfg["harness_hash"] = wantHash
	cfg["harness_content_sha256"] = gotContent
	cfg["harness_fetch_path"] = HarnessFetchURL(wantHash)
	cfg["harness_pool_attached"] = true
	cfg["harness_published"] = true
	cfg["harness_build_deferred"] = false
	cfg["harness_publish_note"] = "attached published hire harness — workers fetch under an active lease"
	cfg["showmap_instrumented"] = false
	cfg["hunt_edge_pay"] = "floor_only"
	cfg["showmap_instrument_note"] = "pool-attached hire harness — edge PayRun floor_only until afl-cc coverage harness is published (ASAN crashes still pay)"
	n := 12
	if len(commit) < n {
		n = len(commit)
	}
	cfg["upstream_target_id"] = "inv_hire_" + commit[:n]
	cfg["hunt_hire_mode"] = "attach"
	return nil
}

func buildHireHarness(ctx context.Context, repoRoot string, req CreateRequest, cfg map[string]any, commit string) error {
	if !SynthRequested(req) {
		if _, err := ValidateHireSourceRel(req.SourceRel); err != nil {
			return err
		}
	} else if strings.TrimSpace(req.SourceRel) != "" {
		return fmt.Errorf("hunt synth: send source_rel or synth fields, not both")
	} else if _, _, _, err := ValidateSynthSpec(req.SynthInclude, req.SynthSymbol, req.SynthShape); err != nil {
		return err
	}
	pinReq := RepoPinRequest{Ref: commit}
	if req.Repo != nil {
		pinReq.GitURL = strings.TrimSpace(req.Repo.GitURL)
		pinReq.Path = strings.TrimSpace(req.Repo.Path)
	}
	if req.PoolDistributed && pinReq.Path != "" {
		return fmt.Errorf("hunt hire: hub pool cannot pin a customer filesystem path")
	}
	if pinReq.GitURL == "" && pinReq.Path == "" {
		return fmt.Errorf("hunt hire: pin required (git_url + commit, or local path + commit on the customer node)")
	}
	if pinReq.GitURL != "" {
		if err := ValidateHireHubGitURL(pinReq.GitURL); err != nil {
			return err
		}
	}
	pin, err := HirePinCommit(ctx, repoRoot, pinReq, commit)
	if err != nil {
		return err
	}
	if pin == nil || strings.TrimSpace(pin.Path) == "" {
		return fmt.Errorf("hunt hire: pin failed")
	}
	if !commitMatches(pin.CommitSHA, commit) {
		return fmt.Errorf("hunt hire: pinned HEAD does not match commit %s", commit)
	}
	sourceRel, err := PrepareHireSource(pin.Path, req)
	if err != nil {
		return err
	}
	build, err := HireBuild(ctx, repoRoot, HarnessBuildRequest{
		Pin:            pin,
		SourceRel:      sourceRel,
		TemplateAccept: req.TemplateAccept || SynthRequested(req),
	})
	if err != nil {
		return fmt.Errorf("hunt hire: build failed: %w", err)
	}
	if build == nil || !build.BuildOK || strings.TrimSpace(build.HarnessHash) == "" {
		return fmt.Errorf("hunt hire: build failed")
	}
	if err := ValidateHexHash(build.HarnessHash); err != nil {
		return fmt.Errorf("hunt hire: harness hash rejected")
	}
	binPath := strings.TrimSpace(build.BinaryPath)
	if binPath == "" {
		return fmt.Errorf("hunt hire: build failed")
	}
	blob, rerr := os.ReadFile(binPath)
	if rerr != nil || len(blob) == 0 {
		return fmt.Errorf("hunt hire: build failed")
	}
	if int64(len(blob)) > CoordinatorHarnessUploadMaxBytes {
		return fmt.Errorf("hunt hire: harness exceeds coordinator max")
	}
	sum := sha256.Sum256(blob)
	cfg["harness_content_sha256"] = hex.EncodeToString(sum[:])
	cfg["hunt_pin_path"] = pin.Path
	if pin.GitURL != "" {
		cfg["hunt_git_url"] = pin.GitURL
		cfg["hunt_git_ref"] = commit
	}
	cfg["hunt_inventory_root"] = pin.Path
	cfg["hunt_source_rel"] = sourceRel
	if SynthRequested(req) {
		cfg["hunt_synth"] = true
		cfg["hunt_synth_symbol"] = strings.TrimSpace(req.SynthSymbol)
		cfg["hunt_synth_shape"] = strings.TrimSpace(strings.ToLower(req.SynthShape))
	}
	cfg["harness_hash"] = strings.ToLower(build.HarnessHash)
	cfg["harness_fetch_path"] = HarnessFetchURL(build.HarnessHash)
	cfg["upstream_target_id"] = inventoryTargetID(sourceRel)
	cfg["hunt_hire_mode"] = "build"
	if strings.TrimSpace(req.OwnerRef) != "" {
		if err := BindHireHarnessOwner(repoRoot, build.HarnessHash, req.OwnerRef); err != nil {
			return err
		}
	}
	cfg["showmap_instrumented"] = false
	cfg["hunt_edge_pay"] = "floor_only"
	cfg["showmap_instrument_note"] = "hire harness — edge PayRun floor_only until afl-cc coverage harness is published (ASAN crashes still pay)"
	return nil
}

func commitMatches(got, want string) bool {
	got = strings.ToLower(strings.TrimSpace(got))
	want = strings.ToLower(strings.TrimSpace(want))
	if got == "" || want == "" {
		return false
	}
	if len(want) < 7 || len(got) < 7 {
		return false
	}
	return strings.HasPrefix(got, want) || strings.HasPrefix(want, got)
}

// PinRepoCommit pins a local path or git URL and requires HEAD to match commit.
func PinRepoCommit(ctx context.Context, repoRoot string, req RepoPinRequest, commit string) (*RepoPinResult, error) {
	commit, err := ValidateCommitSHA(commit)
	if err != nil {
		return nil, err
	}
	if repoRoot == "" {
		repoRoot = RepoRoot()
	}
	now := time.Now().Unix()
	gitURL := strings.TrimSpace(req.GitURL)
	if gitURL != "" {
		if err := ValidateHireHubGitURL(gitURL); err != nil {
			return nil, err
		}
		gitURL, err = ValidateGitURL(gitURL)
		if err != nil {
			return nil, err
		}
		sumDest, err := hireCloneDest(repoRoot, gitURL, commit)
		if err != nil {
			return nil, err
		}
		if err := cloneAndCheckoutCommit(ctx, gitURL, commit, sumDest); err != nil {
			return nil, err
		}
		sha, err := gitHead(ctx, sumDest)
		if err != nil || strings.TrimSpace(sha) == "" {
			return nil, fmt.Errorf("hunt hire: could not read pinned commit")
		}
		if !commitMatches(sha, commit) {
			return nil, fmt.Errorf("hunt hire: clone HEAD does not match commit pin")
		}
		return &RepoPinResult{Path: sumDest, GitURL: gitURL, Ref: commit, CommitSHA: strings.ToLower(sha), PinnedAt: now}, nil
	}
	path := strings.TrimSpace(req.Path)
	if path == "" {
		return nil, fmt.Errorf("hunt hire: path or git_url required")
	}
	abs, err := resolveInventoryRoot(repoRoot, path)
	if err != nil {
		return nil, err
	}
	sha, _ := gitHead(ctx, abs)
	if strings.TrimSpace(sha) == "" {
		return nil, fmt.Errorf("hunt hire: local pin is not a git checkout at the requested commit")
	}
	if !commitMatches(sha, commit) {
		return nil, fmt.Errorf("hunt hire: local HEAD does not match commit pin")
	}
	dest, err := hireCloneDest(repoRoot, "local:"+abs, commit)
	if err != nil {
		return nil, err
	}
	if err := snapshotLocalCommit(ctx, abs, commit, dest); err != nil {
		return nil, err
	}
	marker, merr := os.ReadFile(filepath.Join(dest, ".hackme-hire-pin"))
	if merr != nil || !commitMatches(strings.TrimSpace(string(marker)), commit) {
		return nil, fmt.Errorf("hunt hire: local snapshot HEAD does not match commit pin")
	}
	return &RepoPinResult{Path: dest, Ref: commit, CommitSHA: strings.ToLower(commit), PinnedAt: now}, nil
}

// ValidateHireHubGitURL allows only public https remotes for hub clone.
func ValidateHireHubGitURL(gitURL string) error {
	gitURL = strings.TrimSpace(gitURL)
	if !strings.HasPrefix(strings.ToLower(gitURL), "https://") {
		return fmt.Errorf("hunt hire: hub clone requires an https git_url")
	}
	if _, err := ValidateGitURL(gitURL); err != nil {
		return fmt.Errorf("hunt hire: %w", err)
	}
	return nil
}
