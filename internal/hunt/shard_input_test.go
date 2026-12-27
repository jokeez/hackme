package hunt

import (
	"bytes"
	"testing"

	"hackme/internal/fuzzengine"
)

func TestShardAnchorBytesDeterministic(t *testing.T) {
	cfg := map[string]any{"upstream_target_id": "yyjson", "max_input_bytes": 128}
	a := ShardAnchorBytes("camp-1", 3, cfg)
	b := ShardAnchorBytes("camp-1", 3, cfg)
	if len(a) != 128 {
		t.Fatalf("len=%d want 128", len(a))
	}
	if !bytes.Equal(a, b) {
		t.Fatal("not deterministic")
	}
	c := ShardAnchorBytes("camp-1", 4, cfg)
	if bytes.Equal(a, c) {
		t.Fatal("different input_n should differ")
	}
}

func TestShardAnchorBytesRespectsSmallMax(t *testing.T) {
	cfg := map[string]any{"upstream_target_id": "tiny", "max_input_bytes": 8, "input_mode": "bytes"}
	a := ShardAnchorBytes("camp-tiny", 1, cfg)
	if len(a) != 8 {
		t.Fatalf("len=%d want 8 (must not inflate past campaign max)", len(a))
	}
}

func TestShardAnchorBytesUsesHuntCeilingNotDigDefault(t *testing.T) {
	cfg := map[string]any{
		"campaign_type":      "hunt",
		"work_kind":          "hunt_shard",
		"input_mode":         "bytes",
		"hunt_package":       "hunt_lite",
		"upstream_target_id": "jsmn",
		"native_repro_mode":  "oss_upstream",
	}
	if fuzzengine.ParseMaxInputBytes(cfg) >= NativeMaxInputBytes {
		t.Fatal("Dig ParseMaxInputBytes must stay below the Hunt native ceiling")
	}
	got := ShardAnchorBytes("camp-native-anchor", 3, cfg)
	if len(got) != NativeMaxInputBytes {
		t.Fatalf("Hunt synthetic anchor len=%d want native ceiling %d", len(got), NativeMaxInputBytes)
	}
}

func TestShardAnchorBytesCoordinatorWorkerClaimParity(t *testing.T) {
	coord := map[string]any{
		"campaign_type":         "hunt",
		"work_kind":             "hunt_shard",
		"input_mode":            "bytes",
		"hunt_package":          "hunt_lite",
		"upstream_target_id":    "jsmn",
		"native_repro_mode":     "oss_upstream",
		"hunt_segment_mutating": true,
		"hunt_corpus_guided":    true,
		"iterations_per_shard":  8,
	}
	worker := map[string]any{
		"upstream_target_id":    "jsmn",
		"max_input_bytes":       HuntMaxInputBytes(coord),
		"input_mode":            "bytes",
		"iterations_per_shard":  8,
		"hunt_corpus_guided":    true,
		"hunt_segment_mutating": true,
	}
	ca := ShardAnchorBytes("camp-parity", 3, coord)
	wa := ShardAnchorBytes("camp-parity", 3, worker)
	if !bytes.Equal(ca, wa) {
		t.Fatalf("coordinator anchor %d bytes vs worker claim anchor %d bytes", len(ca), len(wa))
	}
	ce := ShardSegmentExecInput("camp-parity", 3, 0, coord, nil)
	we := ShardSegmentExecInput("camp-parity", 3, 0, worker, nil)
	if !bytes.Equal(ce, we) {
		t.Fatalf("coordinator exec0 %d bytes vs worker exec0 %d bytes", len(ce), len(we))
	}
}

func TestShardSegmentExecInputMutatesAfterAnchor(t *testing.T) {
	cfg := map[string]any{
		"upstream_target_id":   "yyjson",
		"max_input_bytes":      128,
		"iterations_per_shard": 8,
		"depth_tier":           "oss_cve",
	}
	campaignID := "camp-mut"
	inputN := uint64(11)
	anchor := ShardSegmentExecInput(campaignID, inputN, 0, cfg, nil)
	if !bytes.Equal(anchor, ShardAnchorBytes(campaignID, inputN, cfg)) {
		t.Fatal("exec 0 should be anchor")
	}
	mut := ShardSegmentExecInput(campaignID, inputN, 3, cfg, nil)
	if bytes.Equal(anchor, mut) {
		t.Fatal("exec 3 should differ from anchor")
	}
	a := ShardSegmentExecInput(campaignID, inputN, 5, cfg, nil)
	b := ShardSegmentExecInput(campaignID, inputN, 5, cfg, nil)
	if !bytes.Equal(a, b) {
		t.Fatal("segment input not deterministic")
	}
}

func TestShardSegmentMutatingDisabledForSingleExec(t *testing.T) {
	cfg := map[string]any{
		"upstream_target_id":   "x",
		"iterations_per_shard": 1,
		"max_input_bytes":      64,
	}
	if ShardSegmentMutating(cfg) {
		t.Fatal("single exec should not mutate")
	}
	anchor := ShardSegmentExecInput("c", 1, 0, cfg, nil)
	later := ShardSegmentExecInput("c", 1, 0, cfg, nil)
	if !bytes.Equal(anchor, later) {
		t.Fatal("exec 0 stable")
	}
}

func TestShardSegmentExecInputUsesCorpusAtExecZero(t *testing.T) {
	cfg := map[string]any{
		"upstream_target_id":   "yyjson",
		"max_input_bytes":      128,
		"iterations_per_shard": 8,
		"depth_tier":           "oss_cve",
		"hunt_corpus_guided":   true,
		"guided_scheduling":    true,
		"input_mode":           "bytes",
	}
	seeds := []fuzzengine.PoolCorpusSeed{
		{InputBytes: []byte("seed-alpha-bytes-here-for-corpus-guided-hunt-shard-input-test-case-0123456789abcdef"), Energy: 4},
		{InputBytes: []byte("seed-beta-bytes-here-for-corpus-guided-hunt-shard-input-test-case-0123456789abcdef0"), Energy: 2},
	}
	campaignID := "camp-corpus"
	inputN := uint64(3)
	anchor := ShardAnchorBytes(campaignID, inputN, cfg)
	guided := ShardSegmentExecInput(campaignID, inputN, 0, cfg, seeds)
	if bytes.Equal(anchor, guided) {
		t.Fatal("corpus-guided exec 0 should differ from raw shard anchor")
	}
	g2 := ShardSegmentExecInput(campaignID, inputN, 0, cfg, seeds)
	if !bytes.Equal(guided, g2) {
		t.Fatal("corpus-guided exec 0 not deterministic")
	}
}

func TestShardSegmentExecInputGuidedKeepsNativeSeedLength(t *testing.T) {
	cfg := map[string]any{
		"upstream_target_id": "yyjson",
		"input_mode":         "bytes",
		"hunt_corpus_guided": true,
		"guided_scheduling":  true,
		"hunt_package":       "hunt_lite",
		"campaign_type":      "hunt",
	}
	if fuzzengine.ParseMaxInputBytes(cfg) >= 1500 {
		t.Fatal("Dig default must stay below the native Hunt seed used in this test")
	}
	seed := bytes.Repeat([]byte("N"), 1500)
	seeds := []fuzzengine.PoolCorpusSeed{{InputBytes: seed, Energy: 4}}
	_, dig := fuzzengine.GuidedInputForWork(3, cfg, seeds)
	if len(dig) > fuzzengine.ParseMaxInputBytes(cfg) {
		t.Fatalf("Dig guided input len=%d exceeded Dig max", len(dig))
	}
	kept := false
	for n := uint64(0); n < 16; n++ {
		got := ShardSegmentExecInput("camp-native-l2", n, 0, cfg, seeds)
		if len(got) > fuzzengine.ParseMaxInputBytes(cfg) {
			kept = true
			break
		}
	}
	if !kept {
		t.Fatal("Hunt L2 guided exec 0 truncated a 1500-byte corpus seed to the Dig default")
	}
}

func TestShardSegmentExecInputMutatingPrefersGuidedSeedOverPackCorpus(t *testing.T) {
	cfg := map[string]any{
		"upstream_target_id":   "yyjson",
		"max_input_bytes":      128,
		"iterations_per_shard": 8,
		"depth_tier":           "oss_cve",
		"hunt_corpus_guided":   true,
		"guided_scheduling":    true,
		"input_mode":           "bytes",
		"seed_byte_corpus":     []any{"PACK-STARTER-AAAAAAAA", "PACK-STARTER-BBBBBBBB"},
	}
	marker := []byte("RARE-GUIDED-PARENT-BYTES-SHOULD-DRIVE-MUTATING-EXECS-0123456789")
	seeds := []fuzzengine.PoolCorpusSeed{
		{InputBytes: marker, Energy: 8, Edge: 42},
	}
	campaignID := "camp-guided-mut"
	inputN := uint64(9)
	mut := ShardSegmentExecInput(campaignID, inputN, 1, cfg, seeds)
	if bytes.Contains(mut, []byte("PACK-STARTER")) {
		t.Fatalf("mutating exec should not prefer pack corpus when guided seeds exist: %q", mut)
	}
	// Deterministic with same guided parent set.
	mut2 := ShardSegmentExecInput(campaignID, inputN, 1, cfg, seeds)
	if !bytes.Equal(mut, mut2) {
		t.Fatal("mutating guided exec not deterministic")
	}
}
