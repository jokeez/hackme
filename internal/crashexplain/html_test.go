package crashexplain

import (
	"strings"
	"testing"
)

func TestHTMLEscapesSanitizerText(t *testing.T) {
	// Sanitizer output is external data: it comes from a third-party library
	// parsing attacker-chosen bytes. If it reaches a page unescaped, a finding
	// becomes stored XSS on our own report.
	raw := "==1==ERROR: AddressSanitizer: heap-buffer-overflow on address 0x60 at pc 0x1 bp 0x1 sp 0x1\n" +
		"READ of size 1 at 0x60 thread T0\n" +
		"    #0 0x1 in <script>alert(1)</script> /src/x/evil\"onload=\".c:7:1\n" +
		"0x60 is located 1 bytes to the right of 4-byte region [0x60,0x64)\n" +
		"SUMMARY: AddressSanitizer: heap-buffer-overflow /src/x/a.c:7:1 in f\n"

	out := Explain(raw, Options{SourceRoot: "/src/x"}).HTML(HTMLOptions{
		ReportOptions: ReportOptions{Target: "x", Input: []byte("<img src=x>")},
	})

	if strings.Contains(out, "<script>alert") {
		t.Fatalf("unescaped script from the trace reached the page:\n%s", out)
	}
	if strings.Contains(out, `onload="`) {
		t.Fatalf("unescaped attribute payload reached the page:\n%s", out)
	}
	if strings.Contains(out, "<img src=x>") {
		t.Fatal("unescaped input bytes reached the page")
	}
	if !strings.Contains(out, "&lt;img src=x&gt;") {
		t.Fatalf("input should appear escaped in the dump:\n%s", out)
	}
}

func TestHTMLCarriesTheFactsAndMarksTheFaultLine(t *testing.T) {
	src := strings.Repeat("filler\n", 410) + "  v = buf[idx];\n}\n"
	read := func(string) ([]byte, error) { return []byte(src), nil }

	out := Explain(heapOverflow, Options{SourceRoot: "/src/cfgpack"}).HTML(HTMLOptions{
		ReportOptions: ReportOptions{
			Target: "cfgpack", Input: []byte{0x43, 0x00, 0xff}, Trimmed: true, FullLen: 900,
			SourceRoot: "/src/cfgpack", ReadFile: read, Repro: "./h < c.bin", Context: 2,
		},
		Status: "Fixed", Commit: "957385a",
	})

	for _, want := range []string{
		`class="cx-report"`,
		`class="cx-badge is-fixed">fixed`, // CSS uppercases it for display
		"cfg_read_u32",
		"reader.c:412",
		">read, 4 bytes<",          // the access fact
		">16 bytes, overrun by 2<", // the region fact, computed not restated
		"minimised from 900",
		`class="cx-hit"`, // the faulting line is marked
		`class="cx-np"`,  // non-printable bytes are called out in the dump
		"./h &lt; c.bin", // escaped, as it must be
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	// Guard against conflating the access size with the buffer size: a 4-byte
	// read 2 bytes past a 16-byte buffer must not render as "4 bytes, overrun".
	if strings.Contains(out, "4 bytes, overrun") {
		t.Fatalf("access size rendered as the buffer size:\n%s", out)
	}
}

func TestHTMLShowsGapsAndSurvivesNoData(t *testing.T) {
	out := Explain(unsymbolized, Options{}).HTML(HTMLOptions{})
	if !strings.Contains(out, "Not established") || !strings.Contains(out, "did not symbolize") {
		t.Fatalf("gaps must stay visible in HTML:\n%s", out)
	}
	// Nothing at all must still produce valid, honest markup.
	empty := Explain("", Options{}).HTML(HTMLOptions{})
	if !strings.Contains(empty, "cx-report") || strings.Contains(empty, "<!-- crashexplain") {
		t.Fatalf("empty report should render cleanly:\n%s", empty)
	}
}

// Every box must carry min-width:0. Grid and flex children default to
// min-width:auto, which is how a long source line gives a whole page sideways
// scroll on a phone — a defect this site has shipped before.
func TestCSSNeutralisesMinContentWidth(t *testing.T) {
	for _, want := range []string{
		".cx-report *{min-width:0",
		"overflow-x:auto",
		"max-width:100%",
	} {
		if !strings.Contains(CSS, want) {
			t.Fatalf("CSS missing %q", want)
		}
	}
}
