package crashexplain

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ReportOptions carries the context the parsed sanitizer text does not have.
type ReportOptions struct {
	Target  string // target id, e.g. "cfgpack"
	Repo    string // upstream repo url
	Input   []byte // the bytes that reproduce
	Trimmed bool   // true when Input is a minimised form of a larger case
	FullLen int    // original length before trimming, 0 when not trimmed
	Repro   string // command a reader can paste; optional
	Context int    // source lines either side of the fault; 0 means 3

	// SourceRoot is the checkout the frame paths were made relative to. It is
	// needed to read the snippet back off disk, and is never printed.
	SourceRoot string
	ReadFile   func(string) ([]byte, error)
}

const maxHexDump = 256

// printableRatio reports what share of the bytes are plain readable text.
func printableRatio(b []byte) float64 {
	if len(b) == 0 {
		return 0
	}
	n := 0
	for _, c := range b {
		if c == '\n' || c == '\r' || c == '\t' || (c >= 0x20 && c < 0x7f) {
			n++
		}
	}
	return float64(n) / float64(len(b))
}

// InputView renders the reproducing bytes the way a person reads them: as text
// when they are text, as a hexdump with an ASCII gutter otherwise. Long inputs
// are cut, and the cut is stated rather than silent.
func InputView(b []byte) string {
	if len(b) == 0 {
		return "(empty input)"
	}
	var sb strings.Builder
	if printableRatio(b) > 0.85 {
		shown := b
		cut := false
		if len(shown) > maxHexDump*2 {
			shown, cut = shown[:maxHexDump*2], true
		}
		sb.WriteString("as text:\n")
		for _, ln := range strings.Split(string(shown), "\n") {
			sb.WriteString("    " + visible(ln) + "\n")
		}
		if cut {
			fmt.Fprintf(&sb, "    … %d more bytes\n", len(b)-len(shown))
		}
		return strings.TrimRight(sb.String(), "\n")
	}

	shown := b
	cut := false
	if len(shown) > maxHexDump {
		shown, cut = shown[:maxHexDump], true
	}
	for off := 0; off < len(shown); off += 16 {
		end := off + 16
		if end > len(shown) {
			end = len(shown)
		}
		row := shown[off:end]
		var hex, asc strings.Builder
		for i := 0; i < 16; i++ {
			if i < len(row) {
				fmt.Fprintf(&hex, "%02x ", row[i])
				if row[i] >= 0x20 && row[i] < 0x7f {
					asc.WriteByte(row[i])
				} else {
					asc.WriteByte('.')
				}
			} else {
				hex.WriteString("   ")
			}
			if i == 7 {
				hex.WriteByte(' ')
			}
		}
		fmt.Fprintf(&sb, "    %08x  %s |%s|\n", off, hex.String(), asc.String())
	}
	if cut {
		fmt.Fprintf(&sb, "    … %d more bytes\n", len(b)-len(shown))
	}
	return strings.TrimRight(sb.String(), "\n")
}

// visible escapes every byte that is not printable ASCII.
//
// It walks bytes, not runes, on purpose. Ranging over a string decodes UTF-8 and
// yields U+FFFD for any byte that is not valid UTF-8 — and fuzzer input usually
// is not. That would print "v\ufffdlue" for a 0xed byte, losing the one detail
// that matters: a maintainer who copies the input back has to get the same bytes
// or the crash does not reproduce. Escaped, the rendering stays lossless.
func visible(s string) string {
	var sb strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\t':
			sb.WriteString("\\t")
		case c == '\r':
			sb.WriteString("\\r")
		case c == '\\':
			sb.WriteString("\\\\")
		case c >= 0x20 && c < 0x7f:
			sb.WriteByte(c)
		default:
			fmt.Fprintf(&sb, "\\x%02x", c)
		}
	}
	return sb.String()
}

// SourceSnippet returns the lines around a fault with the faulting one marked.
// A file it cannot open yields an empty string: a missing snippet is a gap in
// the report, not a reason to fail it.
func SourceSnippet(path string, line, ctx int, read func(string) ([]byte, error)) string {
	if path == "" || line <= 0 {
		return ""
	}
	if ctx <= 0 {
		ctx = 3
	}
	if read == nil {
		read = os.ReadFile
	}
	data, err := read(path)
	if err != nil {
		return ""
	}
	var lines []string
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if line > len(lines) {
		return ""
	}
	lo, hi := line-ctx, line+ctx
	if lo < 1 {
		lo = 1
	}
	if hi > len(lines) {
		hi = len(lines)
	}
	var sb strings.Builder
	for i := lo; i <= hi; i++ {
		mark := "  "
		if i == line {
			mark = "> "
		}
		fmt.Fprintf(&sb, "  %s%5d | %s\n", mark, i, lines[i-1])
	}
	return strings.TrimRight(sb.String(), "\n")
}

// Report renders the explanation as the brief a maintainer would want in an
// issue: what broke, where, on what input, and how to see it again.
func (e Explanation) Report(opt ReportOptions) string {
	var sb strings.Builder

	title := e.Headline
	if title == "" {
		title = "A crash was reproduced, but the sanitizer output could not be read."
	}
	sb.WriteString(title + "\n")

	if opt.Target != "" {
		fmt.Fprintf(&sb, "\nTarget: %s", opt.Target)
		if opt.Repo != "" {
			fmt.Fprintf(&sb, "  (%s)", opt.Repo)
		}
		sb.WriteString("\n")
	}

	// Where
	if e.Crash != nil {
		sb.WriteString("\nWhere\n")
		switch {
		case e.Crash.Symbolized():
			fmt.Fprintf(&sb, "  %s at %s:%d", nonEmpty(e.Crash.Function, "(unnamed function)"),
				shortPath(e.Crash.File), e.Crash.Line)
			if e.Crash.Col > 0 {
				fmt.Fprintf(&sb, ":%d", e.Crash.Col)
			}
			sb.WriteString("\n")
		case e.Crash.Function != "":
			fmt.Fprintf(&sb, "  %s (no source line — target built without -g)\n", e.Crash.Function)
		default:
			fmt.Fprintf(&sb, "  %s\n", nonEmpty(e.Crash.Raw, "(unsymbolized frame)"))
		}
		if snip := SourceSnippet(resolve(e.Crash.File, opt.SourceRoot), e.Crash.Line, opt.Context, opt.ReadFile); snip != "" {
			sb.WriteString(snip + "\n")
		}
	}

	// Why
	if why := e.why(); why != "" {
		sb.WriteString("\nWhy\n  " + why + "\n")
	}
	if e.Allocated != nil && e.Allocated.Symbolized() {
		fmt.Fprintf(&sb, "  The buffer was allocated in %s at %s:%d.\n",
			nonEmpty(e.Allocated.Function, "an unnamed function"),
			shortPath(e.Allocated.File), e.Allocated.Line)
	}
	if e.Freed != nil && e.Freed.Symbolized() {
		fmt.Fprintf(&sb, "  It was freed in %s at %s:%d.\n",
			nonEmpty(e.Freed.Function, "an unnamed function"),
			shortPath(e.Freed.File), e.Freed.Line)
	}

	// Input
	if len(opt.Input) > 0 {
		fmt.Fprintf(&sb, "\nInput (%d byte%s", len(opt.Input), plural(len(opt.Input)))
		if opt.Trimmed && opt.FullLen > len(opt.Input) {
			fmt.Fprintf(&sb, ", minimised from %d", opt.FullLen)
		}
		sb.WriteString(")\n")
		sb.WriteString(InputView(opt.Input) + "\n")
	}

	if opt.Repro != "" {
		sb.WriteString("\nReproduce\n  " + opt.Repro + "\n")
	}

	if len(e.Unknowns) > 0 {
		sb.WriteString("\nNot established\n")
		for _, u := range e.Unknowns {
			sb.WriteString("  - " + u + "\n")
		}
	}
	return sb.String()
}

// why expands the memory facts into a sentence of cause, not just measurement.
func (e Explanation) why() string {
	switch e.Region.Relation {
	case "after":
		if e.Region.Size > 0 {
			return fmt.Sprintf(
				"The buffer holds %d byte%s. The access starts %d byte%s past its end, so the "+
					"length used to index it came from the input rather than from the allocation.",
				e.Region.Size, plural(e.Region.Size), e.Region.Offset, plural(e.Region.Offset))
		}
	case "before":
		if e.Region.Size > 0 {
			return fmt.Sprintf(
				"The access lands %d byte%s before a %d-byte buffer, which means an index went "+
					"negative or a pointer was walked backwards past its start.",
				e.Region.Offset, plural(e.Region.Offset), e.Region.Size)
		}
	case "freed":
		return "The memory was released before this access, so the pointer outlived the object it pointed at."
	case "inside":
		if e.Access.Op != "" {
			return fmt.Sprintf(
				"The access is inside a %d-byte region but the sanitizer still rejected it; "+
					"check the shadow state in the raw report.", e.Region.Size)
		}
	}
	if e.Kind != "" && e.Access.Op != "" && e.Access.Size > 0 {
		return fmt.Sprintf("The %s is a %d-byte %s the sanitizer judged out of bounds.",
			strings.ReplaceAll(e.Kind, "-", " "), e.Access.Size, e.Access.Op)
	}
	return ""
}

// resolve turns a frame path into one on disk only when it stays inside root.
// Absolute paths and ../ joins that leave the checkout are refused, so a
// sanitizer frame cannot quote an operator file into the disclosure brief.
func resolve(p, root string) string {
	if p == "" || root == "" {
		return ""
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return ""
	}
	cand := p
	if !filepath.IsAbs(cand) {
		cand = filepath.Join(rootAbs, cand)
	}
	abs, err := filepath.Abs(cand)
	if err != nil {
		return ""
	}
	rel, err := filepath.Rel(rootAbs, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	return abs
}

func nonEmpty(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}
