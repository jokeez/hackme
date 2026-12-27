package hunt

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestUniqueCorpusUnitsDedupAndCap(t *testing.T) {
	units, trunc := UniqueCorpusUnits([]CorpusUnit{
		{Bytes: []byte("aa")},
		{Bytes: []byte("aa")},
		{Bytes: []byte("bb")},
		{Bytes: nil},
	})
	if trunc || len(units) != 2 {
		t.Fatalf("units=%d trunc=%v", len(units), trunc)
	}
	if units[0].SHA256 == "" || units[0].Size != 2 {
		t.Fatalf("%+v", units[0])
	}
}

func TestProveCorpusCoverageUnprovenWithoutHarness(t *testing.T) {
	units, _ := UniqueCorpusUnits([]CorpusUnit{{Bytes: []byte("seed")}})
	got := ProveCorpusCoverage(context.Background(), "", units)
	if got.Proven || got.WorkerEdgesTrusted || got.Minimized {
		t.Fatalf("unproven coverage claimed: %+v", got)
	}
	if got.Note == "" {
		t.Fatal("missing honesty note")
	}
}

func stubShowmapSignal(t *testing.T) *int {
	t.Helper()
	calls := 0
	prev := showmapCoverageBitmap
	showmapCoverageBitmap = func(ctx context.Context, harness string, input []byte) ([]byte, error) {
		calls++
		bm := make([]byte, 512)
		if len(input) == 0 {
			return bm, nil
		}
		bm[int(input[0])%len(bm)] = 1
		if len(input) > 1 {
			bm[int(input[1])%len(bm)] = 1
		}
		return bm, nil
	}
	t.Cleanup(func() { showmapCoverageBitmap = prev })
	return &calls
}

func uniqueSignalUnits(n int) []CorpusUnit {
	raw := make([]CorpusUnit, 0, n)
	for i := 0; i < n; i++ {
		raw = append(raw, CorpusUnit{Bytes: []byte(fmt.Sprintf("seed-%03d-%d", i, i))})
	}
	units, trunc := UniqueCorpusUnits(raw)
	if trunc || len(units) != n {
		panic(fmt.Sprintf("unique units=%d trunc=%v want %d", len(units), trunc, n))
	}
	return units
}

func TestProveCorpusCoverageFortySeedsCanProve(t *testing.T) {
	stubShowmapSignal(t)
	units := uniqueSignalUnits(40)
	got := ProveCorpusCoverage(context.Background(), "test-harness", units)
	if !got.Proven {
		t.Fatalf("40 unique seeds must be sellable after a complete showmap re-check: %+v", got)
	}
	if got.SeedsChecked != 40 || got.SeedsWithSignal != 40 {
		t.Fatalf("checked=%d signal=%d", got.SeedsChecked, got.SeedsWithSignal)
	}
	if got.ProvenEdges == 0 || got.BitmapSHA256 == "" || got.WorkerEdgesTrusted {
		t.Fatalf("proven map incomplete or trusted worker edges: %+v", got)
	}
}

func TestProveCorpusCoverageIncompleteCheckStaysUnproven(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	prev := showmapCoverageBitmap
	calls := 0
	showmapCoverageBitmap = func(ctx context.Context, harness string, input []byte) ([]byte, error) {
		calls++
		if calls == 8 {
			cancel()
		}
		bm := make([]byte, 64)
		bm[1] = 1
		return bm, nil
	}
	t.Cleanup(func() {
		showmapCoverageBitmap = prev
		cancel()
	})
	units := uniqueSignalUnits(40)
	got := ProveCorpusCoverage(ctx, "test-harness", units)
	if got.Proven || got.Minimized || got.ProvenEdges != 0 {
		t.Fatalf("partial showmap must stay unproven: %+v", got)
	}
	if got.SeedsChecked == 0 || got.SeedsChecked >= 40 {
		t.Fatalf("incomplete check seeds_checked=%d", got.SeedsChecked)
	}
	if got.Note == "" || got.WorkerEdgesTrusted {
		t.Fatalf("missing honesty or trusted worker edges: %+v", got)
	}
	if len(got.Kept) != 40 {
		t.Fatalf("incomplete proof must keep the full corpus, kept=%d", len(got.Kept))
	}
}

func TestProveCorpusCoverageBudgetExpiryStaysUnproven(t *testing.T) {
	prev := showmapCoverageBitmap
	showmapCoverageBitmap = func(ctx context.Context, harness string, input []byte) ([]byte, error) {
		time.Sleep(15 * time.Millisecond)
		bm := make([]byte, 8)
		bm[2] = 1
		return bm, nil
	}
	t.Cleanup(func() { showmapCoverageBitmap = prev })
	units := uniqueSignalUnits(40)
	got := proveCorpusCoverage(context.Background(), "test-harness", units, 20*time.Millisecond, deliverableProveMax, showmapCoverageBitmap)
	if got.Proven || got.SeedsChecked >= 40 {
		t.Fatalf("expired wall sold a partial map: %+v", got)
	}
}

func TestCachedProveCorpusCoverageInvalidatesOnCorpusChange(t *testing.T) {
	resetCoverageProveCacheForTest()
	t.Cleanup(resetCoverageProveCacheForTest)
	calls := stubShowmapSignal(t)
	units := uniqueSignalUnits(4)
	first := CachedProveCorpusCoverage(context.Background(), "cache-harness", units)
	if !first.Proven || *calls != 4 {
		t.Fatalf("first prove: %+v calls=%d", first, *calls)
	}
	second := CachedProveCorpusCoverage(context.Background(), "cache-harness", units)
	if !second.Proven || *calls != 4 {
		t.Fatalf("cache miss on unchanged corpus: calls=%d %+v", *calls, second)
	}
	changed := append([]CorpusUnit{}, units...)
	changed[0] = CorpusUnit{Bytes: []byte("seed-changed-bytes")}
	changed, _ = UniqueCorpusUnits(changed)
	third := CachedProveCorpusCoverage(context.Background(), "cache-harness", changed)
	if !third.Proven || *calls != 8 {
		t.Fatalf("corpus byte change must invalidate cache: calls=%d %+v", *calls, third)
	}
}

func TestCachedProveCorpusCoverageDoesNotStoreIncomplete(t *testing.T) {
	resetCoverageProveCacheForTest()
	t.Cleanup(resetCoverageProveCacheForTest)
	ctx, cancel := context.WithCancel(context.Background())
	prev := showmapCoverageBitmap
	calls := 0
	showmapCoverageBitmap = func(ctx context.Context, harness string, input []byte) ([]byte, error) {
		calls++
		if calls == 3 {
			cancel()
		}
		bm := make([]byte, 32)
		bm[int(input[0])%32] = 1
		return bm, nil
	}
	t.Cleanup(func() {
		showmapCoverageBitmap = prev
		cancel()
	})
	units := uniqueSignalUnits(12)
	partial := CachedProveCorpusCoverage(ctx, "cache-harness", units)
	if partial.Proven {
		t.Fatalf("incomplete cached as proven: %+v", partial)
	}
	showmapCoverageBitmap = func(ctx context.Context, harness string, input []byte) ([]byte, error) {
		calls++
		bm := make([]byte, 32)
		bm[int(input[0])%32] = 1
		return bm, nil
	}
	full := CachedProveCorpusCoverage(context.Background(), "cache-harness", units)
	if !full.Proven || full.SeedsChecked != 12 {
		t.Fatalf("retry after incomplete wall: %+v calls=%d", full, calls)
	}
}

func TestProveCorpusCoverageWorkerEdgesCannotProve(t *testing.T) {
	units, _ := UniqueCorpusUnits([]CorpusUnit{{Bytes: []byte("seed")}})
	got := ProveCorpusCoverage(context.Background(), "", units)
	if got.Proven || got.WorkerEdgesTrusted || got.ProvenEdges != 0 {
		t.Fatalf("worker/stored edges proved coverage without showmap: %+v", got)
	}
}
