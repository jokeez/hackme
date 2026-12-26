package hunt

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCorpusStarvedOneByteFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "junk"), []byte{0xf1}, 0o600); err != nil {
		t.Fatal(err)
	}
	if !corpusStarved(dir) {
		t.Fatal("one 1-byte input must count as starved")
	}
	if err := os.WriteFile(filepath.Join(dir, "seed"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if corpusStarved(dir) {
		t.Fatal("a real seed must clear the starved state")
	}
}

func TestRecoverStarvedCorpusAdoptsRawMergeBackup(t *testing.T) {
	parent := t.TempDir()
	corpus := filepath.Join(parent, "corpus")
	if err := os.MkdirAll(corpus, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corpus, "junk"), []byte{0xf1}, 0o600); err != nil {
		t.Fatal(err)
	}
	raw := filepath.Join(parent, "corpus.raw-merge.1.1")
	if err := os.MkdirAll(raw, 0o755); err != nil {
		t.Fatal(err)
	}
	for i, body := range [][]byte{[]byte(`{"a":1}`), []byte(`[1,2]`), []byte(`null`)} {
		if err := os.WriteFile(filepath.Join(raw, "s"+string(rune('a'+i))), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-2 * staleRawMergeAge)
	if err := os.Chtimes(raw, old, old); err != nil {
		t.Fatal(err)
	}
	recoverStarvedCorpus(parent, "cjson", corpus)
	if corpusStarved(corpus) {
		t.Fatal("backup inputs were not restored")
	}
	n, _ := countCorpusFiles(corpus)
	if n < 3 {
		t.Fatalf("corpus files=%d, want the backup seeds", n)
	}
}

func TestRecoverStarvedCorpusLeavesHealthyCorpus(t *testing.T) {
	parent := t.TempDir()
	corpus := filepath.Join(parent, "corpus")
	if err := os.MkdirAll(corpus, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corpus, "seed"), []byte(`{"ok":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	raw := filepath.Join(parent, "corpus.raw-merge.2.2")
	if err := os.MkdirAll(raw, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(raw, "extra"), []byte(`{"extra":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * staleRawMergeAge)
	if err := os.Chtimes(raw, old, old); err != nil {
		t.Fatal(err)
	}
	recoverStarvedCorpus(parent, "cjson", corpus)
	if _, err := os.Stat(filepath.Join(corpus, "extra")); err == nil {
		t.Fatal("healthy corpus must not pull a stale backup")
	}
}
