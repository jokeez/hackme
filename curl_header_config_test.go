package main

import (
	"os"
	"strings"
	"testing"
)

// A leaked coordinator/admin token must never reach curl's argv (/proc/<pid>/cmdline is
// world-readable). curlHeaderConfig must route headers through a 0600 --config file.
func TestCurlHeaderConfigKeepsSecretsOutOfArgv(t *testing.T) {
	const tok = "s3cr3t-admin-token"
	args, cleanup, err := curlHeaderConfig(map[string]string{
		"Content-Type":         "application/json",
		"X-Hackme-Admin-Token": tok,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if len(args) != 2 || args[0] != "--config" {
		t.Fatalf("want [--config <path>], got %v", args)
	}
	path := args[1]
	// argv carries only the path, never the token.
	if strings.Contains(strings.Join(args, " "), tok) {
		t.Fatalf("token leaked into argv: %v", args)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("config file perms = %o, want 600", perm)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body := string(b)
	if !strings.Contains(body, `header = "X-Hackme-Admin-Token: `+tok+`"`) {
		t.Fatalf("token header missing/misformatted:\n%s", body)
	}
	cleanup()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("cleanup did not remove the config file")
	}
}

func TestCurlHeaderConfigEmptyIsNoop(t *testing.T) {
	args, cleanup, err := curlHeaderConfig(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if args != nil {
		t.Fatalf("want nil args for empty headers, got %v", args)
	}
}
