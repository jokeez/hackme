package fuzzupstream

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// redisx copies headers out of the xchange clone. git creates .git before
// include/xjson.h is checked out, so a bare .git check races a parallel clone.
func TestRedisxWaitsForXchangeCheckout(t *testing.T) {
	root := t.TempDir()
	xchange := filepath.Join(root, ".cache", "oss-cve-clones", "xchange")
	redisx := filepath.Join(root, ".cache", "oss-cve-clones", "redisx")
	if err := os.MkdirAll(redisx, 0o755); err != nil {
		t.Fatal(err)
	}

	cloneErr := make(chan error, 1)
	go func() {
		cloneErr <- cloneRepo(context.Background(), "https://github.com/Sigmyne/xchange", "main", xchange)
	}()

	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(xchange, ".git")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("xchange clone did not create .git")
		}
		time.Sleep(20 * time.Millisecond)
	}

	vendorErr := injectOSSCveBuildStubs(root, "redisx", redisx)
	if err := <-cloneErr; err != nil {
		t.Fatal(err)
	}
	if vendorErr != nil {
		t.Fatalf("redisx vendor during xchange clone: %v", vendorErr)
	}
	header := filepath.Join(redisx, "deps", "xchange", "xjson.h")
	if _, err := os.Stat(header); err != nil {
		t.Fatalf("redisx missing vendored xjson.h: %v", err)
	}
}
