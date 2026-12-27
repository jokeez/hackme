package hunt

import (
	"context"
	"testing"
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
