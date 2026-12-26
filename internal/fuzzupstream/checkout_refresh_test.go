package fuzzupstream

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestCheckoutCloneRefMovesBranchToFetchedTip(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git required")
	}
	daemon := "git"
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	work := filepath.Join(root, "work")
	clone := filepath.Join(root, "clone")
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=hunt", "GIT_AUTHOR_EMAIL=hunt@example.invalid",
			"GIT_COMMITTER_NAME=hunt", "GIT_COMMITTER_EMAIL=hunt@example.invalid",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	git(root, "init", "--bare", remote)
	git(work, "init", "-b", "master")
	if err := os.WriteFile(filepath.Join(work, "src.c"), []byte("int a;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(work, "add", "src.c")
	git(work, "commit", "-m", "old")
	git(work, "remote", "add", "origin", remote)
	git(work, "push", "origin", "master")

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	serve := exec.Command(daemon, "daemon", "--reuseaddr", "--export-all",
		"--base-path="+root, fmt.Sprintf("--port=%d", port), "--listen=127.0.0.1")
	if err := serve.Start(); err != nil {
		t.Skip("git daemon required")
	}
	defer func() { _ = serve.Process.Kill(); _, _ = serve.Process.Wait() }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 100*time.Millisecond)
		if err == nil {
			_ = c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("git daemon did not start")
		}
		time.Sleep(50 * time.Millisecond)
	}
	url := fmt.Sprintf("git://127.0.0.1:%d/remote.git", port)
	git(root, "clone", "--depth", "1", "--branch", "master", url, clone)

	if err := os.WriteFile(filepath.Join(work, "src.c"), []byte("int b;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(work, "add", "src.c")
	git(work, "commit", "-m", "new")
	git(work, "push", "origin", "master")

	if err := checkoutCloneRef(context.Background(), clone, "master"); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(clone, "src.c"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "int b;\n" {
		t.Fatalf("clone stayed on the stale branch tip: %q", got)
	}

	git(clone, "remote", "set-url", "origin", "git://127.0.0.1:1/remote.git")
	if err := checkoutCloneRef(context.Background(), clone, "master"); err == nil {
		t.Fatal("a failed fetch must not keep the previous checkout")
	}
	lock := filepath.Join(clone, ".git", "index.lock")
	if err := os.WriteFile(lock, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(lock, old, old); err != nil {
		t.Fatal(err)
	}
	clearStaleGitLocks(clone)
	if _, err := os.Stat(lock); !os.IsNotExist(err) {
		t.Fatal("stale index.lock was left in place")
	}
}
