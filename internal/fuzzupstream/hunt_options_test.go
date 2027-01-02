package fuzzupstream

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTargetIDsFromFlags(t *testing.T) {
	if TargetIDsFromFlags("all") != nil {
		t.Fatal("all => nil")
	}
	got := TargetIDsFromFlags("mpack, tinycbor")
	if len(got) != 2 || got[0] != "mpack" || got[1] != "tinycbor" {
		t.Fatalf("%v", got)
	}
}

func TestHuntWithOptionsRecordsDictAndCorpus(t *testing.T) {
	// Use a trivial echo-like binary that always exits 0 (no crash).
	// On Linux /bin/true ignores stdin.
	bin := "/bin/true"
	if _, err := os.Stat(bin); err != nil {
		t.Skip("no /bin/true")
	}
	dir := t.TempDir()
	corpus := filepath.Join(dir, "corpus")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rep, err := HuntWithOptions(ctx, ".", Target{ID: "mpack", Title: "t"}, bin,
		[][]byte{[]byte("{}"), []byte("[]")}, 80, 256, 3, HuntRunOptions{
			MutatorDict: []byte(`nulltrue`),
			CorpusDir:   corpus,
			MaxCorpus:   32,
		})
	if err != nil {
		t.Fatal(err)
	}
	if rep.DictBytes == 0 {
		t.Fatal("expected dict bytes recorded")
	}
	if rep.Iterations == 0 {
		t.Fatal("expected iterations")
	}
	if rep.Verdict != "CLEAN" {
		t.Fatalf("verdict=%s", rep.Verdict)
	}
}

func TestHuntWithOptionsFailClosedOnRunnerError(t *testing.T) {
	bin := "/bin/true"
	if _, err := os.Stat(bin); err != nil {
		t.Skip("no /bin/true")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rep, err := HuntWithOptions(ctx, ".", Target{ID: "mpack", Title: "t"}, bin,
		[][]byte{[]byte("{}")}, 8, 256, 3, HuntRunOptions{
			FailClosed: true,
			Runner: func(ctx context.Context, bin string, args []string, env []string, stdin []byte, wall time.Duration) (string, error) {
				return "", errors.New("hunt isolate: bwrap required")
			},
		})
	if err == nil {
		t.Fatalf("isolate/exec failure must not return CLEAN: %+v", rep)
	}
}

func TestRunHuntRequireIsolateWithoutRunner(t *testing.T) {
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6; i++ {
		if _, statErr := os.Stat(filepath.Join(root, "upstream", "oss_cve_targets.json")); statErr == nil {
			break
		}
		root = filepath.Dir(root)
	}
	_, err = RunHunt(context.Background(), HuntOptions{
		RepoRoot:       root,
		OutDir:         t.TempDir(),
		TargetIDs:      []string{"jsmn"},
		RequireIsolate: true,
	})
	if err == nil {
		t.Fatal("OSS research Hunt must fail closed when isolate is required and no runner is set")
	}
	if !strings.Contains(err.Error(), "isolate runner") {
		t.Fatalf("want isolate runner required, got %v", err)
	}
}

func TestHuntParentWallOutlastsTargets(t *testing.T) {
	for _, c := range []struct {
		limit, n int
		share    bool
		sum      int
	}{{300, 2, false, 600}, {300, 1, false, 300}, {0, 2, false, 1200}, {300, 3, true, 300}, {60, 4, true, 120}} {
		if got := huntParentWallSec(c.limit, c.n, c.share); got <= c.sum {
			t.Errorf("huntParentWallSec(%d, %d, %v) = %d, want > %d", c.limit, c.n, c.share, got, c.sum)
		}
	}
}

func TestHuntWithOptionsReportsExecErrors(t *testing.T) {
	bin := "/bin/true"
	if _, err := os.Stat(bin); err != nil {
		t.Skip("no /bin/true")
	}
	var got []string
	_, err := HuntWithOptions(context.Background(), ".", Target{ID: "mpack", Title: "t"}, bin,
		[][]byte{[]byte("{}")}, 20, 256, 10, HuntRunOptions{
			FailClosed: true,
			Runner: func(ctx context.Context, bin string, args []string, env []string, stdin []byte, wall time.Duration) (string, error) {
				return "bwrap: detail", errors.New("hunt isolate: bwrap required")
			},
			OnExecError: func(i int, err error, tail string) { got = append(got, err.Error()+"|"+tail) },
		})
	if err == nil || !strings.Contains(err.Error(), "20 infra errors") {
		t.Fatalf("want fail-closed error, got %v", err)
	}
	if len(got) != maxReportedExecErrors || got[0] != "hunt isolate: bwrap required|bwrap: detail" {
		t.Fatalf("reported %q", got)
	}
}
