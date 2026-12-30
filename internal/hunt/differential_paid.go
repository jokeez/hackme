package hunt

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"

	"hackme/internal/fuzzescrow"
	"hackme/internal/fuzzupstream"
)

const paidDiffNote = "Paid Hunt differential (was / became) replays the same frozen inputs on two catalog builds, two harnesses of one target family, or two commit pins that Hunt builds itself. A two-commit order must name inputs_hex; catalog seeds are not the customer's frozen corpus. The hub/coordinator rechecks every input before any customer-facing result. Pool workers do not execute this SKU. Worker self-report is ignored. no_divergence_on_inputs is a smoke of those inputs, not equivalence and not a CVE claim. Timeouts, exec failures, cap overflow, missing harness, build failure, and family mismatch fail closed."

// PaidDiffCampaignConfig builds a paid hunt_diff campaign. Execution stays on
// the hub/coordinator recheck path. This release does not schedule pool workers
// for differential because a worker-reported divergence is untrusted.
func PaidDiffCampaignConfig(ctx context.Context, repoRoot string, req CreateRequest) (map[string]any, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if repoRoot == "" {
		repoRoot = RepoRoot()
	}
	if req.Inventory != nil && strings.TrimSpace(req.Inventory.Path) != "" {
		return nil, "", fmt.Errorf("hunt diff: inventory.path is not accepted; publish harnesses or use catalog target ids")
	}
	commitBuild := DiffCommitBuildRequested(req)
	if !commitBuild && req.Repo != nil && (strings.TrimSpace(req.Repo.Path) != "" || strings.TrimSpace(req.Repo.GitURL) != "") {
		return nil, "", fmt.Errorf("hunt diff: pin a git URL only when left_commit and right_commit are full SHAs and a harness source or synth spec is named; otherwise use two catalog ids or two published harness hashes")
	}
	budget := req.BudgetHMC
	if budget <= 0 {
		budget = DiffBudgetHMC
	}
	if budget < DiffMinBudgetHMC {
		return nil, "", fmt.Errorf("hunt: budget_hmc below minimum %.0f for %s", DiffMinBudgetHMC, DiffPackageKey)
	}

	family := strings.TrimSpace(req.Family)
	leftID := strings.TrimSpace(req.LeftTargetID)
	rightID := strings.TrimSpace(req.RightTargetID)
	leftHash := strings.ToLower(strings.TrimSpace(req.LeftHarnessHash))
	rightHash := strings.ToLower(strings.TrimSpace(req.RightHarnessHash))
	leftPath := strings.TrimSpace(req.LeftHarness)
	rightPath := strings.TrimSpace(req.RightHarness)
	catalog := leftID != "" || rightID != ""
	hashed := leftHash != "" || rightHash != ""
	local := leftPath != "" || rightPath != ""
	nSides := 0
	if catalog {
		nSides++
	}
	if hashed {
		nSides++
	}
	if local {
		nSides++
	}
	if nSides == 0 && !commitBuild {
		if strings.TrimSpace(req.LeftCommit) != "" || strings.TrimSpace(req.RightCommit) != "" {
			return nil, "", fmt.Errorf("hunt diff: two commits need a harness source or synth spec plus repo.git_url, or two published harness hashes")
		}
		return nil, "", fmt.Errorf("hunt diff: two catalog target ids, two harnesses of one family, or two commit pins required")
	}
	if commitBuild && nSides != 0 {
		return nil, "", fmt.Errorf("hunt diff: commit build cannot mix catalog ids or harness hashes")
	}
	if commitBuild && len(req.InputsHex) == 0 && strings.TrimSpace(req.CorpusDir) == "" {
		return nil, "", fmt.Errorf("hunt diff: two commit pins need inputs_hex; catalog seeds are not the customer's frozen corpus")
	}
	if nSides > 1 {
		return nil, "", fmt.Errorf("hunt diff: use catalog target ids, published harness hashes, or local harness paths, not a mix")
	}

	cfg := map[string]any{
		"campaign_type":                 "hunt",
		"work_kind":                     "hunt_diff",
		"depth_tier":                    "oss_cve",
		"input_mode":                    "bytes",
		"native_repro_mode":             "oss_upstream",
		"escrow_split":                  fuzzescrow.EscrowSplit5050,
		"hunt_package":                  DiffPackageKey,
		"hunt_diff":                     true,
		"hunt_source":                   "catalog",
		"pool_distributed":              false,
		"hunt_diff_pool":                false,
		"hunt_diff_coordinator_recheck": true,
		"hunt_local_runner":             true,
		"auto_runner":                   "1",
		"public_proof":                  false,
		"bounty_requires_native":        true,
		"budget_hmc":                    budget,
		"hunt_diff_note":                paidDiffNote,
		"upstream_target":               "oss",
		"hunt_local_time_limit_sec":     90,
		"hunt_local_budget_iterations":  32,
	}

	switch {
	case catalog:
		if leftID == "" || rightID == "" {
			return nil, "", fmt.Errorf("hunt diff: left_target_id and right_target_id required")
		}
		if leftID == rightID {
			return nil, "", fmt.Errorf("hunt diff: catalog sides must be two distinct target ids")
		}
		fam, err := DiffCatalogFamily(repoRoot, leftID, rightID)
		if err != nil {
			return nil, "", err
		}
		if family == "" {
			family = fam
		}
		if family != fam && family != leftID && family != rightID {
			return nil, "", fmt.Errorf("hunt diff: family %q does not match catalog driver %q", family, fam)
		}
		cfg["left_target_id"] = leftID
		cfg["right_target_id"] = rightID
		cfg["upstream_target_id"] = leftID
		cfg["hunt_source"] = "catalog"
	case hashed:
		if family == "" {
			return nil, "", fmt.Errorf("hunt diff: family required for harness hashes")
		}
		if leftHash == "" || rightHash == "" {
			return nil, "", fmt.Errorf("hunt diff: left_harness_hash and right_harness_hash required")
		}
		if !ValidHarnessHash(leftHash) || !ValidHarnessHash(rightHash) {
			return nil, "", fmt.Errorf("hunt diff: harness hash rejected")
		}
		if leftHash == rightHash {
			return nil, "", fmt.Errorf("hunt diff: harness hashes must be distinct")
		}
		leftSHA := strings.ToLower(strings.TrimSpace(req.LeftHarnessContentSHA256))
		rightSHA := strings.ToLower(strings.TrimSpace(req.RightHarnessContentSHA256))
		if !ValidContentSHA256(leftSHA) || !ValidContentSHA256(rightSHA) {
			return nil, "", fmt.Errorf("hunt diff: left_harness_content_sha256 and right_harness_content_sha256 required")
		}
		cfg["left_harness_hash"] = leftHash
		cfg["right_harness_hash"] = rightHash
		cfg["left_harness_content_sha256"] = leftSHA
		cfg["right_harness_content_sha256"] = rightSHA
		cfg["hunt_source"] = "inventory"
		cfg["hunt_private_repo"] = true
		cfg["upstream_target"] = "inventory"
		cfg["upstream_target_id"] = "diff_" + family
	case commitBuild:
		if family == "" {
			return nil, "", fmt.Errorf("hunt diff: family required for two commit pins")
		}
		leftHash, leftSHA, rightHash, rightSHA, _, _, berr := BuildDiffCommitHarnesses(ctx, repoRoot, req)
		if berr != nil {
			return nil, "", berr
		}
		cfg["left_harness_hash"] = leftHash
		cfg["right_harness_hash"] = rightHash
		cfg["left_harness_content_sha256"] = leftSHA
		cfg["right_harness_content_sha256"] = rightSHA
		cfg["hunt_diff_commit_build"] = true
		cfg["hunt_source"] = "inventory"
		cfg["hunt_private_repo"] = true
		cfg["upstream_target"] = "inventory"
		cfg["upstream_target_id"] = "diff_" + family
		cfg["left_commit"] = strings.ToLower(strings.TrimSpace(req.LeftCommit))
		cfg["right_commit"] = strings.ToLower(strings.TrimSpace(req.RightCommit))
		if req.Repo != nil && strings.TrimSpace(req.Repo.GitURL) != "" {
			cfg["hunt_git_url"] = strings.TrimSpace(req.Repo.GitURL)
		}
	default:
		if family == "" {
			return nil, "", fmt.Errorf("hunt diff: family required for local harnesses")
		}
		if leftPath == "" || rightPath == "" {
			return nil, "", fmt.Errorf("hunt diff: left_harness and right_harness required")
		}
		leftBin, err := resolveDiffLocalHarness(repoRoot, "", leftPath)
		if err != nil {
			return nil, "", fmt.Errorf("hunt diff: left harness: %w", err)
		}
		rightBin, err := resolveDiffLocalHarness(repoRoot, "", rightPath)
		if err != nil {
			return nil, "", fmt.Errorf("hunt diff: right harness: %w", err)
		}
		if leftBin == rightBin {
			return nil, "", fmt.Errorf("hunt diff: local harness paths must be distinct")
		}
		cfg["hunt_diff_left_harness"] = leftBin
		cfg["hunt_diff_right_harness"] = rightBin
		cfg["hunt_source"] = "inventory"
		cfg["hunt_private_repo"] = true
		cfg["upstream_target"] = "inventory"
		cfg["upstream_target_id"] = "diff_" + family
	}

	if c := sanitizeDiffCommitLabel(req.LeftCommit); c != "" {
		cfg["left_commit"] = c
	}
	if c := sanitizeDiffCommitLabel(req.RightCommit); c != "" {
		cfg["right_commit"] = c
	}
	cfg["hunt_diff_family"] = family
	cfg["family"] = family

	files, err := loadPaidDiffInputs(repoRoot, req)
	if err != nil {
		return nil, "", err
	}
	if len(files) == 0 {
		return nil, "", fmt.Errorf("hunt diff: frozen input set is empty")
	}
	hexes := make([]string, 0, len(files))
	for _, f := range files {
		hexes = append(hexes, hex.EncodeToString(f.bytes))
	}
	cfg["hunt_diff_inputs_hex"] = hexes
	cfg["hunt_diff_corpus_sha256"] = corpusDigest(files)
	cfg["hunt_diff_corpus_files"] = len(files)

	StampPrivateRepoBoundary(cfg)
	if truthyConfig(cfg["hunt_private_repo"]) {
		cfg["public_proof"] = false
	}

	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = "Hunt Differential · " + family
	}
	return cfg, title, nil
}

func loadPaidDiffInputs(repoRoot string, req CreateRequest) ([]regressFile, error) {
	dreq := DiffRequest{
		Family:        req.Family,
		LeftTargetID:  req.LeftTargetID,
		RightTargetID: req.RightTargetID,
		CorpusDir:     req.CorpusDir,
		InputsHex:     req.InputsHex,
	}
	if strings.TrimSpace(req.CorpusDir) != "" {
		return loadDiffInputs(repoRoot, "", dreq)
	}
	if len(req.InputsHex) > 0 {
		return loadDiffHexInputs(req.InputsHex)
	}
	return loadDiffCatalogSeeds(repoRoot)
}

func sanitizeDiffCommitLabel(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if len(s) > 64 {
		s = s[:64]
	}
	for _, c := range s {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-' {
			continue
		}
		return ""
	}
	return s
}

// ResolvePaidDiffHarnesses materializes both sides for coordinator replay.
// Missing harness fail-closes. Returned paths stay on the node; they are not
// customer-facing.
func ResolvePaidDiffHarnesses(ctx context.Context, repoRoot, dataDir string, dbHarness func(hash string) ([]byte, error), cfg map[string]any) (left, right string, err error) {
	if cfg == nil {
		return "", "", fmt.Errorf("hunt diff: campaign config required")
	}
	leftID := strings.TrimSpace(cfgString(cfg, "left_target_id"))
	rightID := strings.TrimSpace(cfgString(cfg, "right_target_id"))
	if leftID != "" || rightID != "" {
		if leftID == "" || rightID == "" {
			return "", "", fmt.Errorf("hunt diff: both catalog target ids required")
		}
		left, err = DiffEnsureCatalogHarness(ctx, repoRoot, leftID)
		if err != nil {
			return "", "", fmt.Errorf("hunt diff: left catalog harness: %w", err)
		}
		right, err = DiffEnsureCatalogHarness(ctx, repoRoot, rightID)
		if err != nil {
			return "", "", fmt.Errorf("hunt diff: right catalog harness: %w", err)
		}
		return left, right, nil
	}
	leftHash := strings.TrimSpace(cfgString(cfg, "left_harness_hash"))
	rightHash := strings.TrimSpace(cfgString(cfg, "right_harness_hash"))
	if leftHash != "" || rightHash != "" {
		if dbHarness == nil {
			return "", "", fmt.Errorf("hunt diff: published harness store required")
		}
		left, err = materializePaidDiffHash(dataDir, leftHash, cfgString(cfg, "left_harness_content_sha256"), dbHarness)
		if err != nil {
			return "", "", fmt.Errorf("hunt diff: left harness: %w", err)
		}
		right, err = materializePaidDiffHash(dataDir, rightHash, cfgString(cfg, "right_harness_content_sha256"), dbHarness)
		if err != nil {
			return "", "", fmt.Errorf("hunt diff: right harness: %w", err)
		}
		return left, right, nil
	}
	leftPath := strings.TrimSpace(cfgString(cfg, "hunt_diff_left_harness"))
	rightPath := strings.TrimSpace(cfgString(cfg, "hunt_diff_right_harness"))
	if leftPath == "" || rightPath == "" {
		return "", "", fmt.Errorf("hunt diff: both harnesses required")
	}
	left, err = resolveDiffLocalHarness(repoRoot, dataDir, leftPath)
	if err != nil {
		return "", "", fmt.Errorf("hunt diff: left harness: %w", err)
	}
	right, err = resolveDiffLocalHarness(repoRoot, dataDir, rightPath)
	if err != nil {
		return "", "", fmt.Errorf("hunt diff: right harness: %w", err)
	}
	return left, right, nil
}

func materializePaidDiffHash(dataDir, hash, wantSHA string, load func(string) ([]byte, error)) (string, error) {
	hash = strings.ToLower(strings.TrimSpace(hash))
	if !ValidHarnessHash(hash) {
		return "", fmt.Errorf("harness hash rejected")
	}
	blob, err := load(hash)
	if err != nil || len(blob) == 0 {
		return "", fmt.Errorf("harness not found")
	}
	sum := sha256.Sum256(blob)
	got := hex.EncodeToString(sum[:])
	wantSHA = strings.ToLower(strings.TrimSpace(wantSHA))
	if wantSHA != "" && wantSHA != got {
		return "", fmt.Errorf("harness content mismatch")
	}
	store, err := DiffStoreDir(dataDir)
	if err != nil {
		return "", err
	}
	dir, err := SafeJoinUnder(store, "harness-"+hash[:16])
	if err != nil {
		return "", err
	}
	if err := fsMkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path, err := SafeJoinUnder(dir, "harness.bin")
	if err != nil {
		return "", err
	}
	if err := fsWriteFile(path, blob, 0o755); err != nil {
		return "", err
	}
	if err := os.Chmod(path, 0o755); err != nil {
		return "", err
	}
	safe, err := fuzzupstream.ValidateBinPath(path)
	if err != nil {
		return "", err
	}
	return safe, nil
}

// PaidDiffFilesFromConfig reloads the frozen input hex list stored at create.
func PaidDiffFilesFromConfig(cfg map[string]any) ([]regressFile, error) {
	if cfg == nil {
		return nil, fmt.Errorf("hunt diff: campaign config required")
	}
	raw, ok := cfg["hunt_diff_inputs_hex"]
	if !ok {
		return nil, fmt.Errorf("hunt diff: frozen input set missing")
	}
	var hexes []string
	switch v := raw.(type) {
	case []string:
		hexes = v
	case []any:
		for _, item := range v {
			hexes = append(hexes, strings.TrimSpace(fmt.Sprint(item)))
		}
	default:
		return nil, fmt.Errorf("hunt diff: frozen input set missing")
	}
	return loadDiffHexInputs(hexes)
}

// CustomerDiffResult strips node harness paths from a coordinator result.
func CustomerDiffResult(res DiffResult) map[string]any {
	hits := make([]map[string]any, 0, len(res.Hits))
	for _, h := range res.Hits {
		if !h.Diverged {
			continue
		}
		hits = append(hits, map[string]any{
			"input_sha256": h.InputSHA256,
			"kind":         h.Kind,
			"left":         h.Left,
			"right":        h.Right,
		})
	}
	return map[string]any{
		"family":                res.Family,
		"left_target_id":        res.LeftTargetID,
		"right_target_id":       res.RightTargetID,
		"corpus_sha256":         res.CorpusSHA256,
		"corpus_files":          res.CorpusFiles,
		"replayed":              res.Replayed,
		"complete":              res.Complete,
		"divergences":           res.Divergences,
		"kinds":                 res.Kinds,
		"hits":                  hits,
		"verdict":               res.Verdict,
		"worker_report_ignored": true,
		"pool_distributed":      false,
		"coordinator_recheck":   true,
		"assurance_note":        paidDiffNote,
		"equivalent":            false,
	}
}

// PaidDiffAssurance is the customer-facing honesty note.
func PaidDiffAssurance() string { return paidDiffNote }
