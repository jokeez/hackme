package fuzzengine

import "testing"

func TestApplyDepthTierWasmNative(t *testing.T) {
	cfg := ApplyDepthTier(map[string]any{}, DepthWasmNative)
	if !BountyRequiresNative(cfg) {
		t.Fatal("wasm_native should require native bounty")
	}
	if !NativeReproEnabled(cfg) {
		t.Fatal("wasm_native should enable native repro")
	}
	if ParseInputMode(cfg) != InputModeUint64 {
		t.Fatalf("wasm_native input mode: %s", ParseInputMode(cfg))
	}
}

func TestApplyDepthTierUpstreamBinary(t *testing.T) {
	cfg := ApplyDepthTier(map[string]any{}, DepthUpstreamBinary)
	if !BountyRequiresNative(cfg) {
		t.Fatal("upstream_binary should require native bounty")
	}
	if !NativeReproEnabled(cfg) {
		t.Fatal("upstream_binary should enable native repro")
	}
	if NativeReproMode(cfg) != "asan_binary" {
		t.Fatalf("expected asan_binary mode, got %s", NativeReproMode(cfg))
	}
	if ParseInputMode(cfg) != InputModeBytes {
		t.Fatalf("upstream_binary input mode: %s", ParseInputMode(cfg))
	}
}

func TestApplyDepthTierBytesCorpus(t *testing.T) {
	cfg := ApplyDepthTier(map[string]any{}, DepthBytesCorpus)
	if ParseInputMode(cfg) != InputModeBytes {
		t.Fatalf("bytes corpus mode: %s", ParseInputMode(cfg))
	}
	seeds := ParseByteCorpus(cfg)
	if len(seeds) == 0 {
		t.Fatal("expected default byte seeds")
	}
	if MutationRounds(cfg) < 8 {
		t.Fatalf("deep corpus should use heavy mutation_rounds, got %d", MutationRounds(cfg))
	}
	sigs, ok := cfg["signal_types"].([]string)
	if !ok || len(sigs) < 3 {
		t.Fatalf("bytes_corpus signal_types=%v", cfg["signal_types"])
	}
	if cfg["corpus_hours_budget"] != true {
		t.Fatal("expected corpus_hours_budget marker")
	}
	if PowerMutCap(cfg) < 10 {
		t.Fatalf("deep power_mut_cap=%d", PowerMutCap(cfg))
	}
	if !GuidedSchedulingEnabled(cfg) {
		t.Fatal("deep should enable guided_scheduling")
	}
	if !DeepHavocV210(cfg) || MutationRounds(cfg) < 16 {
		t.Fatalf("bytes corpus havoc=%v rounds=%d", DeepHavocV210(cfg), MutationRounds(cfg))
	}
}

func TestDigMutPrepKeepsBytes(t *testing.T) {
	resetMutPrepForTest()
	cfg := ApplyDepthTier(map[string]any{"mutator_dict": "alpha beta gamma"}, DepthBytesCorpus)
	corpusA := [][]byte{[]byte(`{"a":1,"name":"alpha"}`), []byte("function main() end")}
	corpusB := [][]byte{[]byte("zzzz-other-seed-value"), []byte("<xml/>")}
	base := []byte("seed-input")
	first := MutateBytesForHunt(base, StageHavocBase+4, 99, 256, cfg, corpusA)
	again := MutateBytesForHunt(base, StageHavocBase+4, 99, 256, cfg, corpusA)
	if string(first) != string(again) {
		t.Fatal("repeat mutate changed bytes")
	}
	other := MutateBytesForHunt(base, StageHavocBase+4, 99, 256, cfg, corpusB)
	back := MutateBytesForHunt(base, StageHavocBase+4, 99, 256, cfg, corpusA)
	if string(back) != string(first) {
		t.Fatal("corpus switch reused the other corpus constants")
	}
	if string(other) == string(first) {
		t.Fatal("two corpora produced the same mutant")
	}
	resetMutPrepForTest()
	cold := MutateBytesForHunt(base, StageHavocBase+4, 99, 256, cfg, corpusA)
	if string(cold) != string(first) {
		t.Fatal("cache disagreed with a cold mutate")
	}
}

func TestWasmNativeDigUsesDeepHavoc(t *testing.T) {
	cfg := ApplyDepthTier(map[string]any{}, DepthWasmNative)
	if !DeepHavocV210(cfg) || MutationRounds(cfg) < 8 {
		t.Fatalf("wasm_native havoc=%v rounds=%d", DeepHavocV210(cfg), MutationRounds(cfg))
	}
	pinned := ApplyDepthTier(map[string]any{"havoc_deep_v210": false, "mutation_rounds": 6}, DepthWasmNative)
	if DeepHavocV210(pinned) || MutationRounds(pinned) != 6 {
		t.Fatalf("pinned campaign changed: %+v", pinned)
	}
}

func TestDeriveInputBytesDeterministic(t *testing.T) {
	cfg := map[string]any{
		"input_mode":       "bytes",
		"seed_byte_corpus": []any{"0100000001", "0200000001"},
		"mutation_rounds":  2,
	}
	a := DeriveInputBytes(1, cfg)
	b := DeriveInputBytes(2, cfg)
	c := DeriveInputBytes(1, cfg)
	if string(a) == string(b) {
		t.Fatal("expected different byte inputs")
	}
	if string(a) != string(c) {
		t.Fatalf("not deterministic: %x vs %x", a, c)
	}
}

func TestPackInputBytesToU64(t *testing.T) {
	b := []byte{1, 2, 3, 0, 0, 0, 0, 0}
	u := PackInputBytesToU64(b)
	if u != 0x00030201 {
		t.Fatalf("pack: %x", u)
	}
}

func TestDepthPresetFor(t *testing.T) {
	p, ok := DepthPresetFor(DepthWasmNative)
	if !ok || p.BudgetHMC < 1 || p.BudgetRuns < 8 {
		t.Fatalf("preset: %+v ok=%v", p, ok)
	}
}
