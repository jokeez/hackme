package fuzzengine

import (
	"bytes"
	"context"
	"encoding/hex"
	"testing"
)

func TestExecPerUnitDefaults(t *testing.T) {
	if ExecPerUnit(map[string]any{"depth_tier": "wasm_only"}) != 1 {
		t.Fatal("scan default")
	}
	if ExecPerUnit(map[string]any{"depth_tier": "wasm_native"}) != defaultExecPerUnitAudit {
		t.Fatal("audit default")
	}
	if ExecPerUnit(map[string]any{"depth_tier": "bytes_corpus"}) != defaultExecPerUnitDeep {
		t.Fatal("deep default")
	}
	if ExecPerUnit(map[string]any{"exec_per_unit": 99999}) != maxExecPerUnitHardCeil {
		t.Fatal("clamp max")
	}
}

func TestSegmentExecInputDeterministic(t *testing.T) {
	cfg := map[string]any{
		"input_mode":       "bytes",
		"seed_byte_corpus": []any{"41414141", "42424242"},
		"exec_per_unit":    16,
	}
	for execIdx := uint64(0); execIdx < 8; execIdx++ {
		_, a := SegmentExecInput(42, execIdx, cfg, nil)
		_, b := SegmentExecInput(42, execIdx, cfg, nil)
		if string(a) != string(b) {
			t.Fatalf("exec %d not deterministic", execIdx)
		}
	}
	_, anchor := SegmentExecInput(42, 0, cfg, nil)
	_, later := SegmentExecInput(42, 7, cfg, nil)
	if string(anchor) == string(later) {
		t.Fatal("expected different inputs across exec indices")
	}
}

func TestEvalSegmentFindsDetectorHit(t *testing.T) {
	cfg := map[string]any{
		"input_mode":       "bytes",
		"check_semantics":  "detector",
		"exec_per_unit":    4,
		"seed_byte_corpus": []any{"00"},
		"max_input_bytes":  64,
	}
	sem := ParseCheckSemantics(cfg)
	res := EvalSegment(context.Background(), 1, cfg, nil, sem, func(_ context.Context, _ uint64, inputB []byte) (int32, string, error, []byte) {
		if len(inputB) > 0 && inputB[0] == 0xff {
			return 1, "", nil, nil
		}
		return 0, "", nil, nil
	})
	if res.ExecDone != 4 {
		t.Fatalf("exec_done=%d", res.ExecDone)
	}
	if res.UniqueEdgeSeen < 1 {
		t.Fatal("expected edge buckets")
	}
}

func TestEvalSegmentIncompleteNotPass(t *testing.T) {
	cfg := map[string]any{"exec_per_unit": 8}
	sem := ParseCheckSemantics(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res := EvalSegment(ctx, 1, cfg, nil, sem, func(context.Context, uint64, []byte) (int32, string, error, []byte) {
		return 1, "", nil, nil
	})
	if res.ExecDone >= res.ExecExpected {
		t.Fatalf("expected incomplete segment, done=%d expected=%d", res.ExecDone, res.ExecExpected)
	}
	if res.Pass {
		t.Fatal("incomplete segment must not pass")
	}
}

func TestCoverageKindHonestDefault(t *testing.T) {
	if CoverageKind(nil) != "input_fingerprint" {
		t.Fatal(CoverageKind(nil))
	}
}

func TestDigDeepSegmentUsesCorpusAwareHavoc(t *testing.T) {
	seeds := []PoolCorpusSeed{
		{Input: 1, InputBytes: []byte("seed-aaaa"), Energy: 3},
		{Input: 2, InputBytes: []byte("seed-bbbb"), Energy: 3},
	}
	shallow := map[string]any{
		"input_mode":        "bytes",
		"depth_tier":        "wasm_native",
		"guided_scheduling": true,
		"exec_per_unit":     8,
		"max_input_bytes":   64,
		"power_mut_cap":     8,
		"mutator_dict":      "414b4941", // AKIA
	}
	deep := map[string]any{
		"input_mode":        "bytes",
		"depth_tier":        "bytes_corpus",
		"guided_scheduling": true,
		"exec_per_unit":     8,
		"max_input_bytes":   64,
		"power_mut_cap":     14,
		"mutator_dict":      "414b4941",
	}
	_, a := SegmentExecInput(9, 3, shallow, seeds)
	_, b := SegmentExecInput(9, 3, deep, seeds)
	if string(a) == string(b) {
		t.Fatal("deep Dig guided segment should use corpus-aware havoc vs shallow Dig")
	}
}

func TestSegmentExecInputWalksPoolNotStaticAnchor(t *testing.T) {
	static := bytes.Repeat([]byte{0x11}, 24)
	cfg := map[string]any{
		"input_mode":        "bytes",
		"depth_tier":        "wasm_native",
		"guided_scheduling": true,
		"max_input_bytes":   64,
		"seed_byte_corpus":  []any{hex.EncodeToString(static)},
	}
	seeds := []PoolCorpusSeed{
		{Input: 1, InputBytes: bytes.Repeat([]byte{0x21}, 24), Energy: 2, Edge: 1},
		{Input: 2, InputBytes: bytes.Repeat([]byte{0x32}, 24), Energy: 2, Edge: 2},
		{Input: 3, InputBytes: bytes.Repeat([]byte{0x43}, 24), Energy: 2, Edge: 3},
		{Input: 4, InputBytes: bytes.Repeat([]byte{0x54}, 24), Energy: 2, Edge: 4},
	}
	const inputN = uint64(7)
	gotU, gotB := SegmentExecInput(inputN, 0, cfg, seeds)
	wantU, wantB := GuidedInputForWork(inputN, cfg, seeds)
	if gotU != wantU || !bytes.Equal(gotB, wantB) {
		t.Fatal("exec 0 must stay the guided claim input")
	}

	parents := map[int]int{}
	staticHits := 0
	for exec := uint64(0); exec < 64; exec++ {
		_, withPool := SegmentExecInput(inputN, exec, cfg, seeds)
		_, staticOnly := SegmentExecInput(inputN, exec, cfg, nil)
		if bytes.Equal(withPool, staticOnly) {
			staticHits++
		}
		if exec == 0 || exec%19 == 0 {
			continue
		}
		matched := -1
		for i, seed := range seeds {
			_, one := SegmentExecInput(inputN, exec, cfg, []PoolCorpusSeed{seed})
			if bytes.Equal(withPool, one) {
				if matched >= 0 {
					t.Fatalf("exec %d matched more than one pool seed", exec)
				}
				matched = i
			}
		}
		if matched < 0 {
			t.Fatalf("exec %d did not use a live pool row", exec)
		}
		parents[matched]++
	}
	if len(parents) < 2 {
		t.Fatalf("execs 1..63 used %d pool seeds, want more than one", len(parents))
	}
	t.Logf("static-seed execs in 0..63: %d", staticHits)
	if staticHits != 0 {
		t.Fatalf("static seed still selected for %d of execs 0..63", staticHits)
	}
}
