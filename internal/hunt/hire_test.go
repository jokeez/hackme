package hunt

import (
	"context"
	"strings"
	"testing"
)

func TestValidateCommitSHAAndSourceRel(t *testing.T) {
	if _, err := ValidateCommitSHA(""); err == nil {
		t.Fatal("missing commit must fail closed")
	}
	if _, err := ValidateCommitSHA("main"); err == nil {
		t.Fatal("branch name is not a commit pin")
	}
	got, err := ValidateCommitSHA("A1B2C3D")
	if err != nil || got != "a1b2c3d" {
		t.Fatalf("commit=%q err=%v", got, err)
	}
	if _, err := ValidateHireSourceRel("../secret.c"); err == nil {
		t.Fatal("path traversal must fail closed")
	}
	if _, err := ValidateHireSourceRel("/etc/passwd"); err == nil {
		t.Fatal("absolute source_rel must fail closed")
	}
	if _, err := ValidateHireSourceRel("src/lib.rs"); err == nil {
		t.Fatal("rust auto-build must fail closed")
	}
	if _, err := ValidateHireSourceRel("fuzz/target.c"); err != nil {
		t.Fatal(err)
	}
}

func TestHireCampaignConfigFailClosed(t *testing.T) {
	_, _, err := HireCampaignConfig(context.Background(), t.TempDir(), CreateRequest{
		Package:    HirePackageKey,
		TargetDesc: "parse a packet",
		SourceRel:  "fuzz/target.c",
	})
	if err == nil || !strings.Contains(err.Error(), "commit pin required") {
		t.Fatalf("missing pin: %v", err)
	}

	_, _, err = HireCampaignConfig(context.Background(), t.TempDir(), CreateRequest{
		Package:    HirePackageKey,
		Commit:     "deadbeef",
		TargetDesc: "parse a packet",
		SourceRel:  "../escape.c",
		Repo:       &RepoPinRequest{GitURL: "https://github.com/example/repo.git"},
	})
	if err == nil || !strings.Contains(err.Error(), "path traversal") {
		t.Fatalf("traversal: %v", err)
	}

	prevPin := HirePinCommit
	prevBuild := HireBuild
	t.Cleanup(func() {
		HirePinCommit = prevPin
		HireBuild = prevBuild
	})
	HirePinCommit = func(ctx context.Context, repoRoot string, req RepoPinRequest, commit string) (*RepoPinResult, error) {
		return &RepoPinResult{Path: t.TempDir(), GitURL: req.GitURL, Ref: commit, CommitSHA: commit}, nil
	}
	HireBuild = func(ctx context.Context, repoRoot string, req HarnessBuildRequest) (*HarnessBuildResult, error) {
		return nil, errString("clang exploded")
	}
	_, _, err = HireCampaignConfig(context.Background(), t.TempDir(), CreateRequest{
		Package:         HirePackageKey,
		Commit:          "deadbeefcafebabe",
		TargetDesc:      "parse a packet",
		SourceRel:       "fuzz/target.c",
		TemplateAccept:  true,
		PoolDistributed: true,
		Repo:            &RepoPinRequest{GitURL: "https://github.com/example/repo.git"},
	})
	if err == nil || !strings.Contains(err.Error(), "build failed") {
		t.Fatalf("build failure must fail closed: %v", err)
	}
}

func TestHireGitURLRejectsLoopback(t *testing.T) {
	t.Setenv("HACKME_ALLOW_PRIVATE_EGRESS", "0")
	if _, err := ValidateGitURL("https://127.0.0.1/repo.git"); err == nil {
		t.Fatal("loopback git_url must fail closed")
	}
	if _, err := ValidateGitURL("https://169.254.169.254/latest/meta-data"); err == nil {
		t.Fatal("metadata git_url must fail closed")
	}
}

func TestStripCoordinatorHireFields(t *testing.T) {
	cfg := map[string]any{
		"hunt_package":     HirePackageKey,
		"hunt_source":      "inventory",
		"hunt_target_desc": "secret parser in /var/lib/customer",
		"hunt_pin_path":    "/var/lib/hackme/hunt-repos/customer",
		"hunt_git_url":     "https://git.example.invalid/customer.git",
		"hunt_source_rel":  "fuzz/secret.c",
		"harness_hash":     "abcd1234",
	}
	StampPrivateRepoBoundary(cfg)
	StripCoordinatorRepoPaths(cfg)
	for _, key := range []string{"hunt_target_desc", "hunt_pin_path", "hunt_git_url", "hunt_source_rel"} {
		if _, ok := cfg[key]; ok {
			t.Fatalf("stored %s", key)
		}
	}
	if cfg["harness_hash"] != "abcd1234" {
		t.Fatalf("stripped harness hash: %#v", cfg)
	}
	if !IsPrivateRepoHunt(cfg) {
		t.Fatal("hire campaign must stay private-repo")
	}
}

type errString string

func (e errString) Error() string { return string(e) }

func TestPublicPackagesIncludeHire(t *testing.T) {
	found := false
	for _, p := range PublicPackages() {
		if p.Key == HirePackageKey {
			found = true
			if p.BudgetHMC != HireBudgetHMC {
				t.Fatalf("hire price=%v", p.BudgetHMC)
			}
		}
	}
	if !found {
		t.Fatal("public packages must include hunt_harness")
	}
}
