package hunt

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"hackme/internal/fuzzengine"
	"hackme/internal/pathsafe"
)

const (
	libFuzzerSeedMaxBytes = 65536
	defaultLibFuzzerSeeds = 512
	// rankedLibFuzzerSeedCap matches the claim wire item budget (96). A smaller
	// cap dropped freshly exported coverage units before first-fit trim ran.
	rankedLibFuzzerSeedCap = 96
	// sharedSeedFileCap is how many units one catalog target remembers on disk.
	// A claim still ships only rankedLibFuzzerSeedCap, but a later shard can
	// take an older slice instead of everyone mutating the same newest 96.
	sharedSeedFileCap = 384
	// sharedSeedByteCap stops one catalog target from filling the disk.
	// 384 typical seeds fit; a multi-megabyte unit still yields to eviction.
	sharedSeedByteCap = 8 << 20
)

// LibFuzzerSeedDir is the on-disk import path for libFuzzer corpus files per catalog target.
func LibFuzzerSeedDir(repoRoot, targetID string) string {
	if repoRoot == "" {
		repoRoot = RepoRoot()
	}
	return filepath.Join(repoRoot, ".cache", "hunt-lf-seeds", catalogTargetSegment(targetID))
}

// loadableSeedName is the set of directory entries LoadLibFuzzerSeedFiles will
// read. The generation fingerprint must count the same names, or a file the
// loader skips would move the stamp without ever entering a campaign.
func loadableSeedName(name string) bool {
	if name == "" || name == "." || name == ".." || strings.Contains(name, string(filepath.Separator)) {
		return false
	}
	low := strings.ToLower(name)
	if strings.HasPrefix(low, ".") || strings.HasPrefix(low, "crash-") || low == "readme" {
		return false
	}
	return true
}

// SharedSeedGeneration is a cheap fingerprint of the catalog seed cache.
// It stats regular files only (no content read, no symlink follow). A new or
// removed seed changes it; a planted symlink does not.
func SharedSeedGeneration(repoRoot, targetID string) (string, error) {
	dir := LibFuzzerSeedDir(repoRoot, targetID)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return "0:0:0:0", nil
		}
		return "", err
	}
	var n int
	var total int64
	var maxMod, sumMod int64
	for _, ent := range entries {
		name := ent.Name()
		if !loadableSeedName(name) {
			continue
		}
		st, lerr := os.Lstat(filepath.Join(dir, name))
		if lerr != nil || !st.Mode().IsRegular() {
			continue
		}
		sz := st.Size()
		if sz <= 0 || sz > libFuzzerSeedMaxBytes {
			continue
		}
		n++
		total += sz
		mt := st.ModTime().UnixNano()
		sumMod += mt
		if mt > maxMod {
			maxMod = mt
		}
	}
	return fmt.Sprintf("%d:%d:%d:%d", n, total, maxMod, sumMod), nil
}

// SampleLibFuzzerSeedWindow reads one claim-sized slice of the shared cache.
// The newest third is on every claim. The rest rotates by shift, so two shards
// do not spend the wall mutating the same older units. Files past the wire
// budget stay on disk. A symlink is not a seed and is not followed.
func SampleLibFuzzerSeedWindow(repoRoot, targetID string, shift uint64, limit int) ([][]byte, error) {
	if limit <= 0 {
		limit = rankedLibFuzzerSeedCap
	}
	dir := LibFuzzerSeedDir(repoRoot, targetID)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	root := strings.TrimSpace(repoRoot)
	if root == "" {
		root = RepoRoot()
	}
	type seedName struct {
		name string
		mod  int64
		ord  int
	}
	hits := make([]seedName, 0, len(entries))
	for _, ent := range entries {
		name := ent.Name()
		if !loadableSeedName(name) {
			continue
		}
		abs, jerr := SafeJoinUnder(dir, name)
		if jerr != nil {
			continue
		}
		st, ok := isRegularCorpusFileUnder(root, abs)
		if !ok || st.Size() <= 0 || st.Size() > libFuzzerSeedMaxBytes {
			continue
		}
		hits = append(hits, seedName{name: name, mod: st.ModTime().UnixNano(), ord: len(hits)})
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].mod == hits[j].mod {
			return hits[i].ord < hits[j].ord
		}
		return hits[i].mod > hits[j].mod
	})
	if len(hits) > sharedSeedFileCap {
		hits = hits[:sharedSeedFileCap]
	}
	pinN := limit / 3
	if pinN < 1 {
		pinN = 1
	}
	if pinN > len(hits) {
		pinN = len(hits)
	}
	selected := append([]seedName(nil), hits[:pinN]...)
	if len(hits) > limit {
		rest := hits[pinN:]
		need := limit - pinN
		if need > len(rest) {
			need = len(rest)
		}
		start := 0
		if len(rest) > 0 && need > 0 {
			start = int((shift * uint64(need)) % uint64(len(rest)))
		}
		for i := 0; i < need; i++ {
			selected = append(selected, rest[(start+i)%len(rest)])
		}
	} else if pinN < len(hits) {
		selected = append(selected, hits[pinN:]...)
	}
	out := make([][]byte, 0, len(selected))
	seen := map[string]struct{}{}
	for _, h := range selected {
		abs, jerr := SafeJoinUnder(dir, h.name)
		if jerr != nil {
			continue
		}
		b, rerr := ReadRegularCorpusFileUnder(root, abs, libFuzzerSeedMaxBytes)
		if rerr != nil || len(b) == 0 || genericBootSeed(b) {
			continue
		}
		sum := sha256.Sum256(b)
		key := hex.EncodeToString(sum[:])
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, b)
	}
	return out, nil
}

// LoadLibFuzzerSeedFiles reads seed inputs from a libFuzzer corpus directory.
func LoadLibFuzzerSeedFiles(dir string, maxSeeds int) ([][]byte, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, nil
	}
	if maxSeeds <= 0 {
		maxSeeds = defaultLibFuzzerSeeds
	}
	root := RepoRoot()
	if root == "" {
		root = filepath.Dir(dir)
	}
	entries, err := SafeReadDirUnder(root, dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		// Missing seed cache is normal on fresh Orders installs — not an error.
		if checkDir, ok := pathsafe.Allow(dir); ok && pathsafe.AbsRE.MatchString(checkDir) {
			if _, stErr := fsStat(checkDir); stErr != nil && os.IsNotExist(stErr) {
				return nil, nil
			}
		}
		// Fall back: allowlisted absolute dir outside repo root (tests/tmp).
		safeDir, aerr := allowlistedAbs(dir)
		if aerr != nil {
			return nil, err
		}
		entries, err = fsReadDir(safeDir)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, nil
			}
			return nil, err
		}
		dir = safeDir
		root = filepath.Dir(safeDir)
	}
	type seedHit struct {
		b   []byte
		mod int64
		ord int
	}
	hits := make([]seedHit, 0, len(entries))
	seen := map[string]struct{}{}
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		if !loadableSeedName(name) {
			continue
		}
		abs, jerr := SafeJoinUnder(dir, name)
		if jerr != nil {
			continue
		}
		// Lstat, then O_NOFOLLOW. SafeStatUnder uses Stat and would ship the
		// target of a planted symlink as the next campaign's seed.
		st, ok := isRegularCorpusFileUnder(root, abs)
		if !ok || st.Size() <= 0 || st.Size() > libFuzzerSeedMaxBytes {
			continue
		}
		b, rerr := ReadRegularCorpusFileUnder(root, abs, libFuzzerSeedMaxBytes)
		if rerr != nil || len(b) == 0 {
			continue
		}
		// Full-content identity. A 32-byte prefix used to collapse a just-exported
		// mutant into an older unit, so the newest-first cap never saw it.
		sum := sha256.Sum256(b)
		key := hex.EncodeToString(sum[:])
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		hits = append(hits, seedHit{b: b, mod: st.ModTime().UnixNano(), ord: len(hits)})
	}
	// Directory order is not age. When the cache is over the load cap, keeping
	// the first readdir entries dropped a unit that was just exported.
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].mod == hits[j].mod {
			return hits[i].ord < hits[j].ord
		}
		return hits[i].mod > hits[j].mod
	})
	if len(hits) > maxSeeds {
		hits = hits[:maxSeeds]
	}
	out := make([][]byte, 0, len(hits))
	for _, h := range hits {
		out = append(out, h.b)
	}
	return out, nil
}

// MergeLibFuzzerSeedCorpus imports cached libFuzzer seeds into campaign config seed_byte_corpus.
// Seeds are rarity-ranked and capped (not dump-all) so Hunt shards start with a lean L2 set.
// Returns the number of newly merged seeds.
func MergeLibFuzzerSeedCorpus(cfg map[string]any, repoRoot, targetID string) (int, error) {
	if cfg == nil || strings.TrimSpace(targetID) == "" {
		return 0, nil
	}
	seeds, err := LoadLibFuzzerSeedFiles(LibFuzzerSeedDir(repoRoot, targetID), defaultLibFuzzerSeeds)
	if err != nil {
		return 0, err
	}
	if len(seeds) == 0 {
		return 0, nil
	}
	seeds = RankLibFuzzerSeeds(seeds, rankedLibFuzzerSeedCap)
	merged := mergeSeedByteCorpus(cfg, seeds)
	if merged > 0 {
		// Local/node imports opt into guided defaults. Pool campaigns that are
		// already guided must not flip mutator flags here — claim snapshots
		// power/havoc for worker parity with async replay.
		if !HuntCorpusGuided(cfg) && !fuzzengine.GuidedSchedulingEnabled(cfg) {
			ApplyLocalCorpusGuidedDefaults(cfg)
		}
	}
	return merged, nil
}

// RankLibFuzzerSeeds orders LF corpus by structural rarity / compactness and keeps at most cap.
func RankLibFuzzerSeeds(seeds [][]byte, capN int) [][]byte {
	return rankLibFuzzerSeeds(seeds, capN, 0)
}

// rankLibFuzzerSeeds is RankLibFuzzerSeeds with an optional size split.
// heavyAt > 0 moves non-pinned units larger than that behind smaller ones
// before the cap is applied. Zero keeps the historical order. The newest
// third is pinned first in either case: LoadLibFuzzerSeedFiles is newest-first,
// and compactness alone used to keep a short boot seed over a unit just written.
func rankLibFuzzerSeeds(seeds [][]byte, capN int, heavyAt int) [][]byte {
	if len(seeds) == 0 {
		return nil
	}
	if capN <= 0 {
		capN = rankedLibFuzzerSeedCap
	}
	pool := make([]fuzzengine.PoolCorpusSeed, 0, len(seeds))
	for _, b := range seeds {
		if len(b) == 0 {
			continue
		}
		edge, path := fuzzengine.CoverageBucketsStructural(b)
		pool = append(pool, fuzzengine.PoolCorpusSeed{
			InputBytes: append([]byte(nil), b...),
			Energy:     2,
			Edge:       edge,
			Path:       path,
		})
	}
	if len(pool) == 0 {
		return nil
	}
	rarity := fuzzengine.BuildEdgeHitCounts(pool)
	order := fuzzengine.RankCorpusForCull(pool, rarity)
	// LoadLibFuzzerSeedFiles returns newest-first. Pin that prefix so a unit
	// just written to the cache is not discarded for a shorter boot seed.
	// Energy is neutral on this path; compactness alone used to keep "{}".
	pinN := capN / 3
	if pinN < 1 {
		pinN = 1
	}
	pinned := make([]int, 0, pinN)
	pinnedSet := map[int]struct{}{}
	for i := range pool {
		if len(pinned) >= pinN {
			break
		}
		if genericBootSeed(pool[i].InputBytes) {
			continue
		}
		pinned = append(pinned, i)
		pinnedSet[i] = struct{}{}
	}
	var ranked, boots []int
	for _, i := range order {
		if _, ok := pinnedSet[i]; ok {
			continue
		}
		if genericBootSeed(pool[i].InputBytes) {
			boots = append(boots, i)
			continue
		}
		ranked = append(ranked, i)
	}
	if heavyAt > 0 {
		ranked = demoteHeavyFill(pool, ranked, heavyAt)
	}
	merged := make([]int, 0, len(pinned)+len(ranked)+len(boots))
	merged = append(merged, pinned...)
	merged = append(merged, ranked...)
	merged = append(merged, boots...)
	if len(merged) > capN {
		merged = merged[:capN]
	}
	out := make([][]byte, 0, len(merged))
	for _, i := range merged {
		out = append(out, pool[i].InputBytes)
	}
	return out
}

// demoteHeavyFill keeps structural order inside each size group and puts
// units above heavyAt after the smaller ones. Published small units are
// remembered, so a heavy unit is first in line on a later tick instead of
// being dropped. The pinned prefix is not in ranked.
func demoteHeavyFill(pool []fuzzengine.PoolCorpusSeed, ranked []int, heavyAt int) []int {
	if heavyAt <= 0 || len(ranked) < 2 {
		return ranked
	}
	light := make([]int, 0, len(ranked))
	heavy := make([]int, 0)
	for _, i := range ranked {
		if len(pool[i].InputBytes) > heavyAt {
			heavy = append(heavy, i)
		} else {
			light = append(light, i)
		}
	}
	if len(light) == 0 || len(heavy) == 0 {
		return ranked
	}
	out := make([]int, 0, len(ranked))
	out = append(out, light...)
	out = append(out, heavy...)
	return out
}

func genericBootSeed(b []byte) bool {
	switch string(b) {
	case "{}", "[]", "null":
		return true
	}
	return len(b) == 1 && (b[0] == 0x00 || b[0] == 0x80)
}

// ApplyLocalCorpusGuidedDefaults enables L2-style scheduling for node-local Hunt runs.
func ApplyLocalCorpusGuidedDefaults(cfg map[string]any) {
	if cfg == nil {
		return
	}
	cfg["hunt_corpus_guided"] = true
	cfg["guided_scheduling"] = true
	cfg["coverage_guided"] = true
	if _, ok := cfg["corpus_persist"]; !ok {
		cfg["corpus_persist"] = true
	}
	fuzzengine.EnableDeepHavocV28(cfg)
}

// ApplyHuntPowerScheduling tunes pool/local mutation depth for Hunt packages.
func ApplyHuntPowerScheduling(cfg map[string]any, pkgKey string) {
	if cfg == nil {
		return
	}
	pkgKey = strings.TrimSpace(strings.ToLower(pkgKey))
	minCap := 0
	switch pkgKey {
	case "hunt_standard", "standard":
		minCap = 16
		// v2.10 burst on top of the v2.8 stack ApplyPoolGuidedDefaults already sets.
		// Unset flag only — in-flight campaigns that pinned havoc_deep_v210 stay put.
		fuzzengine.EnableDeepHavocV210(cfg)
	case "hunt_heavy", "heavy":
		// Heavy opts into higher power_mut_cap/stack unless explicitly disabled.
		minCap = 18
		if v, ok := cfg["hunt_heavy_power_boost"]; ok {
			switch t := v.(type) {
			case bool:
				if !t {
					minCap = 14
				}
			case string:
				s := strings.TrimSpace(strings.ToLower(t))
				if s == "0" || s == "false" || s == "off" || s == "no" {
					minCap = 14
				}
			}
		}
		fuzzengine.EnableDeepHavocV210(cfg)
	case "hunt_lite", "lite":
		minCap = 10
	}
	if minCap > 0 {
		cur := int(cfgInt(cfg, "power_mut_cap"))
		if cur < minCap {
			cfg["power_mut_cap"] = minCap
		}
	}
}

func mergeSeedByteCorpus(cfg map[string]any, seeds [][]byte) int {
	existing := fuzzengine.ParseByteCorpus(cfg)
	seen := map[string]struct{}{}
	// No summed cap: len(a)+len(b) can overflow int and poison make (CodeQL).
	raw := make([]any, 0)
	for _, b := range existing {
		key := hex.EncodeToString(b)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		raw = append(raw, hex.EncodeToString(b))
	}
	added := 0
	for _, b := range seeds {
		key := hex.EncodeToString(b)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		raw = append(raw, key)
		added++
	}
	if added == 0 && len(raw) == len(existing) {
		return 0
	}
	cfg["seed_byte_corpus"] = raw
	return added
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// LibFuzzerSeedWrite is one export into the shared cache. Duplicate is a unit
// whose bytes were already a regular file. Capped is what the disk budget
// refused. Rejected is empty or over the per-file limit.
type LibFuzzerSeedWrite struct {
	Written   int
	Duplicate int
	Capped    int
	Rejected  int
}

// ExportLibFuzzerSeeds writes seed files into the libFuzzer import cache for a target.
// Content-addressed names — merges without wiping AFL/MSAN artifacts already in the cache.
// Names are a single hex segment under the catalog id directory. A planted symlink
// (file or directory) is not followed: os.WriteFile would write the untrusted unit
// outside the cache.
func ExportLibFuzzerSeeds(repoRoot, targetID string, seeds [][]byte) (int, error) {
	w, err := AccountLibFuzzerSeeds(repoRoot, targetID, seeds)
	return w.Written, err
}

// AccountLibFuzzerSeeds is ExportLibFuzzerSeeds plus how many units were already
// in the cache and how many the disk budget left behind.
func AccountLibFuzzerSeeds(repoRoot, targetID string, seeds [][]byte) (LibFuzzerSeedWrite, error) {
	return accountLibFuzzerSeeds(repoRoot, targetID, seeds, true)
}

// AccountLibFuzzerSeedsNoEvict writes only while the shared cache has room.
// Catalog publish is unproven, so a full cache must not drop older units to
// make space for a lease holder's bytes.
func AccountLibFuzzerSeedsNoEvict(repoRoot, targetID string, seeds [][]byte) (LibFuzzerSeedWrite, error) {
	return accountLibFuzzerSeeds(repoRoot, targetID, seeds, false)
}

func accountLibFuzzerSeeds(repoRoot, targetID string, seeds [][]byte, evict bool) (LibFuzzerSeedWrite, error) {
	var out LibFuzzerSeedWrite
	dir := LibFuzzerSeedDir(repoRoot, targetID)
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return out, err
	}
	if err := mkdirAllBeneath(parent, dir, 0o755); err != nil {
		return out, err
	}
	have, err := listSharedSeedFiles(dir)
	if err != nil {
		return out, err
	}
	for i, b := range seeds {
		if len(b) == 0 || len(b) > libFuzzerSeedMaxBytes {
			out.Rejected++
			continue
		}
		h := sha256.Sum256(b)
		name := fmt.Sprintf("lf-%s.bin", hex.EncodeToString(h[:16]))
		path := filepath.Join(dir, name)
		if st, err := os.Lstat(path); err == nil && st.Mode().IsRegular() {
			out.Duplicate++
			continue
		}
		if evict {
			have, err = evictSharedSeeds(dir, have, len(b))
			if err != nil {
				return out, err
			}
		}
		if sharedSeedFull(have, len(b)) {
			out.Capped += len(seeds) - i
			break
		}
		if err := writeFileBeneath(dir, path, b, 0o600); err != nil {
			return out, err
		}
		have = append(have, sharedSeedFile{name: name, size: len(b), mod: time.Now().UnixNano()})
		out.Written++
	}
	return out, nil
}

type sharedSeedFile struct {
	name string
	size int
	mod  int64
}

func sharedSeedName(name string) bool {
	const prefix, suffix = "lf-", ".bin"
	if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) {
		return false
	}
	hexPart := strings.TrimSuffix(strings.TrimPrefix(name, prefix), suffix)
	if len(hexPart) != 32 {
		return false
	}
	for _, r := range hexPart {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'f':
		default:
			return false
		}
	}
	return true
}

func listSharedSeedFiles(dir string) ([]sharedSeedFile, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	out := make([]sharedSeedFile, 0, len(entries))
	for _, ent := range entries {
		if !sharedSeedName(ent.Name()) {
			continue
		}
		st, lerr := os.Lstat(filepath.Join(dir, ent.Name()))
		if lerr != nil || !st.Mode().IsRegular() {
			continue
		}
		out = append(out, sharedSeedFile{name: ent.Name(), size: int(st.Size()), mod: st.ModTime().UnixNano()})
	}
	return out, nil
}

func sharedSeedFull(have []sharedSeedFile, next int) bool {
	if len(have) >= sharedSeedFileCap {
		return true
	}
	used := 0
	for _, f := range have {
		used += f.size
	}
	return used > 0 && used+next > sharedSeedByteCap
}

// evictSharedSeeds drops the oldest content-addressed seeds until next fits.
// Names that are not lf-<32 hex>.bin stay, including a planted symlink.
func evictSharedSeeds(dir string, have []sharedSeedFile, next int) ([]sharedSeedFile, error) {
	for sharedSeedFull(have, next) && len(have) > 0 {
		old := 0
		for i := 1; i < len(have); i++ {
			if have[i].mod < have[old].mod {
				old = i
			}
		}
		path := filepath.Join(dir, have[old].name)
		if err := removeRegularBeneath(dir, path); err != nil {
			return have, err
		}
		have = append(have[:old], have[old+1:]...)
	}
	return have, nil
}
