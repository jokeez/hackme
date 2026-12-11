//go:build !windows

package hunt

import (
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// fimasw write-side report: host writes into cage-bound dirs followed planted
// symlinks. Each case plants a link and asserts the victim outside root is untouched.
func TestWriteBeneathNeverFollowsPlantedLinks(t *testing.T) {
	victimDir := t.TempDir()
	victim := filepath.Join(victimDir, "authorized_keys")
	mustW := func(p string, b string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(label string) {
		t.Helper()
		b, err := os.ReadFile(victim)
		if err != nil || string(b) != "ssh-ed25519 KEEP" {
			t.Fatalf("%s: victim changed: %q %v", label, b, err)
		}
	}
	mustW(victim, "ssh-ed25519 KEEP")

	// A: final component symlink (merge_stats.json).
	parent := t.TempDir()
	if err := os.Symlink(victim, filepath.Join(parent, "merge_stats.json")); err != nil {
		t.Fatal(err)
	}
	if err := writeFileBeneath(parent, filepath.Join(parent, "merge_stats.json"), []byte("{}"), 0o644); err != nil {
		t.Fatalf("write should replace the link with a regular file: %v", err)
	}
	check("final-component link")
	if st, _ := os.Lstat(filepath.Join(parent, "merge_stats.json")); st == nil || !st.Mode().IsRegular() {
		t.Fatal("merge_stats.json should now be a regular file")
	}

	// B: session.stderr symlink → os.Create used to truncate the victim.
	corpus := t.TempDir()
	if err := os.MkdirAll(filepath.Join(corpus, ".hunt-run"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(corpus, ".hunt-run", "session.stderr")); err != nil {
		t.Fatal(err)
	}
	f, err := createFileBeneath(corpus, filepath.Join(corpus, ".hunt-run", "session.stderr"), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("#1 done")
	_ = f.Close()
	check("session.stderr link")

	// C: intermediate directory swapped for a symlink into the victim dir.
	corpus2 := t.TempDir()
	if err := os.Symlink(victimDir, filepath.Join(corpus2, ".hunt-run")); err != nil {
		t.Fatal(err)
	}
	if err := writeFileBeneath(corpus2, filepath.Join(corpus2, ".hunt-run", "authorized_keys"), []byte("pwn"), 0o600); err == nil {
		t.Fatal("write through a symlinked directory must fail")
	}
	if err := mkdirAllBeneath(corpus2, filepath.Join(corpus2, ".hunt-run", "crashes"), 0o755); err == nil {
		t.Fatal("mkdir through a symlinked directory must fail")
	}
	if _, err := os.Stat(filepath.Join(victimDir, "crashes")); !os.IsNotExist(err) {
		t.Fatal("mkdir escaped into the victim dir")
	}
	check("intermediate dir link")

	// D: path outside root is refused outright.
	if err := writeFileBeneath(corpus, victim, []byte("x"), 0o600); err == nil {
		t.Fatal("write outside root must be refused")
	}
	check("outside root")
}

// Session stats are written after the cage exits. The harness can leave
// session_stats.json, or .hunt-run itself, as a symlink. The host write and
// the later execs read must not follow either one.
func TestSessionStatsIgnoresPlantedSymlink(t *testing.T) {
	victimDir := t.TempDir()
	secret := filepath.Join(victimDir, "token")
	const secretBody = "TOKEN=keep\n\"execs\": 999\n"
	if err := os.WriteFile(secret, []byte(secretBody), 0o600); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		b, err := os.ReadFile(secret)
		if err != nil || string(b) != secretBody {
			t.Fatalf("victim changed: %q %v", b, err)
		}
	}

	corpus := t.TempDir()
	if err := os.MkdirAll(filepath.Join(corpus, ".hunt-run"), 0o755); err != nil {
		t.Fatal(err)
	}
	stats := filepath.Join(corpus, ".hunt-run", "session_stats.json")
	if err := os.Symlink(secret, stats); err != nil {
		t.Fatal(err)
	}
	if n := readLibFuzzerSessionExecs(corpus); n != 0 {
		t.Fatalf("execs read followed the symlink: %d", n)
	}
	log := "#10: cov: 1 ft: 1 corp: 1 exec/s: 1 oom/timeout/crash: 0/0/0 time: 1s job: 0 dft_time: 0\n"
	if err := writeLibFuzzerSessionStats(corpus, stats, "t", 180, 1, 2, log); err != nil {
		t.Fatal(err)
	}
	check()
	st, err := os.Lstat(stats)
	if err != nil || !st.Mode().IsRegular() {
		t.Fatalf("stats should be a regular file: %v", err)
	}
	if n := readLibFuzzerSessionExecs(corpus); n != 10 {
		t.Fatalf("execs=%d", n)
	}

	corpus2 := t.TempDir()
	if err := os.Symlink(victimDir, filepath.Join(corpus2, ".hunt-run")); err != nil {
		t.Fatal(err)
	}
	stats2 := filepath.Join(corpus2, ".hunt-run", "session_stats.json")
	if err := writeLibFuzzerSessionStats(corpus2, stats2, "t", 180, 0, 0, ""); err == nil {
		t.Fatal("write through symlinked .hunt-run must fail")
	}
	if _, err := os.Stat(filepath.Join(victimDir, "session_stats.json")); !os.IsNotExist(err) {
		t.Fatal("stats file escaped into the victim directory")
	}
	if n := readLibFuzzerSessionExecs(corpus2); n != 0 {
		t.Fatalf("dir symlink execs=%d", n)
	}
	check()
}

// The root's own path may legitimately contain a symlink (macOS /tmp, symlinked data
// disk). Containment checks must still accept children of such a root.
func TestCorpusPathConfinedAcceptsSymlinkedRoot(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "corpus-link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, "seed.bin"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !corpusPathConfined(link, filepath.Join(link, "seed.bin")) {
		t.Fatal("child of a symlinked root rejected — Hunt would see an empty corpus")
	}
	if n, _ := countCorpusFiles(link); n != 1 {
		t.Fatalf("countCorpusFiles via symlinked root = %d, want 1", n)
	}
}

func TestSessionLogFdIsReadable(t *testing.T) {
	corpus := t.TempDir()
	f, err := createFileBeneath(corpus, filepath.Join(corpus, "session.stderr"), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString("stat::number_of_executed_units: 7\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(f)
	if err != nil || string(b) != "stat::number_of_executed_units: 7\n" {
		t.Fatalf("session log read %q err=%v", b, err)
	}
}

func TestCorpusReadDoesNotBlockOnFifo(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "crash.bin")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := ReadRegularCorpusFileUnder(dir, fifo, 32)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a fifo was accepted as a corpus file")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("corpus read blocked on a fifo")
	}
	done = make(chan error, 1)
	go func() {
		done <- chtimeNoFollow(fifo, time.Now())
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a fifo timestamp was applied")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("chtime blocked on a fifo")
	}
}
