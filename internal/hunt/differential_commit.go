package hunt

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
)

// DiffCommitBuildRequested reports a paid differential that must pin two
// commits and build both harnesses before the coordinator recheck.
func DiffCommitBuildRequested(req CreateRequest) bool {
	left, lerr := ValidateCommitSHA(req.LeftCommit)
	right, rerr := ValidateCommitSHA(req.RightCommit)
	if lerr != nil || rerr != nil || left == right {
		return false
	}
	if strings.TrimSpace(req.LeftTargetID) != "" || strings.TrimSpace(req.RightTargetID) != "" {
		return false
	}
	if strings.TrimSpace(req.LeftHarnessHash) != "" || strings.TrimSpace(req.RightHarnessHash) != "" {
		return false
	}
	if strings.TrimSpace(req.LeftHarness) != "" || strings.TrimSpace(req.RightHarness) != "" {
		return false
	}
	hasSource := strings.TrimSpace(req.SourceRel) != "" || strings.TrimSpace(req.LeftSourceRel) != "" || strings.TrimSpace(req.RightSourceRel) != "" || SynthRequested(req)
	hasPin := req.Repo != nil && (strings.TrimSpace(req.Repo.GitURL) != "" || strings.TrimSpace(req.Repo.Path) != "")
	return hasSource && hasPin
}

func diffSideSourceRel(req CreateRequest, side string) string {
	if side == "left" && strings.TrimSpace(req.LeftSourceRel) != "" {
		return strings.TrimSpace(req.LeftSourceRel)
	}
	if side == "right" && strings.TrimSpace(req.RightSourceRel) != "" {
		return strings.TrimSpace(req.RightSourceRel)
	}
	return strings.TrimSpace(req.SourceRel)
}

// BuildDiffCommitHarnesses pins both commits, builds both harnesses, and
// returns published-hash fields. Pin paths stay out of the returned config
// fields that later coordinator register copies; callers still strip paths.
func BuildDiffCommitHarnesses(ctx context.Context, repoRoot string, req CreateRequest) (leftHash, leftSHA, rightHash, rightSHA, leftBin, rightBin string, err error) {
	leftCommit, err := ValidateCommitSHA(req.LeftCommit)
	if err != nil {
		return "", "", "", "", "", "", fmt.Errorf("hunt diff: left_commit must be a 40 hex SHA")
	}
	rightCommit, err := ValidateCommitSHA(req.RightCommit)
	if err != nil {
		return "", "", "", "", "", "", fmt.Errorf("hunt diff: right_commit must be a 40 hex SHA")
	}
	if leftCommit == rightCommit {
		return "", "", "", "", "", "", fmt.Errorf("hunt diff: commit sides must be distinct")
	}
	if req.Repo == nil {
		return "", "", "", "", "", "", fmt.Errorf("hunt diff: two commits need repo.git_url or a customer-node repo.path")
	}
	gitURL := strings.TrimSpace(req.Repo.GitURL)
	path := strings.TrimSpace(req.Repo.Path)
	if gitURL == "" && path == "" {
		return "", "", "", "", "", "", fmt.Errorf("hunt diff: two commits need repo.git_url or a customer-node repo.path")
	}
	if req.PoolDistributed && path != "" {
		return "", "", "", "", "", "", fmt.Errorf("hunt diff: hub pool cannot pin a customer filesystem path")
	}
	if gitURL != "" {
		if err := ValidateHireHubGitURL(gitURL); err != nil {
			return "", "", "", "", "", "", err
		}
	}
	leftHash, leftSHA, leftBin, err = buildDiffCommitSide(ctx, repoRoot, req, "left", leftCommit, gitURL, path)
	if err != nil {
		return "", "", "", "", "", "", err
	}
	rightHash, rightSHA, rightBin, err = buildDiffCommitSide(ctx, repoRoot, req, "right", rightCommit, gitURL, path)
	if err != nil {
		return "", "", "", "", "", "", err
	}
	if leftHash == rightHash {
		return "", "", "", "", "", "", fmt.Errorf("hunt diff: both commits built the same harness hash")
	}
	return leftHash, leftSHA, rightHash, rightSHA, leftBin, rightBin, nil
}

func buildDiffCommitSide(ctx context.Context, repoRoot string, req CreateRequest, side, commit, gitURL, path string) (hash, contentSHA, binPath string, err error) {
	pinReq := RepoPinRequest{Ref: commit, GitURL: gitURL, Path: path}
	pin, err := HirePinCommit(ctx, repoRoot, pinReq, commit)
	if err != nil {
		return "", "", "", fmt.Errorf("hunt diff: %s pin failed: %w", side, err)
	}
	if pin == nil || strings.TrimSpace(pin.Path) == "" || !commitMatches(pin.CommitSHA, commit) {
		return "", "", "", fmt.Errorf("hunt diff: %s pin does not match commit", side)
	}
	sideReq := req
	sideReq.SourceRel = diffSideSourceRel(req, side)
	sourceRel, err := PrepareHireSource(pin.Path, sideReq)
	if err != nil {
		return "", "", "", fmt.Errorf("hunt diff: %s harness: %w", side, err)
	}
	build, err := HireBuild(ctx, repoRoot, HarnessBuildRequest{
		Pin:            pin,
		SourceRel:      sourceRel,
		TemplateAccept: req.TemplateAccept || SynthRequested(req),
	})
	if err != nil {
		return "", "", "", fmt.Errorf("hunt diff: %s build failed: %w", side, err)
	}
	if build == nil || !build.BuildOK || strings.TrimSpace(build.HarnessHash) == "" {
		return "", "", "", fmt.Errorf("hunt diff: %s build failed", side)
	}
	hash = strings.ToLower(strings.TrimSpace(build.HarnessHash))
	if err := ValidateHexHash(hash); err != nil {
		return "", "", "", fmt.Errorf("hunt diff: %s harness hash rejected", side)
	}
	binPath = strings.TrimSpace(build.BinaryPath)
	blob, rerr := os.ReadFile(binPath)
	if rerr != nil || len(blob) == 0 {
		return "", "", "", fmt.Errorf("hunt diff: %s build failed", side)
	}
	if int64(len(blob)) > CoordinatorHarnessUploadMaxBytes {
		return "", "", "", fmt.Errorf("hunt diff: %s harness exceeds coordinator max", side)
	}
	sum := sha256.Sum256(blob)
	return hash, hex.EncodeToString(sum[:]), binPath, nil
}
