package hunt

// Customer corpus and coverage deliverable.
//
// Corpus bytes come from coordinator-stored inputs. Coverage is accepted only
// after this process re-runs afl-showmap. Worker edges_touched is never copied
// into the customer map.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"sync"
	"time"

	"hackme/internal/fuzzengine"
)

const (
	// DeliverableMaxCorpus is the unique exported-corpus cap and the prove cap.
	DeliverableMaxCorpus = 256
	deliverableMaxCorpus = DeliverableMaxCorpus
	deliverableMaxBytes  = 2 << 20
	// DeliverableProveBudget is the hard wall for one corpus showmap re-check.
	DeliverableProveBudget = 30 * time.Second
	deliverableProveBudget = DeliverableProveBudget
	deliverableProveMax    = DeliverableMaxCorpus
	coverageProveCacheMax  = 32
)

// showmapCoverageBitmap is coordinator afl-showmap. Tests replace it.
var showmapCoverageBitmap = ShowmapCoverageBitmap

// CorpusUnit is one unique stored input.
type CorpusUnit struct {
	SHA256 string `json:"sha256"`
	Size   int    `json:"size"`
	Bytes  []byte `json:"-"`
	Crash  bool   `json:"crash,omitempty"`
}

// CoverageDeliverable is a coordinator re-check of corpus showmaps.
type CoverageDeliverable struct {
	Proven             bool         `json:"proven"`
	ProvenEdges        int          `json:"proven_edges"`
	SeedsChecked       int          `json:"seeds_checked"`
	SeedsWithSignal    int          `json:"seeds_with_signal"`
	BitmapSHA256       string       `json:"bitmap_sha256,omitempty"`
	Minimized          bool         `json:"minimized"`
	WorkerEdgesTrusted bool         `json:"worker_edges_trusted"`
	Note               string       `json:"note"`
	Kept               []CorpusUnit `json:"-"`
}

const coverageUnprovenNote = "Coverage is unproven. Worker edges_touched is not a customer coverage map. The coordinator must re-run afl-showmap before this campaign can sell a coverage deliverable."
const coverageProvenNote = "Coverage map is the union of coordinator afl-showmap bitmaps for the exported corpus. Worker edges_touched is ignored."

// UniqueCorpusUnits deduplicates stored inputs and caps the export.
func UniqueCorpusUnits(units []CorpusUnit) (out []CorpusUnit, truncated bool) {
	seen := map[string]struct{}{}
	total := 0
	for _, u := range units {
		if len(u.Bytes) == 0 {
			continue
		}
		sum := sha256.Sum256(u.Bytes)
		sha := hex.EncodeToString(sum[:])
		if _, ok := seen[sha]; ok {
			continue
		}
		if len(out) >= deliverableMaxCorpus || total+len(u.Bytes) > deliverableMaxBytes {
			return out, true
		}
		seen[sha] = struct{}{}
		total += len(u.Bytes)
		u.SHA256 = sha
		u.Size = len(u.Bytes)
		out = append(out, u)
	}
	return out, false
}

// DeliverableCorpusHash fingerprints the corpus bytes being sold or proved.
// A later cache lookup misses when any seed byte or crash flag changes.
func DeliverableCorpusHash(units []CorpusUnit) string {
	h := sha256.New()
	for _, u := range units {
		sum := sha256.Sum256(u.Bytes)
		h.Write(sum[:])
		if u.Crash {
			_, _ = h.Write([]byte{1})
		} else {
			_, _ = h.Write([]byte{0})
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ProveCorpusCoverage re-runs showmap on every exported unique seed and keeps a
// seed only when it adds a new bit. Proven stays false unless every seed was
// checked. If showmap cannot run, Proven stays false and the original unique
// corpus is kept without a coverage claim.
func ProveCorpusCoverage(ctx context.Context, harness string, units []CorpusUnit) CoverageDeliverable {
	return proveCorpusCoverage(ctx, harness, units, deliverableProveBudget, deliverableProveMax, showmapCoverageBitmap)
}

type cachedCoverage struct {
	cov CoverageDeliverable
}

var coverageProveCache = struct {
	mu    sync.Mutex
	items map[string]cachedCoverage
	order []string
}{items: map[string]cachedCoverage{}}

// CachedProveCorpusCoverage returns a completed showmap re-check for this
// harness and corpus hash. Incomplete walls are not cached. Worker edges are
// never stored.
func CachedProveCorpusCoverage(ctx context.Context, harness string, units []CorpusUnit) CoverageDeliverable {
	if harness == "" || len(units) == 0 {
		return ProveCorpusCoverage(ctx, harness, units)
	}
	key := harness + "\x00" + DeliverableCorpusHash(units)
	if cov, ok := lookupCoverageProveCache(key); ok {
		return cov
	}
	cov := ProveCorpusCoverage(ctx, harness, units)
	if cov.SeedsChecked == len(units) && !cov.WorkerEdgesTrusted {
		storeCoverageProveCache(key, cov)
	}
	return cov
}

func lookupCoverageProveCache(key string) (CoverageDeliverable, bool) {
	coverageProveCache.mu.Lock()
	defer coverageProveCache.mu.Unlock()
	got, ok := coverageProveCache.items[key]
	if !ok {
		return CoverageDeliverable{}, false
	}
	return cloneCoverageDeliverable(got.cov), true
}

func storeCoverageProveCache(key string, cov CoverageDeliverable) {
	coverageProveCache.mu.Lock()
	defer coverageProveCache.mu.Unlock()
	if _, exists := coverageProveCache.items[key]; !exists {
		coverageProveCache.order = append(coverageProveCache.order, key)
	}
	coverageProveCache.items[key] = cachedCoverage{cov: cloneCoverageDeliverable(cov)}
	for len(coverageProveCache.order) > coverageProveCacheMax {
		old := coverageProveCache.order[0]
		coverageProveCache.order = coverageProveCache.order[1:]
		delete(coverageProveCache.items, old)
	}
}

func resetCoverageProveCacheForTest() {
	coverageProveCache.mu.Lock()
	defer coverageProveCache.mu.Unlock()
	coverageProveCache.items = map[string]cachedCoverage{}
	coverageProveCache.order = nil
}

func cloneCoverageDeliverable(in CoverageDeliverable) CoverageDeliverable {
	out := in
	if in.Kept != nil {
		out.Kept = make([]CorpusUnit, len(in.Kept))
		for i, u := range in.Kept {
			out.Kept[i] = u
			if u.Bytes != nil {
				out.Kept[i].Bytes = append([]byte(nil), u.Bytes...)
			}
		}
	}
	return out
}

func proveCorpusCoverage(ctx context.Context, harness string, units []CorpusUnit, budget time.Duration, maxSeeds int, showmap func(context.Context, string, []byte) ([]byte, error)) CoverageDeliverable {
	out := CoverageDeliverable{
		WorkerEdgesTrusted: false,
		Note:               coverageUnprovenNote,
		Kept:               units,
	}
	if harness == "" || len(units) == 0 {
		return out
	}
	if showmap == nil {
		showmap = ShowmapCoverageBitmap
	}
	if maxSeeds <= 0 {
		maxSeeds = deliverableProveMax
	}
	deadline := time.Now().Add(budget)
	union := map[int]struct{}{}
	var kept []CorpusUnit
	checked := 0
	signal := 0
	for _, u := range units {
		if checked >= maxSeeds || (budget > 0 && !time.Now().Before(deadline)) {
			// Unchecked tail cannot be sold as minimized coverage.
			out.SeedsChecked = checked
			out.SeedsWithSignal = signal
			out.Kept = units
			out.Note = coverageUnprovenNote
			return out
		}
		if err := ctx.Err(); err != nil {
			out.SeedsChecked = checked
			out.SeedsWithSignal = signal
			out.Kept = units
			out.Note = coverageUnprovenNote
			return out
		}
		checked++
		bitmap, err := showmap(ctx, harness, u.Bytes)
		if err != nil || !fuzzengine.BitmapHasCoverageSignal(bitmap) {
			continue
		}
		signal++
		added := false
		for i, b := range bitmap {
			if b == 0 {
				continue
			}
			if _, ok := union[i]; !ok {
				union[i] = struct{}{}
				added = true
			}
		}
		if added || u.Crash {
			kept = append(kept, u)
		}
	}
	out.SeedsChecked = checked
	out.SeedsWithSignal = signal
	if checked != len(units) || signal == 0 || len(union) == 0 {
		out.Kept = units
		out.Note = coverageUnprovenNote
		return out
	}
	raw := unionBitmap(union)
	sum := sha256.Sum256(raw)
	out.Proven = true
	out.ProvenEdges = len(union)
	out.BitmapSHA256 = hex.EncodeToString(sum[:])
	out.Minimized = true
	out.Note = coverageProvenNote
	out.Kept = kept
	return out
}

func unionBitmap(bits map[int]struct{}) []byte {
	max := 0
	for i := range bits {
		if i > max {
			max = i
		}
	}
	out := make([]byte, max+1)
	keys := make([]int, 0, len(bits))
	for i := range bits {
		keys = append(keys, i)
	}
	sort.Ints(keys)
	for _, i := range keys {
		out[i] = 1
	}
	return out
}

// CoverageHarnessForDeliverable resolves an instrumented harness or returns empty.
func CoverageHarnessForDeliverable(ctx context.Context, repoRoot, targetID string, opts CoverageHarnessOpts) string {
	path, instrumented, err := ResolveCoverageHarness(ctx, repoRoot, targetID, opts)
	if err != nil || !instrumented {
		return ""
	}
	return path
}

// DeliverableCorpusScanLimit caps how many stored rows a customer export reads.
const DeliverableCorpusScanLimit = 512

// DeliverableCorpusNote is the customer corpus honesty line.
func DeliverableCorpusNote(minimized bool) string {
	if minimized {
		return "Corpus kept only inputs that added a coordinator-proven showmap bit, plus crash inputs. This is not a claim that the target is fully covered."
	}
	return "Corpus is the unique coordinator-stored inputs. It was not minimized because showmap proof did not complete."
}
