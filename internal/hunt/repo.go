package hunt

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"hackme/internal/gitutil"
	"hackme/internal/netutil"
)

// Local FindString allowlists (same file as exec sinks) for CodeQL command-injection.
var (
	reRepoHTTPS   = regexp.MustCompile(`^https://[A-Za-z0-9._~:/?#\[\]@!$&'()*+,;=%-]+$`)
	reRepoSSH     = regexp.MustCompile(`^git@[A-Za-z0-9.-]+:[A-Za-z0-9._~/-]+\.git$`)
	reRepoRef     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,200}$`)
	reRepoAbsPath = regexp.MustCompile(`^(/[\p{L}\p{N} ._+-]+)+$`)
	reRepoCommit  = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

var hireCloneLocks sync.Map

func hireDestLock(dest string) *sync.Mutex {
	v, _ := hireCloneLocks.LoadOrStore(dest, &sync.Mutex{})
	return v.(*sync.Mutex)
}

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

func hireIsolateGit(cmd *exec.Cmd) {
	gitutil.IsolateCmd(cmd)
	if cmd == nil {
		return
	}
	rest := []string(nil)
	if len(cmd.Args) > 1 {
		rest = append(rest, cmd.Args[1:]...)
	}
	cmd.Args = append([]string{cmd.Path,
		"-c", "http.followRedirects=false",
		"-c", "protocol.allow=never",
		"-c", "protocol.https.allow=always",
	}, rest...)
	env := cmd.Env
	if env == nil {
		env = os.Environ()
	}
	cmd.Env = append(env,
		"GIT_SSH_COMMAND=false",
		"GIT_ASKPASS=/bin/false",
		"SSH_ASKPASS=/bin/false",
	)
}

func hirePinHTTPSRemote(gitURL string) (string, string, error) {
	gitURL, err := ValidateGitURL(gitURL)
	if err != nil {
		return "", "", err
	}
	if err := ValidateHireHubGitURL(gitURL); err != nil {
		return "", "", err
	}
	u, err := url.Parse(gitURL)
	if err != nil || u.Hostname() == "" {
		return "", "", fmt.Errorf("hunt hire: git_url host rejected")
	}
	host := u.Hostname()
	if err := netutil.AssertHostSafeForEgress(host, false); err != nil {
		return "", "", fmt.Errorf("hunt hire: git_url rejected")
	}
	ips, err := net.LookupIP(host)
	if err != nil || len(ips) == 0 {
		return "", "", fmt.Errorf("hunt hire: git_url dns failed")
	}
	var pin net.IP
	for _, ip := range ips {
		if netutil.IPUnsafeForEgress(ip, netutil.AllowPrivateEgress()) {
			return "", "", fmt.Errorf("hunt hire: git_url rejected")
		}
		if pin == nil && ip.To4() != nil {
			pin = ip.To4()
		}
	}
	if pin == nil {
		pin = ips[0]
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	addr := pin.String()
	if pin.To4() == nil {
		addr = "[" + pin.String() + "]"
	}
	resolve := host + ":" + port + ":" + addr
	return gitURL, resolve, nil
}

func cloneAndCheckoutCommit(ctx context.Context, gitURL, commit, dest string) error {
	var err error
	gitURL, resolve, err := hirePinHTTPSRemote(gitURL)
	if err != nil {
		return err
	}
	commit, err = ValidateCommitSHA(commit)
	if err != nil {
		return err
	}
	dest = filepath.Clean(dest)
	if !reRepoHTTPS.MatchString(gitURL) {
		return fmt.Errorf("hunt pin: sanitized git url empty")
	}
	if !reRepoCommit.MatchString(commit) {
		return fmt.Errorf("hunt pin: sanitized commit empty")
	}
	if !reRepoAbsPath.MatchString(dest) {
		return fmt.Errorf("hunt pin: sanitized git dest empty")
	}
	lock := hireDestLock(dest)
	lock.Lock()
	defer lock.Unlock()

	if sha, herr := gitHead(ctx, dest); herr == nil && commitMatches(sha, commit) {
		return nil
	}
	tmp, err := hireTempDest(dest)
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	cloneCtx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cloneCtx, "git", "clone", "--depth", "1", "--", gitURL, tmp)
	hireIsolateGit(cmd)
	cmd.Args = append([]string{cmd.Args[0], "-c", "http.curloptResolve=" + resolve}, cmd.Args[1:]...)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("hunt pin: git clone failed")
	}
	fetch := exec.CommandContext(cloneCtx, "git", "-C", tmp, "fetch", "--depth", "1", "origin", commit)
	hireIsolateGit(fetch)
	fetch.Args = append([]string{fetch.Args[0], "-c", "http.curloptResolve=" + resolve}, fetch.Args[1:]...)
	if err := fetch.Run(); err != nil {
		return fmt.Errorf("hunt pin: git fetch commit failed")
	}
	co := exec.CommandContext(cloneCtx, "git", "-C", tmp, "checkout", "--force", "--detach", commit)
	hireIsolateGit(co)
	if err := co.Run(); err != nil {
		return fmt.Errorf("hunt pin: git checkout commit failed")
	}
	sha, herr := gitHead(cloneCtx, tmp)
	if herr != nil || !commitMatches(sha, commit) {
		return fmt.Errorf("hunt pin: clone HEAD does not match commit pin")
	}
	if err := os.RemoveAll(dest); err != nil {
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		return fmt.Errorf("hunt pin: could not install clone")
	}
	return nil
}

func hireTempDest(dest string) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	tmp := dest + ".part-" + hex.EncodeToString(b[:])
	if !reRepoAbsPath.MatchString(tmp) {
		return "", fmt.Errorf("hunt pin: sanitized git dest empty")
	}
	_ = os.RemoveAll(tmp)
	return tmp, nil
}

func snapshotLocalCommit(ctx context.Context, src, commit, dest string) error {
	commit, err := ValidateCommitSHA(commit)
	if err != nil {
		return err
	}
	src = filepath.Clean(src)
	dest = filepath.Clean(dest)
	if !reRepoAbsPath.MatchString(src) || !reRepoAbsPath.MatchString(dest) {
		return fmt.Errorf("hunt hire: sanitized snapshot path empty")
	}
	if !reRepoCommit.MatchString(commit) {
		return fmt.Errorf("hunt hire: sanitized commit empty")
	}
	marker := filepath.Join(dest, ".hackme-hire-pin")
	if raw, rerr := os.ReadFile(marker); rerr == nil && strings.TrimSpace(string(raw)) == commit {
		return nil
	}
	tmp, err := hireTempDest(dest)
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return err
	}
	archCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	archive := exec.CommandContext(archCtx, "git", "-C", src, "archive", "--format=tar", commit)
	gitutil.IsolateCmd(archive)
	tar := exec.CommandContext(archCtx, "tar", "-x", "-C", tmp)
	pr, pw := io.Pipe()
	archive.Stdout = pw
	tar.Stdin = pr
	if err := archive.Start(); err != nil {
		_ = pw.Close()
		_ = pr.Close()
		return fmt.Errorf("hunt hire: local snapshot failed")
	}
	if err := tar.Start(); err != nil {
		_ = archive.Process.Kill()
		_ = pw.Close()
		_ = pr.Close()
		return fmt.Errorf("hunt hire: local snapshot failed")
	}
	archErr := archive.Wait()
	_ = pw.Close()
	tarErr := tar.Wait()
	_ = pr.Close()
	if archErr != nil || tarErr != nil {
		return fmt.Errorf("hunt hire: local snapshot failed")
	}
	if err := os.WriteFile(filepath.Join(tmp, ".hackme-hire-pin"), []byte(commit+"\n"), 0o644); err != nil {
		return err
	}
	if err := os.RemoveAll(dest); err != nil {
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		return fmt.Errorf("hunt hire: could not install local snapshot")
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
