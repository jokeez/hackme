package hunt

import (
	"context"
	"os"
	"path/filepath"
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
	if _, err := ValidateCommitSHA("A1B2C3D"); err == nil {
		t.Fatal("short SHA is not a full commit pin")
	}
	got, err := ValidateCommitSHA("A1B2C3D4E5F60718293A4B5C6D7E8F9012345678")
	if err != nil || got != "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678" {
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
		Commit:     "deadbeefcafebabe000000000000000000000000",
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
		Commit:          "deadbeefcafebabe000000000000000000000000",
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
	if err := ValidateHireHubGitURL("git@github.com:example/repo.git"); err == nil {
		t.Fatal("hub hire must reject SSH git_url")
	}
	if err := ValidateHireHubGitURL("http://github.com/example/repo.git"); err == nil {
		t.Fatal("hub hire must reject non-https git_url")
	}
}

func TestHireHarnessOwnerBind(t *testing.T) {
	root := t.TempDir()
	hash := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if err := BindHireHarnessOwner(root, hash, "HMC-owner-a"); err != nil {
		t.Fatal(err)
	}
	if err := CheckHireHarnessOwner(root, hash, "HMC-owner-a"); err != nil {
		t.Fatal(err)
	}
	if err := CheckHireHarnessOwner(root, hash, "HMC-owner-b"); err == nil {
		t.Fatal("another payer must not attach a bound hire harness")
	}
	if err := BindHireHarnessOwner(root, hash, "HMC-owner-b"); err == nil {
		t.Fatal("rebinding a hire harness to another owner must fail closed")
	}
}

func TestHireLocalAttachRejected(t *testing.T) {
	_, _, err := HireCampaignConfig(context.Background(), t.TempDir(), CreateRequest{
		Package:              HirePackageKey,
		Commit:               "deadbeefcafebabe000000000000000000000000",
		TargetDesc:           "parse a packet",
		HarnessHash:          "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		HarnessContentSHA256: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		PoolDistributed:      false,
	})
	if err == nil || !strings.Contains(err.Error(), "local attach") {
		t.Fatalf("local hash attach: %v", err)
	}
}

func TestHireLocalAutoRunnerEnabled(t *testing.T) {
	prevPin := HirePinCommit
	prevBuild := HireBuild
	t.Cleanup(func() {
		HirePinCommit = prevPin
		HireBuild = prevBuild
	})
	blob := []byte("hire-local-harness")
	HirePinCommit = func(ctx context.Context, repoRoot string, req RepoPinRequest, commit string) (*RepoPinResult, error) {
		return &RepoPinResult{Path: t.TempDir(), Ref: commit, CommitSHA: commit}, nil
	}
	HireBuild = func(ctx context.Context, repoRoot string, req HarnessBuildRequest) (*HarnessBuildResult, error) {
		cache, err := SafeCacheFile(repoRoot, "hunt-harness", "cccccccccccccccccccccccccccccccc", "bin")
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(cache), 0o755); err != nil {
			return nil, err
		}
		if err := SafeWriteFileUnder(repoRoot, cache, blob, 0o755); err != nil {
			return nil, err
		}
		return &HarnessBuildResult{HarnessHash: "cccccccccccccccccccccccccccccccc", BinaryPath: cache, SourceRel: req.SourceRel, PinSHA: req.Pin.CommitSHA, BuildOK: true}, nil
	}
	root := t.TempDir()
	cfg, _, err := HireCampaignConfig(context.Background(), root, CreateRequest{
		Package:         HirePackageKey,
		Commit:          "deadbeefcafebabe000000000000000000000000",
		TargetDesc:      "parse a packet",
		SourceRel:       "fuzz/target.c",
		TemplateAccept:  true,
		PoolDistributed: false,
		OwnerRef:        "HMC-local-owner",
		Repo:            &RepoPinRequest{Path: root},
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg["auto_runner"] != "1" {
		t.Fatalf("local hire auto_runner=%v", cfg["auto_runner"])
	}
	if cfg["hunt_local_runner"] != true {
		t.Fatalf("local hire runner=%v", cfg["hunt_local_runner"])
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
