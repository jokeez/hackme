package hunt

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestHireIsolateGitDisablesRedirectsAndSSH(t *testing.T) {
	cmd := exec.Command("git", "clone", "--", "https://example.invalid/repo.git", "/tmp/hire-dest")
	hireIsolateGit(cmd)
	joined := strings.Join(cmd.Args, " ")
	if !strings.Contains(joined, "http.followRedirects=false") {
		t.Fatalf("redirects must be disabled: %s", joined)
	}
	if !strings.Contains(joined, "protocol.https.allow=always") {
		t.Fatalf("https-only protocol missing: %s", joined)
	}
	env := strings.Join(cmd.Env, "\n")
	if !strings.Contains(env, "GIT_SSH_COMMAND=false") {
		t.Fatal("hire clone must not use hub SSH keys")
	}
}

func TestPinRepoCommitLocalSnapshotIgnoresDirtyTree(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git required")
	}
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("tar required")
	}
	src := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = src
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=hire", "GIT_AUTHOR_EMAIL=hire@example.invalid", "GIT_COMMITTER_NAME=hire", "GIT_COMMITTER_EMAIL=hire@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	run("git", "init")
	run("git", "config", "user.email", "hire@example.invalid")
	run("git", "config", "user.name", "hire")
	if err := os.WriteFile(filepath.Join(src, "target.c"), []byte("int committed;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("git", "add", "target.c")
	run("git", "commit", "-m", "pin")
	shaOut, err := exec.Command("git", "-C", src, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	commit := strings.TrimSpace(string(shaOut))
	if err := os.WriteFile(filepath.Join(src, "target.c"), []byte("int dirty;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	pin, err := PinRepoCommit(context.Background(), root, RepoPinRequest{Path: src}, commit)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(pin.Path, "target.c"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "int committed;\n" {
		t.Fatalf("snapshot used dirty working tree: %q", got)
	}
	if pin.CommitSHA != strings.ToLower(commit) {
		t.Fatalf("pin sha=%q want %q", pin.CommitSHA, commit)
	}
}

func TestCloneAndCheckoutCommitRejectsSSH(t *testing.T) {
	err := cloneAndCheckoutCommit(context.Background(), "git@github.com:example/repo.git", "deadbeefcafebabe000000000000000000000000", filepath.Join(t.TempDir(), "dest"))
	if err == nil {
		t.Fatal("SSH clone must fail closed")
	}
}
