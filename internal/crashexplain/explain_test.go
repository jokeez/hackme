package crashexplain

import (
	"strings"
	"testing"
)

const heapOverflow = `=================================================================
==17==ERROR: AddressSanitizer: heap-buffer-overflow on address 0x602000000014 at pc 0x0000004f1a2b bp 0x7ffd sp 0x7ffd
READ of size 4 at 0x602000000014 thread T0
    #0 0x4f1a2a in cfg_read_u32 /src/cfgpack/reader.c:412:9
    #1 0x4f0b11 in cfg_parse_section /src/cfgpack/parse.c:88:5
    #2 0x4e9c01 in LLVMFuzzerTestOneInput /src/harness.c:21:3
    #3 0x7f0 in __libc_start_main /usr/lib/libc.so:0

0x602000000014 is located 2 bytes to the right of 16-byte region [0x602000000000,0x602000000010)
allocated by thread T0 here:
    #0 0x49d2b1 in malloc /llvm/compiler-rt/lib/asan/asan_malloc_linux.cpp:69:3
    #1 0x4f0a04 in cfg_alloc_section /src/cfgpack/parse.c:61:16

SUMMARY: AddressSanitizer: heap-buffer-overflow /src/cfgpack/reader.c:412:9 in cfg_read_u32
`

const useAfterFree = `==22==ERROR: AddressSanitizer: heap-use-after-free on address 0x603000000040 at pc 0x51 bp 0x7f sp 0x7f
WRITE of size 1 at 0x603000000040 thread T0
    #0 0x51aa in node_release /src/lz4/node.c:140:7

0x603000000040 is located 0 bytes inside of 24-byte region [0x603000000040,0x603000000058)
freed by thread T0 here:
    #0 0x49d in free /llvm/compiler-rt/lib/asan/asan_malloc_linux.cpp:52:3
    #1 0x5190 in node_drop /src/lz4/node.c:118:3

previously allocated by thread T0 here:
    #0 0x49e in malloc /llvm/compiler-rt/lib/asan/asan_malloc_linux.cpp:69:3
    #1 0x5171 in node_new /src/lz4/node.c:95:12

SUMMARY: AddressSanitizer: heap-use-after-free /src/lz4/node.c:140:7 in node_release
`

const unsymbolized = `==99==ERROR: AddressSanitizer: stack-buffer-overflow on address 0x7afb73300020
READ of size 1 at 0x7afb73300020 thread T0
    #0 0x555555551233 (/tmp/hunt-a/harness+0x4c3a11)
SUMMARY: AddressSanitizer: stack-buffer-overflow in memset
`

func TestHeapOverflowNamesFunctionAndCause(t *testing.T) {
	e := Explain(heapOverflow, Options{SourceRoot: "/src/cfgpack"})

	if e.Kind != "heap-buffer-overflow" || e.Sanitizer != "asan" {
		t.Fatalf("kind/sanitizer: %q %q", e.Kind, e.Sanitizer)
	}
	if e.Access.Op != "read" || e.Access.Size != 4 {
		t.Fatalf("access: %+v", e.Access)
	}
	if e.Region.Size != 16 || e.Region.Offset != 2 || e.Region.Relation != "after" {
		t.Fatalf("region: %+v", e.Region)
	}
	// The crash frame must be the target's code, not the harness or libc.
	if e.Crash == nil || e.Crash.Function != "cfg_read_u32" || e.Crash.Line != 412 {
		t.Fatalf("crash frame: %+v", e.Crash)
	}
	// Allocation site must skip ASAN's own malloc interceptor.
	if e.Allocated == nil || e.Allocated.Function != "cfg_alloc_section" {
		t.Fatalf("allocation frame: %+v", e.Allocated)
	}
	for _, want := range []string{"cfg_read_u32", "reader.c:412", "4 bytes", "2 bytes past", "16-byte"} {
		if !strings.Contains(e.Headline, want) {
			t.Fatalf("headline %q missing %q", e.Headline, want)
		}
	}
}

func TestUseAfterFreeReportsBothSites(t *testing.T) {
	e := Explain(useAfterFree, Options{SourceRoot: "/src/lz4"})

	if e.Region.Relation != "freed" {
		t.Fatalf("relation: %q", e.Region.Relation)
	}
	if e.Crash == nil || e.Crash.Function != "node_release" {
		t.Fatalf("crash frame: %+v", e.Crash)
	}
	if e.Freed == nil || e.Freed.Function != "node_drop" {
		t.Fatalf("free frame: %+v", e.Freed)
	}
	if e.Allocated == nil || e.Allocated.Function != "node_new" {
		t.Fatalf("alloc frame: %+v", e.Allocated)
	}
	if !strings.Contains(e.Headline, "writes 1 byte of memory that was already freed") {
		t.Fatalf("headline: %q", e.Headline)
	}
}

// A trace with no symbols must say so rather than present a blank as a fact.
func TestUnsymbolizedIsDeclaredNotGuessed(t *testing.T) {
	e := Explain(unsymbolized, Options{})
	if e.Kind != "stack-buffer-overflow" {
		t.Fatalf("kind: %q", e.Kind)
	}
	if e.Crash != nil && e.Crash.Symbolized() {
		t.Fatalf("nothing should symbolize here: %+v", e.Crash)
	}
	joined := strings.Join(e.Unknowns, " ")
	if !strings.Contains(joined, "did not symbolize") {
		t.Fatalf("unknowns should flag the missing symbols, got %v", e.Unknowns)
	}
	if strings.Contains(e.Report(ReportOptions{}), "at :0") {
		t.Fatal("report must not print an empty file:line pair")
	}
}

func TestEmptyInputIsNotAnError(t *testing.T) {
	e := Explain("", Options{})
	if e.Headline != "" {
		t.Fatalf("no output must not produce a headline, got %q", e.Headline)
	}
	if len(e.Unknowns) == 0 {
		t.Fatal("empty report should record why it is empty")
	}
	if out := e.Report(ReportOptions{}); !strings.Contains(out, "could not be read") {
		t.Fatalf("report should admit it read nothing:\n%s", out)
	}
}

func TestReportShowsSourceAndInput(t *testing.T) {
	src := "line1\nline2\n" + strings.Repeat("x\n", 408) + "  v = buf[idx];\nafter\n"
	read := func(p string) ([]byte, error) {
		// Frame paths are stored project-relative; the renderer rejoins SourceRoot.
		if p != "/src/cfgpack/reader.c" {
			t.Fatalf("unexpected read of %q", p)
		}
		return []byte(src), nil
	}
	e := Explain(heapOverflow, Options{SourceRoot: "/src/cfgpack"})
	out := e.Report(ReportOptions{
		Target:     "cfgpack",
		Repo:       "https://example.invalid/cfgpack",
		Input:      []byte("key=\x00\xff\xfe long"),
		Trimmed:    true,
		FullLen:    900,
		Repro:      "./harness < case.bin",
		SourceRoot: "/src/cfgpack",
		ReadFile:   read,
	})

	for _, want := range []string{
		"cfgpack",
		"cfg_read_u32 at reader.c:412:9",
		"> ",            // the faulting line is marked
		"v = buf[idx];", // and it is the right line
		"Why",
		"came from the input rather than from the allocation",
		"allocated in cfg_alloc_section",
		"minimised from 900",
		"./harness < case.bin",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("report missing %q:\n%s", want, out)
		}
	}
}

func TestInputViewPicksTextOrHex(t *testing.T) {
	if got := InputView([]byte("name = value\n")); !strings.Contains(got, "as text:") {
		t.Fatalf("printable input should render as text: %q", got)
	}
	if got := InputView([]byte("name\ttab")); !strings.Contains(got, `\t`) {
		t.Fatalf("control characters must stay visible: %q", got)
	}
	bin := []byte{0x00, 0x01, 0x02, 0xff, 0xfe, 'A'}
	got := InputView(bin)
	if !strings.Contains(got, "00000000") || !strings.Contains(got, "|.....A|") {
		t.Fatalf("binary input should hexdump with an ascii gutter: %q", got)
	}
	if got := InputView(nil); got != "(empty input)" {
		t.Fatalf("empty: %q", got)
	}
}

// The harness frame and libc must never be chosen as "where the bug is", even
// when they are the only symbolized frames before the target's own code.
func TestHarnessAndLibcFramesAreSkipped(t *testing.T) {
	e := Explain(heapOverflow, Options{})
	if e.Crash == nil || e.Crash.Function != "cfg_read_u32" {
		t.Fatalf("without SourceRoot it should still skip machinery, got %+v", e.Crash)
	}
	if e.Allocated == nil || strings.Contains(e.Allocated.File, "compiler-rt") {
		t.Fatalf("allocation frame should skip asan's malloc, got %+v", e.Allocated)
	}
}

// A stored tail is cut from the front: the banner and the faulting frames are
// gone, the deepest callers survive. Naming the earliest surviving frame as the
// bug site would point a maintainer at a caller thirty frames away, so SUMMARY
// — which survives the cut and names the real site — must win.
func TestTruncatedTailUsesSummaryNotASurvivingCaller(t *testing.T) {
	tail := strings.Join([]string{
		"37319:11",
		"    #10 0x5eb in JS_EvalThis /clones/quickjs/quickjs.c:37352:11",
		"    #11 0x5eb in JS_Eval /clones/quickjs/quickjs.c:37360:12",
		"SUMMARY: UndefinedBehaviorSanitizer: undefined-behavior /clones/quickjs/cutils.c:119:19",
	}, "\n")

	e := Explain(tail, Options{SourceRoot: "/clones/quickjs"})

	if e.Kind != "undefined-behavior" || e.Sanitizer != "ubsan" {
		t.Fatalf("SUMMARY should supply kind and sanitizer: %q %q", e.Kind, e.Sanitizer)
	}
	if e.Crash == nil || e.Crash.File != "cutils.c" || e.Crash.Line != 119 {
		t.Fatalf("fault site should come from SUMMARY, got %+v", e.Crash)
	}
	if e.Crash.Function == "JS_EvalThis" {
		t.Fatal("a surviving caller was presented as the fault site")
	}
	// Local checkout paths must not travel with the finding.
	for _, f := range e.Stack {
		if strings.Contains(f.File, "/clones/") {
			t.Fatalf("frame kept an absolute checkout path: %q", f.File)
		}
	}
	// UBSan has no read/write, so that must not be listed as a gap.
	if strings.Contains(strings.Join(e.Unknowns, " "), "read or a write") {
		t.Fatalf("read/write gap is meaningless for ubsan: %v", e.Unknowns)
	}
	if strings.Contains(e.Headline, "a undefined") {
		t.Fatalf("headline grammar: %q", e.Headline)
	}
}

// When the sanitizer states the cause itself, quote it instead of deriving a
// weaker sentence from the kind alone.
func TestRuntimeErrorLineIsQuoted(t *testing.T) {
	raw := strings.Join([]string{
		"/clones/cfgpack/msgpack.c:294:16: runtime error: left shift of 7 by 8 places cannot be represented in type 'int64_t'",
		"    #0 0x4f1 in cfgpack_msgpack_decode_int64 /clones/cfgpack/msgpack.c:294:16",
		"SUMMARY: UndefinedBehaviorSanitizer: undefined-behavior /clones/cfgpack/msgpack.c:294:16 in cfgpack_msgpack_decode_int64",
	}, "\n")

	e := Explain(raw, Options{SourceRoot: "/clones/cfgpack"})
	if !strings.Contains(e.Detail, "left shift of 7 by 8 places") {
		t.Fatalf("detail: %q", e.Detail)
	}
	if !strings.Contains(e.Headline, "left shift") ||
		!strings.Contains(e.Headline, "cfgpack_msgpack_decode_int64") {
		t.Fatalf("headline should carry the sanitizer's own words and the function: %q", e.Headline)
	}
}

// Fuzzer input is rarely valid UTF-8. Ranging over a string would decode it and
// yield U+FFFD, so the rendered input would not be the input — a maintainer who
// copies it back gets different bytes and no crash. Found on a real libucl
// finding, where a 0xed byte printed as a replacement character.
func TestTextInputRenderingIsLossless(t *testing.T) {
	in := []byte("key: v\xedlue\n")
	got := InputView(in)

	if strings.ContainsRune(got, '�') {
		t.Fatalf("input rendering lost a byte to U+FFFD: %q", got)
	}
	if !strings.Contains(got, `v\xedlue`) {
		t.Fatalf("the invalid byte should be escaped, got %q", got)
	}
	// A backslash in the input must not be confusable with an escape we added.
	if !strings.Contains(InputView([]byte(`a\xff`)), `a\\xff`) {
		t.Fatalf("literal backslash must be escaped: %q", InputView([]byte(`a\xff`)))
	}
}

// With no llvm-symbolizer installed — the common case on a plain machine — UBSan
// prints one line and nothing else: no banner, no frames, no SUMMARY. That line
// has to carry the whole finding on its own.
func TestBareUBSanLineStandsAlone(t *testing.T) {
	raw := "/clones/cfgpack/src/msgpack.c:294:24: runtime error: " +
		"left shift of 56199766575023060 by 8 places cannot be represented in type 'int64_t' (aka 'long')\n"

	e := Explain(raw, Options{SourceRoot: "/clones/cfgpack"})

	if e.Sanitizer != "ubsan" || e.Kind != "undefined-behavior" {
		t.Fatalf("a runtime error line implies ubsan: %q %q", e.Sanitizer, e.Kind)
	}
	if e.Crash == nil || e.Crash.File != "src/msgpack.c" || e.Crash.Line != 294 || e.Crash.Col != 24 {
		t.Fatalf("location should come from the line itself: %+v", e.Crash)
	}
	if !strings.Contains(e.Headline, "left shift of 56199766575023060") {
		t.Fatalf("headline: %q", e.Headline)
	}
	for _, u := range e.Unknowns {
		if strings.Contains(u, "fault kind is unknown") {
			t.Fatalf("kind was established, it must not still be listed as a gap: %v", e.Unknowns)
		}
	}
}

// The stored tail is the last 800 bytes of output. On a deep stack that window
// holds frames and nothing else — no banner, no SUMMARY — while the finding
// record already carries the classification. A real wren UBSan finding rendered
// as "the sanitizer output could not be read" next to sanitizer_class=ubsan.
func TestKnownClassificationFillsATruncatedTail(t *testing.T) {
	framesOnly := `    #8 0x5ca200441a25  (/home/x/.cache/oss-cve-bin/wren.bin+0x158a25)
    #9 0x729ec322a1c9  (/lib/x86_64-linux-gnu/libc.so.6+0x2a1c9)
    #10 0x72`

	bare := Explain(framesOnly, Options{})
	if bare.Kind != "" {
		t.Fatalf("precondition: the text alone should not name a kind, got %q", bare.Kind)
	}

	e := Explain(framesOnly, Options{
		KnownSanitizer: "SUMMARY: UndefinedBehaviorSanitizer",
		KnownKind:      "misaligned-pointer-use",
	})
	if e.Kind != "misaligned-pointer-use" {
		t.Fatalf("kind should come from the caller: %q", e.Kind)
	}
	if !strings.Contains(strings.ToLower(e.Sanitizer), "undefinedbehavior") {
		t.Fatalf("sanitizer should come from the caller: %q", e.Sanitizer)
	}
	// Where the fact came from must be stated — it is not in the text below it.
	var said bool
	for _, u := range e.Unknowns {
		if strings.Contains(u, "run's own classification") {
			said = true
		}
	}
	if !said {
		t.Fatalf("provenance of the kind must be declared: %v", e.Unknowns)
	}
	// And it must not also claim the kind is unknown.
	for _, u := range e.Unknowns {
		if strings.Contains(u, "fault kind is unknown") {
			t.Fatalf("contradictory unknown kept: %v", e.Unknowns)
		}
	}
}

// A caller that hands Explain a classification line instead of the sanitizer
// output gets an empty report. internal/fuzzupstream did exactly that — it
// passed info.Raw ("SUMMARY: UndefinedBehaviorSanitizer", 35 characters) while
// the stack sat in the adjacent tail field — so every upstream crash report read
// "the sanitizer output could not be read". This pins the difference.
func TestClassificationLineAloneExplainsNothing(t *testing.T) {
	justTheLabel := Explain("SUMMARY: UndefinedBehaviorSanitizer", Options{})
	if justTheLabel.Crash != nil {
		t.Fatalf("a bare label cannot yield a fault site: %+v", justTheLabel.Crash)
	}

	realOutput := `    #0 0x4f1a2b in wrenCompile /src/wren/src/vm/wren_compiler.c:963:47
    #1 0x4f2c3d in wrenInterpret /src/wren/src/vm/wren_vm.c:1204:9`
	full := Explain(realOutput, Options{
		SourceRoot:     "/src/wren",
		KnownSanitizer: "SUMMARY: UndefinedBehaviorSanitizer",
		KnownKind:      "null-deref",
	})
	if full.Crash == nil || full.Crash.File != "src/vm/wren_compiler.c" || full.Crash.Line != 963 {
		t.Fatalf("the output should name the fault site: %+v", full.Crash)
	}
	if full.Crash.Function != "wrenCompile" {
		t.Fatalf("function: %q", full.Crash.Function)
	}
	if full.Kind != "null-deref" {
		t.Fatalf("kind should come from the caller's classification: %q", full.Kind)
	}
}

// An explanation is attached to crash artifacts that go to upstream maintainers,
// so it must not carry the machine it was produced on. Frame.File was already
// relativised; Frame.Raw kept the whole line and leaked the operator's home.
func TestFrameRawDoesNotCarryTheOperatorsHome(t *testing.T) {
	out := `    #5 0x62831620fa25  (/home/kapa/Desktop/HackMe/.cache/oss-cve-bin/wren-bf663.bin+0x158a25) (BuildId: 97cff889)
    #6 0x62831620fb11  (/Users/someone/work/build/t.bin+0x1234) (BuildId: deadbeef)`

	e := Explain(out, Options{})
	for _, f := range e.Stack {
		if strings.Contains(f.Raw, "/home/") || strings.Contains(f.Raw, "/Users/") {
			t.Fatalf("operator path survived: %q", f.Raw)
		}
	}
	joined := ""
	for _, f := range e.Stack {
		joined += f.Raw + "\n"
	}
	// What a maintainer actually needs must survive: the offset and the BuildId.
	for _, keep := range []string{"+0x158a25", "BuildId: 97cff889", "wren-bf663.bin"} {
		if !strings.Contains(joined, keep) {
			t.Fatalf("scrubbing removed something useful (%s): %q", keep, joined)
		}
	}
}
