package hunt

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// LibFuzzerPublishTickItems is one mid-wall share. The claim wire still
	// accepts 96, and the on-disk cache holds 384. A tick stays smaller so one
	// shard cannot empty its corpus into the shared cache in a single post.
	LibFuzzerPublishTickItems = 32
	// LibFuzzerPublishTickBytes matches the claim wire byte cap. Together with
	// the item cap, one tick cannot carry the whole live directory.
	LibFuzzerPublishTickBytes = 256 << 10
	// publishFillHeavyBytes is one eighth of the tick. A non-pinned unit
	// above this yields to a smaller input, so one structurally unique blob
	// cannot fill the item cap. The newest third is pinned before the split.
	publishFillHeavyBytes = LibFuzzerPublishTickBytes / 8
)

type fileStamp struct {
	size int64
	mod  int64
}

// publishCursor is what this wall has already shared, plus the corpus that
// was on disk when the wall started. Names are stamps so an in-place rewrite
// is published once; hashes catch a peer unit that landed under a new name.
type publishCursor struct {
	mu     sync.Mutex
	files  map[string]fileStamp
	hashes map[string]struct{}
}

func newPublishCursor() *publishCursor {
	return &publishCursor{
		files:  map[string]fileStamp{},
		hashes: map[string]struct{}{},
	}
}

func (c *publishCursor) absorbNames(dir string) {
	if c == nil {
		return
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, ent := range ents {
		name := ent.Name()
		if !loadableSeedName(name) {
			continue
		}
		st, ok := isRegularCorpusFileUnder(dir, filepath.Join(dir, name))
		if !ok {
			continue
		}
		c.files[name] = fileStamp{size: st.Size(), mod: st.ModTime().UnixNano()}
	}
}

func (c *publishCursor) rememberBytes(units [][]byte) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, b := range units {
		if len(b) == 0 {
			continue
		}
		sum := sha256.Sum256(b)
		c.hashes[hex.EncodeToString(sum[:])] = struct{}{}
	}
}

func (c *publishCursor) rememberFiles(names []string, stamps []fileStamp) {
	if c == nil || len(names) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, name := range names {
		if name == "" || i >= len(stamps) {
			continue
		}
		c.files[name] = stamps[i]
	}
}

func (c *publishCursor) snapshot() (map[string]fileStamp, map[string]struct{}) {
	if c == nil {
		return nil, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	files := make(map[string]fileStamp, len(c.files))
	for k, v := range c.files {
		files[k] = v
	}
	hashes := make(map[string]struct{}, len(c.hashes))
	for k := range c.hashes {
		hashes[k] = struct{}{}
	}
	return files, hashes
}

type publishHit struct {
	name  string
	stamp fileStamp
	body  []byte
	sum   string
	skip  bool
}

// PublishTickStats is one mid-wall share, counted before the post. Posted is
// what can go on the wire. AlreadyShared and BatchDup are bytes this wall or
// this tick has already seen. RareFill is the part of Posted that was not in
// the newest third. LeftByCap is what the item or byte cap stopped.
type PublishTickStats struct {
	Unchanged     int
	Boot          int
	AlreadyShared int
	BatchDup      int
	Posted        int
	RareFill      int
	LeftByCap     int
}

// CollectLibFuzzerPublishUnits reads corpus units this wall has not shared yet.
// Crash artifacts, boot starters, symlinks, and anything that is not a regular
// file are left out. skipHashes are contents already shared or already on disk
// when the wall started. A tick pins its newest third, then fills by structural
// rarity and compactness, with units above an eighth of the tick behind
// smaller ones. It stops at the item and byte caps.
func CollectLibFuzzerPublishUnits(corpusDir string, skipHashes map[string]struct{}, maxItems, maxBytes int) [][]byte {
	units, _, _, _ := scanLibFuzzerPublish(corpusDir, nil, skipHashes, maxItems, maxBytes)
	return units
}

func scanLibFuzzerPublish(corpusDir string, skipNames map[string]fileStamp, skipHashes map[string]struct{}, maxItems, maxBytes int) (units [][]byte, names []string, stamps []fileStamp, stats PublishTickStats) {
	corpusDir = filepath.Clean(corpusDir)
	if corpusDir == "" || corpusDir == "." {
		return nil, nil, nil, stats
	}
	if maxItems <= 0 {
		maxItems = LibFuzzerPublishTickItems
	}
	if maxBytes <= 0 {
		maxBytes = LibFuzzerPublishTickBytes
	}
	ents, err := os.ReadDir(corpusDir)
	if err != nil {
		return nil, nil, nil, stats
	}
	hits := make([]publishHit, 0, len(ents))
	for _, ent := range ents {
		name := ent.Name()
		if !loadableSeedName(name) {
			continue
		}
		path := filepath.Join(corpusDir, name)
		st, ok := isRegularCorpusFileUnder(corpusDir, path)
		if !ok || st.Size() <= 0 || st.Size() > libFuzzerSeedMaxBytes {
			continue
		}
		stamp := fileStamp{size: st.Size(), mod: st.ModTime().UnixNano()}
		if prev, seen := skipNames[name]; seen && prev == stamp {
			stats.Unchanged++
			continue
		}
		b, rerr := ReadRegularCorpusFileUnder(corpusDir, path, libFuzzerSeedMaxBytes)
		if rerr != nil || len(b) == 0 {
			continue
		}
		sum := sha256.Sum256(b)
		key := hex.EncodeToString(sum[:])
		hit := publishHit{name: name, stamp: stamp, sum: key}
		if genericBootSeed(b) {
			hit.skip = true
			stats.Boot++
		} else if _, dup := skipHashes[key]; dup {
			hit.skip = true
			stats.AlreadyShared++
		} else {
			hit.body = append([]byte(nil), b...)
		}
		hits = append(hits, hit)
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].stamp.mod == hits[j].stamp.mod {
			return hits[i].name < hits[j].name
		}
		return hits[i].stamp.mod > hits[j].stamp.mod
	})
	// Boots and bytes already shared are not candidates. Remember them so the
	// next tick does not read them again. Ranking sees only units that could
	// actually be posted.
	candidates := make([]publishHit, 0, len(hits))
	for _, hit := range hits {
		if hit.skip {
			names = append(names, hit.name)
			stamps = append(stamps, hit.stamp)
			continue
		}
		candidates = append(candidates, hit)
	}
	ordered := rankPublishCandidates(candidates, maxItems)
	pos := map[string]int{}
	for i, hit := range candidates {
		if _, ok := pos[hit.sum]; !ok {
			pos[hit.sum] = i
		}
	}
	pinN := maxItems / 3
	if pinN < 1 {
		pinN = 1
	}
	total := 0
	seenBatch := map[string]struct{}{}
	for i, hit := range ordered {
		if len(units) >= maxItems {
			stats.LeftByCap += len(ordered) - i
			break
		}
		if _, dup := seenBatch[hit.sum]; dup {
			stats.BatchDup++
			names = append(names, hit.name)
			stamps = append(stamps, hit.stamp)
			continue
		}
		if total+len(hit.body) > maxBytes {
			stats.LeftByCap += len(ordered) - i
			break
		}
		seenBatch[hit.sum] = struct{}{}
		units = append(units, hit.body)
		names = append(names, hit.name)
		stamps = append(stamps, hit.stamp)
		total += len(hit.body)
		stats.Posted++
		if pos[hit.sum] >= pinN {
			stats.RareFill++
		}
	}
	return units, names, stamps, stats
}

// corpusPullNovelty counts a pull against files already in the live corpus.
// A fresh unit is one whose content-addressed name is not already a regular file.
func corpusPullNovelty(corpusDir string, seeds [][]byte) (fresh, dup int) {
	for _, b := range seeds {
		if len(b) == 0 {
			continue
		}
		sum := sha256.Sum256(b)
		name := "claim-seed-" + hex.EncodeToString(sum[:8]) + ".bin"
		st, err := os.Lstat(filepath.Join(corpusDir, name))
		if err == nil && st.Mode().IsRegular() {
			dup++
			continue
		}
		fresh++
	}
	return fresh, dup
}

// rankPublishCandidates orders a newest-first candidate list the way
// RankLibFuzzerSeeds orders a claim: the newest third of the tick stays
// pinned, and structural rarity / compactness fills the rest. A pile of
// newer trivial mutants no longer crowds out a structurally distinct older
// unit. That distinctness is a hash of byte shape, not a coverage edge, so
// a unit larger than an eighth of the tick waits behind smaller new inputs.
func rankPublishCandidates(candidates []publishHit, maxItems int) []publishHit {
	if len(candidates) == 0 {
		return nil
	}
	bodies := make([][]byte, len(candidates))
	for i, hit := range candidates {
		bodies[i] = hit.body
	}
	ranked := rankLibFuzzerSeeds(bodies, maxItems, publishFillHeavyBytes)
	used := make([]bool, len(candidates))
	ordered := make([]publishHit, 0, len(ranked))
	for _, b := range ranked {
		for i, hit := range candidates {
			if used[i] || !bytes.Equal(hit.body, b) {
				continue
			}
			used[i] = true
			ordered = append(ordered, hit)
			break
		}
	}
	return ordered
}

// leaseLostPublish is a coordinator refusal that will not succeed on the next
// tick of this wall: the work-item lease is no longer this worker's.
func leaseLostPublish(err error) bool {
	if err == nil {
		return false
	}
	e := strings.ToLower(err.Error())
	return strings.Contains(e, "active lease") ||
		strings.Contains(e, "lease_not_held") ||
		strings.Contains(e, "not leased")
}

// publishLibFuzzerSeeds posts units this wall grew. A failed post leaves them
// unseen so the next tick tries again. A lost lease stops the loop. Files that
// were already in the corpus when the wall started are not part of the first post.
func publishLibFuzzerSeeds(ctx context.Context, corpusDir string, every time.Duration, known *publishCursor, publish func(context.Context, [][]byte) error) {
	if publish == nil || every <= 0 || known == nil {
		return
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if ctx.Err() != nil {
				return
			}
			files, hashes := known.snapshot()
			units, names, stamps, stats := scanLibFuzzerPublish(corpusDir, files, hashes, LibFuzzerPublishTickItems, LibFuzzerPublishTickBytes)
			if stats.Posted > 0 || stats.AlreadyShared > 0 || stats.BatchDup > 0 || stats.LeftByCap > 0 || stats.Boot > 0 {
				log.Printf("hunt corpus tick: posted=%d rare=%d duplicate=%d boot=%d left_by_cap=%d",
					stats.Posted, stats.RareFill, stats.AlreadyShared+stats.BatchDup, stats.Boot, stats.LeftByCap)
			}
			if len(units) == 0 {
				if ctx.Err() != nil {
					return
				}
				known.rememberFiles(names, stamps)
				continue
			}
			if err := publish(ctx, units); err != nil {
				if ctx.Err() != nil {
					return
				}
				// The lease is already gone. Retrying every tick only hammers
				// the coordinator; the units stay unshared until the next claim.
				if leaseLostPublish(err) {
					log.Printf("hunt corpus tick: stop sharing, lease gone: %v", err)
					return
				}
				continue
			}
			if ctx.Err() != nil {
				return
			}
			known.rememberFiles(names, stamps)
			known.rememberBytes(units)
		}
	}
}

// libFuzzerShare is the pull and publish pair for one wall. stop marks the
// share closed, cancels the context, and waits. InstallEngineSeedFiles checks
// the flag, so it cannot start once stop has been asked, and a call already
// inside Install finishes before stop returns.
type libFuzzerShare struct {
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	once    sync.Once
	mu      sync.Mutex
	stopped bool
	held    [][]byte
}

// hold remembers input bytes that this wall moved into quarantine. A later
// pull must not make those bytes executable again before the wall ends.
func (s *libFuzzerShare) hold(b []byte) {
	if s == nil || len(b) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.holdLocked(b)
}

func (s *libFuzzerShare) holdLocked(b []byte) {
	if s == nil || len(b) == 0 {
		return
	}
	for _, prev := range s.held {
		if bytes.Equal(prev, b) {
			return
		}
	}
	s.held = append(s.held, append([]byte(nil), b...))
}

// quarantineMoved holds the share lock across the corpus move and the hold
// record, so a pull cannot install the same bytes between those two steps.
func (s *libFuzzerShare) quarantineMoved(corpusDir, quarantineDir string) int {
	if s == nil {
		return quarantineCrashedCorpusUnits(corpusDir, quarantineDir, nil)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return quarantineCrashedCorpusUnits(corpusDir, quarantineDir, s.holdLocked)
}

// installPulled filters held bytes and writes the rest under the same lock
// quarantine uses. A seed that is not held still lands.
func (s *libFuzzerShare) installPulled(corpusDir string, seeds [][]byte) (int, error) {
	if len(seeds) == 0 {
		return 0, nil
	}
	if s != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.stopped {
			return 0, nil
		}
		seeds = s.withoutHeldLocked(seeds)
	}
	if len(seeds) == 0 {
		return 0, nil
	}
	return InstallEngineSeedFiles(corpusDir, seeds)
}

func (s *libFuzzerShare) withoutHeld(seeds [][]byte) [][]byte {
	if s == nil || len(seeds) == 0 {
		return seeds
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.withoutHeldLocked(seeds)
}

func (s *libFuzzerShare) withoutHeldLocked(seeds [][]byte) [][]byte {
	if s == nil || len(seeds) == 0 {
		return seeds
	}
	if len(s.held) == 0 {
		return seeds
	}
	out := make([][]byte, 0, len(seeds))
	for _, seed := range seeds {
		skip := false
		for _, prev := range s.held {
			if bytes.Equal(prev, seed) {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, seed)
		}
	}
	return out
}

func (s *libFuzzerShare) stop() {
	if s == nil {
		return
	}
	s.once.Do(func() {
		s.mu.Lock()
		s.stopped = true
		s.mu.Unlock()
		if s.cancel != nil {
			s.cancel()
		}
		s.wg.Wait()
	})
}

func (s *libFuzzerShare) allowWrite() bool {
	if s == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.stopped
}

func startLibFuzzerShare(parent context.Context, corpusDir string, every time.Duration, pull func(context.Context) ([][]byte, error), publish func(context.Context, [][]byte) error, known *publishCursor) *libFuzzerShare {
	ctx, cancel := context.WithCancel(parent)
	s := &libFuzzerShare{cancel: cancel}
	if pull != nil {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			pullLibFuzzerSeeds(ctx, corpusDir, every, pull, known, s)
		}()
	}
	if publish != nil && known != nil {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			publishLibFuzzerSeeds(ctx, corpusDir, every, known, publish)
		}()
	}
	return s
}
