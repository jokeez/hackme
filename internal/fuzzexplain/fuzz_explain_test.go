package fuzzexplain

import "testing"

// Explain reads a finding's detail map, which a pool worker writes. A malformed
// or hostile detail must not panic the report that a customer is served.
func FuzzExplain(f *testing.F) {
	f.Add("0100000100", "bytes", "security_violation", "high", uint64(5))
	f.Add("<root/>", "bytes", "crash", "critical", uint64(7))
	f.Add("", "u64", "", "", uint64(0))
	f.Add("zz (binary truncated)", "u64", "hang", "low", uint64(1)<<63)

	f.Fuzz(func(t *testing.T, hexOrText, mode, kind, sev string, length uint64) {
		e := Explain(Request{
			FindingType: kind, Severity: sev, Title: hexOrText, ReproCmd: hexOrText,
			InputMode: mode, Semantics: Semantics(mode), DeclaredSemantics: SemProperty,
			Detail: map[string]any{
				"input_hex": hexOrText, "input_len": length,
				"actual_input": length, "triage_class": kind,
				"check_semantics": mode,
			},
		})
		if e.Input.Len < 0 {
			t.Fatalf("negative length %d from %d", e.Input.Len, length)
		}
	})
}
