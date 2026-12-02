package main

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestNoDefaultHTTPClientInProductionCode keeps http.DefaultClient out of shipped code.
//
// It has no timeout, so a hung peer pins a goroutine forever, and it follows up to ten
// redirects. Go strips only Authorization, WWW-Authenticate, Cookie and Cookie2 when a
// redirect crosses hosts: a custom header rides along. Several call paths here send
// X-Hackme-Admin-Token or X-Hackme-Orders-Owner-Sig, so a 302 from a coordinator URL
// would hand that secret to whatever host the redirect names.
//
// internal/hunt/artifact.go already said this in a comment; internal/poolsync/prepaid_mint.go
// then shipped the one use of it in the tree (fixed 2026-12-02). The rule is cheap to state
// as a test, so state it: use netutil.HTTPClientNoRedirect, netutil.HTTPClientPoolOriginDial,
// or an http.Client with CheckRedirect set.
func TestNoDefaultHTTPClientInProductionCode(t *testing.T) {
	var offenders []string
	err := filepath.WalkDir(".", func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "vendor", "node_modules", "web", "kernels", "testdata":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return nil
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
		line := 0
		for sc.Scan() {
			line++
			text := sc.Text()
			// A comment may name it (the rule itself is written down in a few places).
			if strings.HasPrefix(strings.TrimSpace(text), "//") {
				continue
			}
			if strings.Contains(text, "http.DefaultClient") {
				offenders = append(offenders, filepath.ToSlash(path)+":"+itoa(line))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	if len(offenders) > 0 {
		t.Fatalf("http.DefaultClient in production code (no timeout, follows redirects, "+
			"leaks custom auth headers across hosts) — use netutil.HTTPClientNoRedirect or set CheckRedirect:\n  %s",
			strings.Join(offenders, "\n  "))
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
