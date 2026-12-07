package hunt

// Cold-start seed corpora held in the repository, one directory per catalog target.
//
// Why this exists: a target with no accumulated corpus used to begin from "{}" and a
// single zero byte. For the many JSON parsers in the catalog that is a weak but honest
// start; for a scripting-language VM, an XML parser or an NMEA decoder it is two syntax
// errors, and the fleet has to mutate its way to the first valid input before coverage
// can begin. Measured on wren (2026-12-07): 35 hand-written snippets reached 935 union
// edges where 400 inputs the fleet had produced reached 836. The seeds are cheap, they
// live in git, and they are the difference between a campaign that starts working in
// its first shard and one that spends thousands bootstrapping.
//
// Seeds are repository content, so they are trusted in origin — but they are still
// read with the same caps and the same path discipline as any other corpus file, so a
// mistake in a seed directory cannot become a path escape or a memory problem.

import (
	"os"
	"path/filepath"
	"sort"
)

const (
	// maxRepoSeedBytes mirrors the per-input cap the engines already enforce.
	maxRepoSeedBytes = 64 << 10
	// maxRepoSeedFiles keeps a generous directory from crowding out the shared corpus
	// that later shards pull in.
	maxRepoSeedFiles = 64
)

// RepoSeedCorpusDir is where a target's cold-start seeds live. It returns a path
// whether or not the directory exists.
func RepoSeedCorpusDir(repoRoot, targetID string) string {
	if repoRoot == "" {
		repoRoot = RepoRoot()
	}
	return filepath.Join(repoRoot, "tasks", "sources", "fuzz", "seeds", catalogTargetSegment(targetID))
}

// RepoSeedFiles reads a target's cold-start seeds, smallest first so a short valid
// input is tried before a long one. A missing directory is not an error: most targets
// do not have seeds yet, and the caller falls back to its generic starters.
func RepoSeedFiles(repoRoot, targetID string) [][]byte {
	dir := RepoSeedCorpusDir(repoRoot, targetID)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	type seed struct {
		name string
		data []byte
	}
	seeds := make([]seed, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || len(seeds) >= maxRepoSeedFiles {
			continue
		}
		// README files document a seed directory; they are not inputs.
		if e.Name() == "README.md" {
			continue
		}
		b, err := ReadRegularCorpusFileUnder(dir, filepath.Join(dir, e.Name()), maxRepoSeedBytes)
		if err != nil || len(b) == 0 {
			continue
		}
		seeds = append(seeds, seed{name: e.Name(), data: b})
	}
	sort.Slice(seeds, func(i, j int) bool {
		if len(seeds[i].data) != len(seeds[j].data) {
			return len(seeds[i].data) < len(seeds[j].data)
		}
		return seeds[i].name < seeds[j].name
	})
	out := make([][]byte, 0, len(seeds))
	for _, s := range seeds {
		out = append(out, s.data)
	}
	return out
}

// writeRepoSeedsInto copies a target's cold-start seeds into an engine's input
// directory and reports how many landed. The names are generated here rather than
// copied, so a seed file name can never steer where the bytes are written.
func writeRepoSeedsInto(root, dstDir, repoRoot, targetID string) int {
	seeds := RepoSeedFiles(repoRoot, targetID)
	n := 0
	for i, b := range seeds {
		name := filepath.Join(dstDir, seedFileName(i))
		if err := writeFileBeneath(root, name, b, 0o600); err == nil {
			n++
		}
	}
	return n
}

func seedFileName(i int) string {
	const digits = "0123456789"
	return "repo-seed-" + string([]byte{digits[(i/10)%10], digits[i%10]}) + ".bin"
}
