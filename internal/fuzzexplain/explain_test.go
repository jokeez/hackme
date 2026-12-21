package fuzzexplain

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

// The real finding produced by the local customer demo on the bounds pack.
const realFinding = `{
  "finding_type": "security_violation",
  "severity": "high",
  "title": "detector hit (bytes): 0x0100000100",
  "detail": {
    "actual_input": 16777217,
    "guard_pack": "bounds_smoke",
    "input_hex": "0100000100",
    "input_len": 5,
    "input_mode": "bytes",
    "op_type": 1, "item_id": 0, "quantity": 1,
    "triage_class": "coverage_noise",
    "triage_label": "Coverage noise",
    "zero_day_hint": "low"
  }
}`

func reqFromReal(t *testing.T) Request {
	t.Helper()
	var f struct {
		FindingType string         `json:"finding_type"`
		Severity    string         `json:"severity"`
		Title       string         `json:"title"`
		Detail      map[string]any `json:"detail"`
	}
	if err := json.Unmarshal([]byte(realFinding), &f); err != nil {
		t.Fatal(err)
	}
	return Request{
		FindingType: f.FindingType, Severity: f.Severity, Title: f.Title, Detail: f.Detail,
		PackID: "bounds_smoke", PackTitle: "Scan · numeric bounds smoke",
		Invariant: "accept only 10_000_000 <= n <= 40_000_000 && n % 97 == 0",
		Semantics: SemDetector, DeclaredSemantics: SemProperty, InputMode: "bytes",
	}
}

func TestRealFindingBecomesActionable(t *testing.T) {
	e := Explain(reqFromReal(t))

	// The number must be grouped: a customer compares it against a bound in
	// their own source, and 16,777,217 reads faster than 16777217.
	if !strings.Contains(e.Headline, "16,777,217") {
		t.Fatalf("headline should name the decoded input: %q", e.Headline)
	}
	if !strings.Contains(e.Ran, "bounds smoke") || !strings.Contains(e.Ran, "check_bytes") {
		t.Fatalf("ran: %q", e.Ran)
	}
	if !strings.Contains(e.Outcome, "non-zero") {
		t.Fatalf("outcome should say what check returned: %q", e.Outcome)
	}
	if e.Invariant == "" {
		t.Fatal("the quoted invariant is the whole point of a property report")
	}
	if e.Input.AsU64 != 16777217 || e.Input.Len != 5 {
		t.Fatalf("input: %+v", e.Input)
	}

	joined := strings.Join(e.Caveats, " | ")
	// The severity/triage disagreement must be stated, not left for the customer
	// to notice. This is the actual defect in the shipped report.
	if !strings.Contains(joined, "triaged as coverage noise") {
		t.Fatalf("severity vs triage disagreement must be surfaced: %v", e.Caveats)
	}
	// An acceptor guard run as a detector must be explained as intentional.
	if !strings.Contains(joined, "acceptor") || !strings.Contains(joined, "ACCEPTED the input") {
		t.Fatalf("acceptor-as-detector must be explained: %v", e.Caveats)
	}
	// It must NOT tell the customer to re-run under acceptor semantics. Under
	// pow_gate the finding is a rejection, and bounds_smoke rejects nearly every
	// input in the u64 range — that advice would report almost every execution.
	if strings.Contains(strings.ToLower(joined), "re-run") {
		t.Fatalf("must not advise a re-run that would flood the customer: %v", e.Caveats)
	}
}

func TestCrashAndHangReadDifferently(t *testing.T) {
	base := reqFromReal(t)

	base.FindingType = "crash"
	c := Explain(base)
	if !strings.Contains(c.Outcome, "trapped") || !strings.Contains(c.Meaning, "out-of-range index") {
		t.Fatalf("crash: %+v", c)
	}

	base.FindingType = "hang"
	h := Explain(base)
	if !strings.Contains(h.Meaning, "denial-of-service") {
		t.Fatalf("hang: %+v", h)
	}
	if !strings.Contains(h.NextStep, "loop whose bound comes from the input") {
		t.Fatalf("hang next step: %q", h.NextStep)
	}
}

func TestPropertySemanticsSaysInvariantFailed(t *testing.T) {
	r := reqFromReal(t)
	r.FindingType = "property_violation"
	r.Semantics = SemProperty
	r.DeclaredSemantics = SemProperty
	e := Explain(r)

	if !strings.Contains(e.Outcome, "returned zero") {
		t.Fatalf("outcome: %q", e.Outcome)
	}
	if !strings.Contains(e.Headline, "invariant did not hold") {
		t.Fatalf("headline: %q", e.Headline)
	}
	// Matching semantics must not produce a mismatch warning.
	if strings.Contains(strings.Join(e.Caveats, " "), "inverts") {
		t.Fatalf("no mismatch expected: %v", e.Caveats)
	}
}

// Missing data must be declared, never filled in.
func TestMissingDataIsDeclared(t *testing.T) {
	e := Explain(Request{FindingType: "property_violation", Severity: "medium", Semantics: SemProperty})
	joined := strings.Join(e.Caveats, " | ")
	for _, want := range []string{"source was not available", "input was not recorded"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in %v", want, e.Caveats)
		}
	}
	if strings.Contains(e.Headline, "0x") {
		t.Fatalf("must not invent an input: %q", e.Headline)
	}
}

func TestPrintableInputShownAsText(t *testing.T) {
	r := Request{
		FindingType: "security_violation", Severity: "high", Semantics: SemDetector,
		Detail: map[string]any{"input_hex": hexOf("AWS_SECRET=abc"), "input_len": 14},
	}
	e := Explain(r)
	if e.Input.Text != "AWS_SECRET=abc" {
		t.Fatalf("text: %q", e.Input.Text)
	}
	if !strings.Contains(e.Headline, `"AWS_SECRET=abc"`) {
		t.Fatalf("headline should quote readable input: %q", e.Headline)
	}
}

func hexOf(s string) string {
	const h = "0123456789abcdef"
	out := make([]byte, 0, len(s)*2)
	for i := 0; i < len(s); i++ {
		out = append(out, h[s[i]>>4], h[s[i]&0xf])
	}
	return string(out)
}

// detail["input_hex"] is not always hex: the worker stores it through
// RedactInputForReport, which returns redacted TEXT when the bytes are mostly
// printable and may append a truncation marker. Found by running the demo across
// packs — an XML detector's customer was being told their input was
// "7,150,658,978,164,208,640", the derived scalar, because hex decoding failed
// and the text was thrown away.
func TestInputHexMayAlreadyBeText(t *testing.T) {
	r := Request{
		FindingType: "security_violation", Severity: "high", Semantics: SemDetector,
		InputMode: "bytes",
		Detail: map[string]any{
			"input_hex":    "<root><child/>",
			"input_len":    21,
			"actual_input": 7150658978164208640,
			"op_type":      60, "item_id": 28530, "quantity": 426212488303,
		},
	}
	e := Explain(r)

	if e.Input.Text != "<root><child/>" {
		t.Fatalf("printable form must survive: %+v", e.Input)
	}
	if e.Input.Hex != "" {
		t.Fatalf("a text value must not be presented as hex: %q", e.Input.Hex)
	}
	if !strings.Contains(e.Headline, "<root><child/>") {
		t.Fatalf("headline should quote the readable input, got %q", e.Headline)
	}
	if strings.Contains(e.Headline, "7,150,658") {
		t.Fatal("the derived scalar must not stand in for a readable input")
	}
	// op/item/qty re-read the same bytes under an unrelated ABI; noise here.
	if len(e.Input.Fields) != 0 {
		t.Fatalf("decoded fields should be dropped for text input: %+v", e.Input.Fields)
	}
}

// A numeric guard's scalar IS the value compared against the customer's bounds,
// so it must still win when the bytes are not readable.
func TestScalarWinsForUnreadableBytes(t *testing.T) {
	e := Explain(Request{
		FindingType: "security_violation", Severity: "high", Semantics: SemDetector,
		InputMode: "bytes",
		Detail: map[string]any{
			"input_hex": "0100000100", "input_len": 5, "actual_input": 16777217,
		},
	})
	if !strings.Contains(e.Headline, "16,777,217") {
		t.Fatalf("headline: %q", e.Headline)
	}
	if e.Input.Hex != "0100000100" {
		t.Fatalf("hex should be kept alongside: %+v", e.Input)
	}
}

func TestNativeHuntBriefDoesNotDescribeAWasmGuard(t *testing.T) {
	e := Explain(Request{
		FindingType: "native_crash",
		Severity:    "critical",
		Title:       "Hunt ASAN heap-buffer-overflow on jsmn",
		NativeHunt:  true,
		Detail: map[string]any{
			"trap":               "hunt_crash:heap-buffer-overflow",
			"upstream_target_id": "jsmn",
			"input_hex":          "6372617368",
		},
	})
	if !strings.Contains(e.Ran, "native Hunt harness") {
		t.Fatalf("ran=%q", e.Ran)
	}
	joined := e.Ran + " " + e.Outcome + " " + e.Meaning + " " + strings.Join(e.Caveats, " ")
	if strings.Contains(joined, "WASM sandbox") || strings.Contains(joined, "guard's source") {
		t.Fatalf("native Hunt brief still talks like a WASM guard: %q", joined)
	}
}

func TestTruncationMarkerIsRecorded(t *testing.T) {
	e := Explain(Request{
		FindingType: "crash", Severity: "high", Semantics: SemProperty,
		Detail: map[string]any{"input_hex": "4142434445…4a4b4c (binary truncated)", "input_len": 900},
	})
	if !e.Input.Truncated {
		t.Fatalf("truncation must be recorded: %+v", e.Input)
	}
	if strings.Contains(e.Input.Text, "binary truncated") {
		t.Fatalf("the marker is metadata, not input: %q", e.Input.Text)
	}
}

// input_len comes from detail_json, which a worker writes. Narrowing it to int
// without a bound check wraps, and a negative byte count would be printed in a
// customer's report. Flagged by CodeQL as go/incorrect-integer-conversion.
func TestAbsurdInputLenIsNotNarrowed(t *testing.T) {
	for _, n := range []any{uint64(1) << 63, float64(1 << 62), uint64(math.MaxUint64)} {
		e := Explain(Request{
			FindingType: "crash", Severity: "low", Semantics: SemProperty,
			Detail: map[string]any{"input_hex": "41", "input_len": n},
		})
		if e.Input.Len < 0 {
			t.Fatalf("negative length from %v: %d", n, e.Input.Len)
		}
		// Falls back to the real decoded length rather than the bogus claim.
		if e.Input.Len != 1 {
			t.Fatalf("expected the decoded length for %v, got %d", n, e.Input.Len)
		}
	}
}
