package hunt

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiffCommitBuildRequested(t *testing.T) {
	req := CreateRequest{
		LeftCommit:  "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		RightCommit: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		SourceRel:   "fuzz/target.c",
		Repo:        &RepoPinRequest{GitURL: "https://github.com/example/repo.git"},
	}
	if !DiffCommitBuildRequested(req) {
		t.Fatal("two full commits with a harness source must build")
	}
	req.LeftHarnessHash = "abcd1234"
	if DiffCommitBuildRequested(req) {
		t.Fatal("hash sides must not also build from commits")
	}
}

func TestPaidDiffCommitBuildUsesBothPins(t *testing.T) {
	prevPin, prevBuild := HirePinCommit, HireBuild
	t.Cleanup(func() {
		HirePinCommit = prevPin
		HireBuild = prevBuild
	})
	root := t.TempDir()
	seen := map[string]int{}
	HirePinCommit = func(ctx context.Context, repoRoot string, req RepoPinRequest, commit string) (*RepoPinResult, error) {
		seen[commit]++
		return &RepoPinResult{Path: t.TempDir(), GitURL: req.GitURL, Ref: commit, CommitSHA: commit}, nil
	}
	HireBuild = func(ctx context.Context, repoRoot string, req HarnessBuildRequest) (*HarnessBuildResult, error) {
		hash := "11111111111111111111111111111111"
		blob := []byte("left-harness")
		if req.Pin != nil && req.Pin.CommitSHA == "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" {
			hash = "22222222222222222222222222222222"
			blob = []byte("right-harness")
		}
		cache, err := SafeCacheFile(repoRoot, "hunt-harness", hash, "bin")
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(cache), 0o755); err != nil {
			return nil, err
		}
		if err := SafeWriteFileUnder(repoRoot, cache, blob, 0o755); err != nil {
			return nil, err
		}
		return &HarnessBuildResult{HarnessHash: hash, BinaryPath: cache, SourceRel: req.SourceRel, PinSHA: req.Pin.CommitSHA, BuildOK: true}, nil
	}
	cfg, _, err := PaidDiffCampaignConfig(context.Background(), root, CreateRequest{
		Package:     DiffPackageKey,
		Family:      "packet",
		LeftCommit:  "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		RightCommit: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		SourceRel:   "fuzz/target.c",
		BudgetHMC:   20,
		InputsHex:   []string{"7b7d"},
		Repo:        &RepoPinRequest{GitURL: "https://github.com/example/repo.git"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg["hunt_diff_commit_build"] != true {
		t.Fatalf("cfg=%#v", cfg)
	}
	if cfg["left_harness_hash"] == cfg["right_harness_hash"] {
		t.Fatal("commit sides must publish distinct harness hashes")
	}
	if cfg["pool_distributed"] != false {
		t.Fatal("differential must stay off the pool")
	}
	if seen["aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"] != 1 || seen["bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"] != 1 {
		t.Fatalf("pins=%v", seen)
	}
}

func TestPaidDiffCommitBuildRequiresCustomerInputs(t *testing.T) {
	_, _, err := PaidDiffCampaignConfig(context.Background(), t.TempDir(), CreateRequest{
		Package:     DiffPackageKey,
		Family:      "packet",
		LeftCommit:  "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		RightCommit: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		SourceRel:   "fuzz/target.c",
		BudgetHMC:   20,
		Repo:        &RepoPinRequest{GitURL: "https://github.com/example/repo.git"},
	})
	if err == nil || !strings.Contains(err.Error(), "inputs_hex") {
		t.Fatalf("commit build without customer inputs must fail closed, err=%v", err)
	}
}

func TestPaidDiffRejectsShortCommitBuild(t *testing.T) {
	_, _, err := PaidDiffCampaignConfig(context.Background(), t.TempDir(), CreateRequest{
		Package:     DiffPackageKey,
		Family:      "packet",
		LeftCommit:  "deadbeef",
		RightCommit: "cafebabe",
		SourceRel:   "fuzz/target.c",
		Repo:        &RepoPinRequest{GitURL: "https://github.com/example/repo.git"},
		InputsHex:   []string{"7b7d"},
	})
	if err == nil {
		t.Fatal("abbreviated commits must not build")
	}
}
