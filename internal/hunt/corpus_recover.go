package hunt

import (
	"os"
	"path/filepath"
	"strings"
)

// corpusStarved reports a persistent corpus that cannot guide coverage.
// A collapsed merge left many catalog corpora as one 1-byte file. That file
// counts as non-empty, so the session never reseeds and never looks at the
// corpus.raw-merge.* backup sitting beside it.
func corpusStarved(corpusDir string) bool {
	ents, err := os.ReadDir(corpusDir)
	if err != nil {
		return true
	}
	files := 0
	useful := 0
	for _, e := range ents {
		if e.IsDir() || e.Name() == "" || e.Name()[0] == '.' {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
			continue
		}
		files++
		if info.Size() > 1 {
			useful++
		}
	}
	if files == 0 || useful == 0 {
		return true
	}
	return false
}

// recoverStarvedCorpus puts a usable corpus back before a libFuzzer wall.
// Stale raw-merge backups are folded in first, then repository seeds fill
// whatever is still missing. A healthy corpus is left untouched.
func recoverStarvedCorpus(repoRoot, targetID, corpusDir string) {
	if strings.TrimSpace(corpusDir) == "" || !corpusStarved(corpusDir) {
		return
	}
	parent := filepath.Dir(corpusDir)
	_ = AdoptStaleRawMergeDirs(parent, corpusDir, staleRawMergeAge)
	if corpusStarved(corpusDir) {
		_ = seedPersistentCorpus(repoRoot, targetID, corpusDir)
	}
}

// RecoverStarvedPersistentCorpus restores one catalog corpus before a Hunt wall.
func RecoverStarvedPersistentCorpus(repoRoot, targetID string) {
	recoverStarvedCorpus(repoRoot, targetID, PersistentLibFuzzerCorpusDir(repoRoot, targetID))
}
