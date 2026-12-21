// Package fuzzexplain turns a campaign finding into something the customer who
// paid for the run can act on.
//
// A finding row carries a title like "detector hit (bytes): 0x0100000100", an
// input in hex, and a severity. None of that answers the three questions a
// customer actually has: what did you run against my code, what did you feed it,
// and what does the result mean for me.
//
// Everything here is derived from the finding itself and from the pack
// definition. Where a fact is not available the field stays empty and Caveats
// says so — a confident explanation of a finding we cannot read would be worse
// than the hex it replaces.
package fuzzexplain

import (
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
)

// Semantics is how the guard's return value is interpreted.
type Semantics string

const (
	// SemDetector: check() returning non-zero means a pattern matched, which is
	// the finding. Correct for detector packs such as secrets scanning.
	SemDetector Semantics = "detector"
	// SemProperty: check() returning zero means the customer's invariant did not
	// hold, which is the finding. Correct for bounds, overflow and state guards.
	SemProperty Semantics = "property"
)

// Input is the reproducing input in the forms a person reads.
type Input struct {
	Len       int     `json:"len"`
	Hex       string  `json:"hex,omitempty"`
	Text      string  `json:"text,omitempty"`   // when the bytes are printable
	AsU64     uint64  `json:"as_u64,omitempty"` // decoded scalar, when meaningful
	HasU64    bool    `json:"has_u64,omitempty"`
	Fields    []Field `json:"fields,omitempty"` // decoded named fields
	Truncated bool    `json:"truncated,omitempty"`
}

// Field is one decoded part of the input.
type Field struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	Note  string `json:"note,omitempty"`
}

// Explanation is the customer-facing form of a finding.
type Explanation struct {
	// Headline is one sentence a non-specialist can act on.
	Headline string `json:"headline,omitempty"`
	// Ran describes what was executed against their code.
	Ran string `json:"ran,omitempty"`
	// Invariant is the rule their guard states, when we can quote it.
	Invariant string `json:"invariant,omitempty"`
	// Outcome is what the guard returned, in plain words.
	Outcome string `json:"outcome,omitempty"`
	// Meaning is the consequence for them.
	Meaning string `json:"meaning,omitempty"`
	// NextStep is the single most useful thing to do next.
	NextStep string `json:"next_step,omitempty"`
	// Input is the reproducing input, decoded.
	Input Input `json:"input"`
	// Caveats are the honest limits, including label/triage disagreement.
	Caveats []string `json:"caveats,omitempty"`
}

// Request is everything known about one finding at render time.
type Request struct {
	FindingType string
	Severity    string
	Title       string
	ReproCmd    string

	// Detail is the finding's detail_json, already decoded.
	Detail map[string]any

	// PackID, PackTitle and Invariant come from the guard pack definition.
	PackID    string
	PackTitle string
	Invariant string

	// Semantics is how this campaign interpreted the guard's return value.
	Semantics Semantics

	// DeclaredSemantics is what the pack itself is built for, when it says.
	// A disagreement with Semantics inverts the meaning of every finding, so it
	// is surfaced rather than resolved silently.
	DeclaredSemantics Semantics

	// NativeHunt is a coordinator-replayed native harness finding, not a WASM guard.
	NativeHunt bool

	// InputMode is "bytes" or "u64".
	InputMode string
}

func str(m map[string]any, k string) string {
	if m == nil {
		return ""
	}
	switch v := m[k].(type) {
	case string:
		return v
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

func num(m map[string]any, k string) (uint64, bool) {
	if m == nil {
		return 0, false
	}
	switch v := m[k].(type) {
	case float64:
		if v < 0 {
			return 0, false
		}
		return uint64(v), true
	case int:
		if v < 0 {
			return 0, false
		}
		return uint64(v), true
	case int64:
		if v < 0 {
			return 0, false
		}
		return uint64(v), true
	case uint64:
		return v, true
	case string:
		n, err := strconv.ParseUint(strings.TrimSpace(v), 10, 64)
		return n, err == nil
	}
	return 0, false
}

// escapeBytes renders a byte string so every byte survives being shown.
//
// Walking runes would decode UTF-8 and substitute U+FFFD for any byte that is
// not valid UTF-8 — and a fuzzer input usually is not. A customer who copies the
// displayed input back has to get the same bytes or it will not reproduce, so
// anything outside printable ASCII is escaped instead of replaced.
func escapeBytes(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\':
			b.WriteString(`\\`)
		case c >= 0x20 && c < 0x7f:
			b.WriteByte(c)
		case c == '\n':
			b.WriteString(`\n`)
		case c == '\t':
			b.WriteString(`\t`)
		case c == '\r':
			b.WriteString(`\r`)
		default:
			fmt.Fprintf(&b, `\x%02x`, c)
		}
	}
	return b.String()
}

// printable reports whether bytes read as text.
func printable(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	ok := 0
	for _, c := range b {
		if c == '\n' || c == '\t' || (c >= 0x20 && c < 0x7f) {
			ok++
		}
	}
	// 0.6, not 0.9: a fuzzed XML or config input is mostly readable with a few
	// mutated bytes in it, and that escaped form — <root><chil\x00\x00/root> —
	// is far more use to the customer than the derived scalar it would otherwise
	// fall back to. escapeBytes keeps it exact, so being generous here is safe.
	return float64(ok)/float64(len(b)) > 0.6
}

// maxInputLen bounds a length read out of a finding's detail before it is
// narrowed to int. 64 MiB is orders of magnitude above any input a campaign
// stores; anything larger is corrupt data, not a big input.
const maxInputLen = 64 << 20

// decodeInput builds the readable forms of the reproducing input.
//
// detail["input_hex"] is NOT always hex. The worker stores it through
// RedactInputForReport, which returns the redacted TEXT when the bytes are
// mostly printable, and may append a truncation marker. Treating it as hex
// unconditionally lost the input on every text-shaped finding — the report fell
// back to a derived scalar and told an XML detector's customer their input was
// "7,150,658,978,164,208,640".
func decodeInput(r Request) Input {
	var in Input
	shown := strings.TrimSpace(str(r.Detail, "input_hex"))
	// input_len arrives from detail_json, which a worker writes. An unchecked
	// uint64 -> int conversion wraps on a value past the int range and would put
	// a negative byte count in a customer's report, so an implausible length is
	// dropped rather than shown. maxInputLen is far above any real fuzz input.
	if n, ok := num(r.Detail, "input_len"); ok && n <= maxInputLen {
		in.Len = int(n)
	}
	if i := strings.Index(shown, " (binary truncated)"); i >= 0 {
		shown, in.Truncated = strings.TrimSpace(shown[:i]), true
	}
	if strings.Contains(shown, "…") {
		in.Truncated = true
	}

	candidate := strings.TrimPrefix(strings.ToLower(shown), "0x")
	if raw, err := hex.DecodeString(candidate); err == nil && candidate != "" {
		in.Hex = candidate
		if in.Len == 0 {
			in.Len = len(raw)
		}
		if printable(raw) {
			in.Text = escapeBytes(string(raw))
		}
	} else if shown != "" {
		// Already a printable, redacted form. Keep it as text; it is not hex.
		in.Text = escapeBytes(shown)
	}

	// actual_input is the scalar the guard was called with. For a numeric guard
	// it is the value compared against the customer's bounds, so it is the most
	// useful form — but only when the bytes are not readable as text, which is
	// the test inputPhrase applies.
	if n, ok := num(r.Detail, "actual_input"); ok {
		in.AsU64, in.HasU64 = n, true
	}
	// The worker decodes an input into these three fields for the demo guard's
	// ABI. They are only meaningful when the guard uses that ABI, so they are
	// labelled as a decoding, not asserted as the input's meaning.
	op, okOp := num(r.Detail, "op_type")
	item, okItem := num(r.Detail, "item_id")
	qty, okQty := num(r.Detail, "quantity")
	// When the input reads as text, these fields are just a reinterpretation of
	// those same bytes under an unrelated ABI and only add noise.
	if in.Text == "" && okOp && okItem && okQty && (op|item|qty) != 0 {
		in.Fields = []Field{
			{Name: "op_type", Value: fmt.Sprint(op)},
			{Name: "item_id", Value: fmt.Sprint(item)},
			{Name: "quantity", Value: fmt.Sprint(qty)},
		}
	}
	return in
}

// detectorFinding reports whether this finding means the guard accepted or
// matched, rather than failed.
func detectorFinding(r Request) bool {
	return r.Semantics == SemDetector
}

// Explain produces the customer-facing explanation.
func Explain(r Request) Explanation {
	e := Explanation{Input: decodeInput(r), Invariant: strings.TrimSpace(r.Invariant)}

	mode := strings.TrimSpace(r.InputMode)
	entry := "check(i64) → i32"
	if mode == "bytes" {
		entry = "check_bytes(ptr, len) → i32"
	}
	if r.NativeHunt {
		e.Ran = "Your native Hunt harness, entry point LLVMFuzzerTestOneInput, replayed by the coordinator."
	} else {
		switch {
		case r.PackTitle != "":
			e.Ran = fmt.Sprintf("Your guard module %s, entry point %s, in a WASM sandbox.", r.PackTitle, entry)
		case r.PackID != "":
			e.Ran = fmt.Sprintf("Your guard module (%s), entry point %s, in a WASM sandbox.", r.PackID, entry)
		default:
			e.Ran = fmt.Sprintf("Your guard module, entry point %s, in a WASM sandbox.", entry)
		}
	}

	val := e.inputPhrase()

	ftype := strings.TrimSpace(strings.ToLower(r.FindingType))
	switch {
	case r.NativeHunt && (ftype == "native_crash" || strings.Contains(ftype, "crash") || strings.Contains(ftype, "asan")):
		e.Outcome = "The native harness crashed under the sanitizer replay."
		e.Meaning = "A native crash is a memory-safety or abort on the pinned harness. A crash in this budget is not a CVE by itself."
		e.Headline = fmt.Sprintf("Your native harness crashed on %s.", val)
		e.NextStep = "Reproduce with the command below on the same harness and pin, then triage before any disclosure."

	case ftype == "crash" || strings.HasPrefix(ftype, "crash"):
		e.Outcome = "The module trapped — it did not return a value."
		e.Meaning = "A trap is the WASM equivalent of a crash: execution was aborted by the runtime. " +
			"In the source this is usually an out-of-range index, a division by zero, or an explicit panic."
		e.Headline = fmt.Sprintf("Your module trapped on %s.", val)
		e.NextStep = "Reproduce with the command below, then look at the entry point for the operation this input selects."

	case ftype == "hang" || ftype == "timeout":
		e.Outcome = "The module did not finish inside the time limit."
		e.Meaning = "An input that makes the guard run unboundedly is a denial-of-service risk wherever the guard sits on a request path."
		e.Headline = fmt.Sprintf("Your module did not terminate on %s.", val)
		e.NextStep = "Reproduce with the command below and look for a loop whose bound comes from the input."

	case detectorFinding(r):
		e.Outcome = "check returned non-zero — your guard accepted or matched this input."
		e.Meaning = "This campaign ran under detector semantics, where a match is the reportable event. " +
			"Whether it is a problem depends on what your guard is built to match."
		e.Headline = fmt.Sprintf("Your guard matched %s.", val)
		e.NextStep = "Confirm this input is one you intend to match. If your guard returns non-zero for valid input, " +
			"this campaign is configured with the wrong semantics and the finding is inverted."

	default:
		e.Outcome = "check returned zero — your stated invariant did not hold for this input."
		e.Meaning = "The guard rejected an input it was expected to accept, or accepted one it should have rejected. " +
			"Either way the rule as written does not cover this case."
		e.Headline = fmt.Sprintf("Your invariant did not hold for %s.", val)
		e.NextStep = "Reproduce with the command below, then decide whether the rule or the input is wrong."
	}

	// Honest limits.
	triage := strings.TrimSpace(str(r.Detail, "triage_class"))
	label := strings.TrimSpace(str(r.Detail, "triage_label"))
	sev := strings.TrimSpace(strings.ToLower(r.Severity))
	if triage == "coverage_noise" && (sev == "high" || sev == "critical") {
		name := label
		if name == "" {
			name = "coverage noise"
		}
		e.Caveats = append(e.Caveats, fmt.Sprintf(
			"Labelled %s, but triaged as %s. The label follows the campaign's semantics; the triage class is our "+
				"assessment. Treat the triage class as the verdict.", sev, strings.ToLower(name)))
	}
	// A guard shaped as an acceptor, run as a detector, is deliberate and must not
	// be reported as a misconfiguration. Under acceptor (pow_gate) semantics the
	// finding is a REJECTION, and these guards reject almost every input — the
	// campaign would report nearly every execution. Telling a customer to "re-run
	// with the matching setting" was advice that would bury them in noise.
	if r.DeclaredSemantics == SemProperty && r.Semantics == SemDetector {
		e.Caveats = append(e.Caveats,
			"This guard is written as an acceptor: it returns non-zero for input it considers valid. "+
				"The campaign runs it as a detector, so this finding means your guard ACCEPTED the input, "+
				"not that it found a problem. That is intentional — scoring the rejections instead would "+
				"report nearly every execution. Read this as coverage, not as a defect.")
	} else if r.DeclaredSemantics != "" && r.Semantics != "" && r.DeclaredSemantics != r.Semantics {
		e.Caveats = append(e.Caveats, fmt.Sprintf(
			"This pack declares %s semantics but the campaign ran it as %s, which changes what a finding means. "+
				"Confirm the campaign setting before acting on this.", r.DeclaredSemantics, r.Semantics))
	}
	if e.Invariant == "" && !r.NativeHunt {
		e.Caveats = append(e.Caveats,
			"The guard's source was not available to this report, so the rule it enforces is not quoted here.")
	}
	if e.Input.Hex == "" && !e.Input.HasU64 {
		e.Caveats = append(e.Caveats, "The reproducing input was not recorded with this finding.")
	}
	if hint := strings.TrimSpace(str(r.Detail, "zero_day_hint")); hint != "" && hint != "low" {
		e.Caveats = append(e.Caveats, "Zero-day likelihood assessed as "+hint+
			"; crash-class findings still need validation against a native build before any such claim.")
	}
	return e
}

// inputPhrase names the input the way the reader will recognise it.
func (e Explanation) inputPhrase() string {
	switch {
	case e.Input.Text != "":
		return fmt.Sprintf("the input %q", e.Input.Text)
	case e.Input.HasU64:
		return fmt.Sprintf("input %s", withThousands(e.Input.AsU64))
	case e.Input.Hex != "":
		return "input 0x" + e.Input.Hex
	default:
		return "an input that was not recorded"
	}
}

// withThousands groups digits, because a customer comparing a value against a
// bound in their own source reads 16,777,217 far faster than 16777217.
func withThousands(n uint64) string {
	s := strconv.FormatUint(n, 10)
	if len(s) <= 4 {
		return s
	}
	var out []byte
	for i, c := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, c)
	}
	return string(out)
}
