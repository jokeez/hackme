package poolfuzz

import (
	"testing"

	"hackme/internal/fuzzengine"
	"hackme/internal/hunt"
)

func TestHuntClaimMaxInputBytesUsesNativeCeiling(t *testing.T) {
	cfg := map[string]any{
		"campaign_type":      "hunt",
		"work_kind":          "hunt_shard",
		"input_mode":         "bytes",
		"upstream_target_id": "jsmn",
	}
	if fuzzengine.ParseMaxInputBytes(cfg) >= hunt.NativeMaxInputBytes {
		t.Fatal("Dig ParseMaxInputBytes must stay below the Hunt native ceiling")
	}
	if got := hunt.HuntMaxInputBytes(cfg); got != hunt.NativeMaxInputBytes {
		t.Fatalf("Hunt claim/prove max = %d want %d", got, hunt.NativeMaxInputBytes)
	}
}

func TestHuntSeedProveRejectsOverflowInsteadOfTruncating(t *testing.T) {
	cfg := map[string]any{
		"campaign_type":      "hunt",
		"upstream_target_id": "jsmn",
	}
	tooBig := make([]byte, hunt.NativeMaxInputBytes+1)
	executed, crashed, _, err := defaultHuntEngineSeedExec(t.Context(), nil, "camp", cfg, tooBig)
	if err == nil {
		t.Fatal("oversized Hunt seed must fail closed instead of truncating")
	}
	if executed || crashed {
		t.Fatalf("overflow seed executed=%v crashed=%v", executed, crashed)
	}
}
