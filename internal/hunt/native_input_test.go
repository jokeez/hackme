package hunt

import "testing"

func TestHuntMaxInputBytesIgnoresDigDefault(t *testing.T) {
	cfg := map[string]any{
		"campaign_type":      "hunt",
		"input_mode":         "bytes",
		"upstream_target_id": "jsmn",
	}
	if got := HuntMaxInputBytes(cfg); got != NativeMaxInputBytes {
		t.Fatalf("unset Hunt max_input_bytes = %d want native %d", got, NativeMaxInputBytes)
	}
	if got := HuntMaxInputBytes(nil); got != NativeMaxInputBytes {
		t.Fatalf("nil cfg = %d want native %d", got, NativeMaxInputBytes)
	}
}

func TestHuntMaxInputBytesHonorsExplicitCap(t *testing.T) {
	cfg := map[string]any{"max_input_bytes": 128}
	if got := HuntMaxInputBytes(cfg); got != 128 {
		t.Fatalf("explicit cap = %d want 128", got)
	}
	cfg["max_input_bytes"] = NativeMaxInputBytes + 10
	if got := HuntMaxInputBytes(cfg); got != NativeMaxInputBytes {
		t.Fatalf("oversize explicit cap = %d want %d", got, NativeMaxInputBytes)
	}
}
