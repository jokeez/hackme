package hunt

import "hackme/internal/fuzzengine"

// NativeMaxInputBytes is the Hunt native ASAN / libFuzzer prove ceiling.
// Dig/WASM stays on ParseMaxInputBytes (≤4096). Hunt corpus_delta already
// accepts seeds up to this length; coordinator prove must replay those bytes
// instead of clamping them to the Dig default.
const NativeMaxInputBytes = fuzzengine.NativeHuntMutateCeil

// HuntMaxInputBytes returns the Hunt replay/prove ceiling for cfg.
// An explicit max_input_bytes is honored up to NativeMaxInputBytes.
// Unset Hunt campaigns use the native ceiling, not the Dig/WASM default.
func HuntMaxInputBytes(cfg map[string]any) int {
	if cfg != nil {
		if v, ok := cfg["max_input_bytes"]; ok {
			n := 0
			switch x := v.(type) {
			case int:
				n = x
			case int64:
				n = int(x)
			case float64:
				n = int(x)
			}
			if n > 0 {
				if n < fuzzengine.MinMaxInputBytes {
					n = fuzzengine.MinMaxInputBytes
				}
				if n > NativeMaxInputBytes {
					n = NativeMaxInputBytes
				}
				return n
			}
		}
	}
	return NativeMaxInputBytes
}
