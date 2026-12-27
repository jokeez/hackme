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
	"time"

	"hackme/internal/fuzzengine"
)

const (
	deliverableMaxCorpus   = 256
	deliverableMaxBytes    = 2 << 20
	deliverableProveBudget = 30 * time.Second
	deliverableProveMax    = 32
)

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

// ProveCorpusCoverage re-runs showmap and keeps a seed only when it adds a new bit.
// If showmap cannot run, Proven stays false and the original unique corpus is kept
// without a coverage claim.
func ProveCorpusCoverage(ctx context.Context, harness string, units []CorpusUnit) CoverageDeliverable {
	out := CoverageDeliverable{
		WorkerEdgesTrusted: false,
		Note:               coverageUnprovenNote,
		Kept:               units,
	}
	if harness == "" || len(units) == 0 {
		return out
	}
	deadline := time.Now().Add(deliverableProveBudget)
	union := map[int]struct{}{}
	var kept []CorpusUnit
	checked := 0
	signal := 0
	for _, u := range units {
		if checked >= deliverableProveMax || !time.Now().Before(deadline) {
			// Unchecked tail cannot be sold as minimized coverage.
			out.SeedsChecked = checked
			out.SeedsWithSignal = signal
			out.Kept = units
			out.Note = coverageUnprovenNote
			return out
		}
		if err := ctx.Err(); err != nil {
			out.Kept = units
			return out
		}
		checked++
		bitmap, err := ShowmapCoverageBitmap(ctx, harness, u.Bytes)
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
	if signal == 0 || len(union) == 0 {
		out.Kept = units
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
