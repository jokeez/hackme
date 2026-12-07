package hunt

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRepoSeedFilesSmallestFirst(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "tasks", "sources", "fuzz", "seeds", "unit-target")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name string, b []byte) {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("big.txt", []byte("aaaaaaaaaa"))
	write("small.txt", []byte("ab"))
	write("mid.txt", []byte("abcde"))
	write("README.md", []byte("documentation, not a seed"))
	write("empty.txt", nil)

	got := RepoSeedFiles(root, "unit-target")
	if len(got) != 3 {
		t.Fatalf("got %d seeds, want 3 (README and empty excluded): %q", len(got), got)
	}
	if len(got[0]) > len(got[1]) || len(got[1]) > len(got[2]) {
		t.Fatalf("seeds not smallest-first: %d %d %d", len(got[0]), len(got[1]), len(got[2]))
	}
}

func TestSharedCacheDoesNotDropRepoSeeds(t *testing.T) {
	root := t.TempDir()
	const target = "wren-unit"
	repo := filepath.Join(root, "tasks", "sources", "fuzz", "seeds", target)
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "start.js"), []byte("var x = 1;"), 0o600); err != nil {
		t.Fatal(err)
	}
	shared := LibFuzzerSeedDir(root, target)
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shared, "fleet.bin"), []byte("fleet-found-this"), 0o600); err != nil {
		t.Fatal(err)
	}
	corpus := filepath.Join(root, "corpus")
	if err := os.MkdirAll(corpus, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := seedPersistentCorpus(root, target, corpus); err != nil {
		t.Fatal(err)
	}
	fleet, err := os.ReadFile(filepath.Join(corpus, "fleet.bin"))
	if err != nil || string(fleet) != "fleet-found-this" {
		t.Fatalf("fleet unit missing: %q %v", fleet, err)
	}
	foundRepo := false
	ents, err := os.ReadDir(corpus)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		b, rerr := os.ReadFile(filepath.Join(corpus, e.Name()))
		if rerr == nil && string(b) == "var x = 1;" {
			foundRepo = true
		}
	}
	if !foundRepo {
		t.Fatal("repository seed was dropped because the shared cache already had a unit")
	}
}

func TestRepoSeedFilesMissingDirIsNotAnError(t *testing.T) {
	if got := RepoSeedFiles(t.TempDir(), "no-such-target"); got != nil {
		t.Fatalf("expected nil for a missing directory, got %q", got)
	}
}

func TestRepoSeedFilesCaps(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "tasks", "sources", "fuzz", "seeds", "many")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxRepoSeedFiles+20; i++ {
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(seedFileName(i))+".s"), []byte{byte(i), byte(i)}, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	oversize := make([]byte, maxRepoSeedBytes+1)
	if err := os.WriteFile(filepath.Join(dir, "oversize.bin"), oversize, 0o600); err != nil {
		t.Fatal(err)
	}
	got := RepoSeedFiles(root, "many")
	if len(got) > maxRepoSeedFiles {
		t.Fatalf("got %d seeds, over the cap of %d", len(got), maxRepoSeedFiles)
	}
	for _, b := range got {
		if len(b) > maxRepoSeedBytes {
			t.Fatalf("a seed of %d bytes exceeded the %d cap", len(b), maxRepoSeedBytes)
		}
	}
}

// The real catalog seeds load, parse-clean is covered by the build measurement, but the
// loader must at least read what is committed without tripping a cap or the path guard.
func TestCommittedSeedsLoad(t *testing.T) {
	root := RepoRoot()
	for _, id := range []string{"wren", "tomlc99", "libyaml", "gpslib", "hiredis"} {
		seeds := RepoSeedFiles(root, id)
		if len(seeds) == 0 {
			t.Errorf("%s: no seeds loaded", id)
			continue
		}
		for i, b := range seeds {
			if len(b) == 0 || len(b) > maxRepoSeedBytes {
				t.Errorf("%s seed %d: %d bytes", id, i, len(b))
			}
		}
	}
}
