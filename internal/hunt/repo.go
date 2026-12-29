package hunt

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"hackme/internal/gitutil"
)

// Local FindString allowlists (same file as exec sinks) for CodeQL command-injection.
var (
	reRepoHTTPS   = regexp.MustCompile(`^https://[A-Za-z0-9._~:/?#\[\]@!$&'()*+,;=%-]+$`)
	reRepoSSH     = regexp.MustCompile(`^git@[A-Za-z0-9.-]+:[A-Za-z0-9._~/-]+\.git$`)
	reRepoRef     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,200}$`)
	reRepoAbsPath = regexp.MustCompile(`^(/[\p{L}\p{N} ._+-]+)+$`)
	reRepoCommit  = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
)

// RepoPinRequest pins a local path or git clone at ref.
type RepoPinRequest struct {
	Path   string `json:"path,omitempty"`
	GitURL string `json:"git_url,omitempty"`
	Ref    string `json:"ref,omitempty"`
}

// RepoPinResult is a pinned repo root for Hunt inventory/build.
type RepoPinResult struct {
	Path      string `json:"path"`
	GitURL    string `json:"git_url,omitempty"`
	Ref       string `json:"ref,omitempty"`
	CommitSHA string `json:"commit_sha,omitempty"`
	PinnedAt  int64  `json:"pinned_at"`
}

// PinRepo resolves a local directory or shallow git clone for Hunt.
func PinRepo(ctx context.Context, repoRoot string, req RepoPinRequest) (*RepoPinResult, error) {
	if repoRoot == "" {
		repoRoot = RepoRoot()
	}
	gitURL := strings.TrimSpace(req.GitURL)
	ref := strings.TrimSpace(req.Ref)
	if ref == "" {
		ref = "main"
	}
	now := time.Now().Unix()
	if gitURL != "" {
		gitURL, err := ValidateGitURL(gitURL)
		if err != nil {
			return nil, err
		}
		ref, err = ValidateGitRef(ref)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256([]byte(gitURL))
		dest, err := SafeJoinUnder(repoRoot, ".cache", "hunt-repos", hex.EncodeToString(sum[:8]))
		if err != nil {
			return nil, err
		}
		if err := cloneOrUpdate(ctx, gitURL, ref, dest); err != nil {
			return nil, err
		}
		sha, _ := gitHead(ctx, dest)
		return &RepoPinResult{Path: dest, GitURL: gitURL, Ref: ref, CommitSHA: sha, PinnedAt: now}, nil
	}
	path := strings.TrimSpace(req.Path)
	if path == "" {
		return nil, errors.New("hunt pin: path or git_url required")
	}
	abs, err := resolveInventoryRoot(repoRoot, path)
	if err != nil {
		return nil, err
	}
	sha, _ := gitHead(ctx, abs)
	return &RepoPinResult{Path: abs, Ref: ref, CommitSHA: sha, PinnedAt: now}, nil
}

func cloneOrUpdate(ctx context.Context, gitURL, ref, dest string) error {
	var err error
	gitURL, err = ValidateGitURL(gitURL)
	if err != nil {
		return err
	}
	ref, err = ValidateGitRef(ref)
	if err != nil {
		return err
	}
	dest = filepath.Clean(dest)
	// MatchString barrier guards (CodeQL command-injection) — not FindString alone.
	if !(reRepoHTTPS.MatchString(gitURL) || reRepoSSH.MatchString(gitURL)) {
		return fmt.Errorf("hunt pin: sanitized git url empty")
	}
	if !reRepoRef.MatchString(ref) {
		return fmt.Errorf("hunt pin: sanitized git ref empty")
	}
	if !reRepoAbsPath.MatchString(dest) {
		return fmt.Errorf("hunt pin: sanitized git dest empty")
	}
	if _, err := os.Stat(filepath.Join(dest, ".git")); err == nil {
		return checkoutCloneRef(ctx, dest, ref)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	cloneCtx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cloneCtx, "git", "clone", "--depth", "1", "--branch", ref, "--", gitURL, dest)
	gitutil.IsolateCmd(cmd)
	if err := cmd.Run(); err != nil {
		_ = os.RemoveAll(dest)
		cmd2 := exec.CommandContext(cloneCtx, "git", "clone", "--depth", "1", "--", gitURL, dest)
		gitutil.IsolateCmd(cmd2)
		if err2 := cmd2.Run(); err2 != nil {
			return fmt.Errorf("hunt pin: git clone: %w", err)
		}
		return checkoutCloneRef(ctx, dest, ref)
	}
	return nil
}

func checkoutCloneRef(ctx context.Context, dest, ref string) error {
	if ref == "" {
		return nil
	}
	var err error
	ref, err = ValidateGitRef(ref)
	if err != nil {
		return err
	}
	dest = filepath.Clean(dest)
	if !reRepoRef.MatchString(ref) || !reRepoAbsPath.MatchString(dest) {
		return fmt.Errorf("hunt pin: sanitized checkout args empty")
	}
	checkCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	refs := []string{ref}
	if ref == "master" {
		refs = append(refs, "main")
	} else if ref == "main" {
		refs = append(refs, "master")
	}
	for _, cand := range refs {
		if !reRepoRef.MatchString(cand) {
			continue
		}
		fetch := exec.CommandContext(checkCtx, "git", "-C", dest, "fetch", "--depth", "1", "origin", cand)
		gitutil.IsolateCmd(fetch)
		_ = fetch.Run()
		co := exec.CommandContext(checkCtx, "git", "-C", dest, "checkout", "--force", "--", cand)
		gitutil.IsolateCmd(co)
		if co.Run() == nil {
			return nil
		}
	}
	rev := exec.CommandContext(checkCtx, "git", "-C", dest, "rev-parse", "HEAD")
	gitutil.IsolateCmd(rev)
	if rev.Run() == nil {
		return nil
	}
	return fmt.Errorf("hunt pin: git checkout %s failed", ref)
}

func hireCloneDest(repoRoot, gitURL, commit string) (string, error) {
	sum := sha256.Sum256([]byte(gitURL + "\x00" + commit))
	return SafeJoinUnder(repoRoot, ".cache", "hunt-repos", "hire-"+hex.EncodeToString(sum[:8]))
}

func cloneAndCheckoutCommit(ctx context.Context, gitURL, commit, dest string) error {
	var err error
	gitURL, err = ValidateGitURL(gitURL)
	if err != nil {
		return err
	}
	commit, err = ValidateCommitSHA(commit)
	if err != nil {
		return err
	}
	dest = filepath.Clean(dest)
	if !(reRepoHTTPS.MatchString(gitURL) || reRepoSSH.MatchString(gitURL)) {
		return fmt.Errorf("hunt pin: sanitized git url empty")
	}
	if !reRepoCommit.MatchString(commit) {
		return fmt.Errorf("hunt pin: sanitized commit empty")
	}
	if !reRepoAbsPath.MatchString(dest) {
		return fmt.Errorf("hunt pin: sanitized git dest empty")
	}
	if _, err := os.Stat(filepath.Join(dest, ".git")); err != nil {
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		cloneCtx, cancel := context.WithTimeout(ctx, 180*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cloneCtx, "git", "clone", "--depth", "1", "--", gitURL, dest)
		gitutil.IsolateCmd(cmd)
		if err := cmd.Run(); err != nil {
			_ = os.RemoveAll(dest)
			return fmt.Errorf("hunt pin: git clone: %w", err)
		}
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	fetch := exec.CommandContext(fetchCtx, "git", "-C", dest, "fetch", "--depth", "1", "origin", commit)
	gitutil.IsolateCmd(fetch)
	if err := fetch.Run(); err != nil {
		_ = os.RemoveAll(dest)
		return fmt.Errorf("hunt pin: git fetch commit failed")
	}
	co := exec.CommandContext(fetchCtx, "git", "-C", dest, "checkout", "--force", "--", commit)
	gitutil.IsolateCmd(co)
	if err := co.Run(); err != nil {
		_ = os.RemoveAll(dest)
		return fmt.Errorf("hunt pin: git checkout commit failed")
	}
	return nil
}

func gitHead(ctx context.Context, dir string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		return "", nil
	}
	return strings.TrimSpace(string(out)), nil
}
