package main

import (
	"flag"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// A process's arguments are world-readable on Linux, so -token hands the
// coordinator token to every local account via /proc/<pid>/cmdline. The flag has
// to keep working - a running miner must not break over a warning - so the
// contract under test is that it warns when used and stays quiet otherwise.
func TestTokenOnArgvWarns(t *testing.T) {
	if os.Getenv("HACKME_TOKEN_ARGV_CHILD") == "1" {
		// Child: a fresh FlagSet, because flag.Visit reports only what was set.
		flag.CommandLine = flag.NewFlagSet("workerpoh", flag.ContinueOnError)
		tok := flag.String("token", "", "coordinator admin token")
		_ = flag.String("worker", "", "worker id")
		if err := flag.CommandLine.Parse(strings.Fields(os.Getenv("HACKME_TOKEN_ARGV_ARGS"))); err != nil {
			t.Fatalf("parse: %v", err)
		}
		_ = tok
		warnIfTokenCameFromArgv()
		return
	}

	for _, tc := range []struct {
		name     string
		args     string
		wantWarn bool
	}{
		{"token on the command line warns", "-token=secret-value", true},
		{"no token flag stays quiet", "", false},
		{"an unrelated flag stays quiet", "-worker=w1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=TestTokenOnArgvWarns")
			cmd.Env = append(os.Environ(),
				"HACKME_TOKEN_ARGV_CHILD=1",
				"HACKME_TOKEN_ARGV_ARGS="+tc.args,
			)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("child: %v\n%s", err, out)
			}
			got := strings.Contains(string(out), "readable by every local")
			if got != tc.wantWarn {
				t.Fatalf("warned=%v want %v for args %q\n%s", got, tc.wantWarn, tc.args, out)
			}
			// The warning must never quote the token itself.
			if strings.Contains(string(out), "secret-value") {
				t.Fatal("the warning printed the token value")
			}
		})
	}
}
