// Package crashexplain turns a sanitizer report into something a person can act on.
//
// A raw ASAN dump answers "where did the process die" with an address. The question
// a maintainer actually has is "which function, fed what, and why does that break it".
// Every field here is lifted from the sanitizer's own text or from the checked-out
// source; nothing is inferred. When a fact is absent the field stays empty and the
// rendered report says so, because a confident guess about someone else's bug is worse
// than an honest gap.
package crashexplain

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

func frameInsideRoot(file, root string) bool {
	if strings.TrimSpace(root) == "" || strings.TrimSpace(file) == "" {
		return strings.TrimSpace(root) == ""
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	cand := file
	if !filepath.IsAbs(cand) {
		cand = filepath.Join(rootAbs, cand)
	}
	abs, err := filepath.Abs(cand)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(rootAbs, abs)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Access is the faulting memory operation ASAN reported.
type Access struct {
	Op   string `json:"op,omitempty"`   // "read" | "write"
	Size int    `json:"size,omitempty"` // bytes touched
}

// Region describes the object the access missed, as ASAN measured it.
type Region struct {
	Size     int    `json:"size,omitempty"`     // bytes in the allocation
	Offset   int    `json:"offset,omitempty"`   // distance past (or before) the object
	Relation string `json:"relation,omitempty"` // "after" | "before" | "inside" | "freed"
}

// Frame is one stack frame, already split into the parts worth showing.
type Frame struct {
	Index    int    `json:"index"`
	Function string `json:"function,omitempty"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	Col      int    `json:"col,omitempty"`
	Raw      string `json:"raw,omitempty"` // kept when the frame did not symbolize
}

// Symbolized reports whether the frame carries source coordinates.
func (f Frame) Symbolized() bool { return f.File != "" && f.Line > 0 }

// Explanation is the structured form of a crash, ready to render or serialize.
type Explanation struct {
	Kind      string  `json:"kind,omitempty"` // heap-buffer-overflow, use-after-free, ...
	Sanitizer string  `json:"sanitizer,omitempty"`
	Access    Access  `json:"access,omitempty"`
	Region    Region  `json:"region,omitempty"`
	Crash     *Frame  `json:"crash_frame,omitempty"`      // first frame in the code under test
	Allocated *Frame  `json:"allocation_frame,omitempty"` // where the object came from
	Freed     *Frame  `json:"free_frame,omitempty"`       // where it was released, for UAF
	Stack     []Frame `json:"stack,omitempty"`

	// Headline is one sentence of plain English. Empty when the report did not
	// carry enough to say anything true.
	Headline string `json:"headline,omitempty"`

	// Detail is the sanitizer's own one-line diagnosis, when it writes one.
	// UBSan's "runtime error: ..." is the whole explanation of a UB finding and
	// no derived sentence beats it, so it is quoted rather than paraphrased.
	Detail string `json:"detail,omitempty"`

	// Unknowns names what could not be determined, so a reader is never left
	// assuming a blank field means "fine".
	Unknowns []string `json:"unknowns,omitempty"`
}

var (
	reError  = regexp.MustCompile(`(?i)ERROR:\s*(AddressSanitizer|LeakSanitizer|MemorySanitizer|ThreadSanitizer|UndefinedBehaviorSanitizer):\s*([a-zA-Z0-9_-]+)`)
	reAccess = regexp.MustCompile(`(?i)\b(READ|WRITE)\s+of\s+size\s+(\d+)`)
	// "0x… is located 2 bytes to the right of 16-byte region [0x…,0x…)"
	reLocatedOut = regexp.MustCompile(`(?i)is located\s+(\d+)\s+bytes?\s+(?:to the\s+)?(right|left|after|before)\s+of\s+(\d+)-byte region`)
	// "0x… is located 4 bytes inside of 16-byte region [0x…,0x…)"
	reLocatedIn = regexp.MustCompile(`(?i)is located\s+(\d+)\s+bytes?\s+inside of\s+(\d+)-byte region`)
	reFreedSize = regexp.MustCompile(`(?i)is located\s+\d+\s+bytes?\s+inside of\s+(\d+)-byte region.*freed`)
	// "#0 0x… in parse_value /src/foo/parser.c:412:9"  — col optional, file optional
	reFrame    = regexp.MustCompile(`^\s*#(\d+)\s+0x[0-9a-fA-F]+\s+(?:in\s+(\S+)\s+)?(.*)$`)
	reFileLine = regexp.MustCompile(`^(.*?):(\d+)(?::(\d+))?$`)
	// "SUMMARY: AddressSanitizer: heap-buffer-overflow /src/f.c:412:9 in cfg_read_u32".
	// This line matters more than it looks: stored tails are truncated from the front,
	// so the banner and the first frames are often gone while SUMMARY survives — and
	// it names the real fault site, not a caller.
	reSummary  = regexp.MustCompile(`(?m)^\s*SUMMARY:\s*(\w+):\s*([a-zA-Z0-9_-]+)(?:\s+(\S+?))?(?:\s+in\s+(\S+))?\s*$`)
	reFrameIdx = regexp.MustCompile(`(?m)^\s*#(\d+)\s`)
	// "src/cutils.c:119:19: runtime error: signed integer overflow: ..."
	// Group 1 is the location when the line carries one, group 2 the message.
	// Plain UBSan output is often ONLY this line: with no symbolizer installed
	// there is no stack and no SUMMARY, so it has to stand on its own.
	reRuntimeErr = regexp.MustCompile(`(?m)^\s*(\S+?:\d+(?::\d+)?)?:?\s*runtime error:\s*(.+?)\s*$`)
)

// sanitizerName maps ASAN's banner word to a short label.
func sanitizerName(s string) string {
	switch strings.ToLower(s) {
	case "addresssanitizer":
		return "asan"
	case "leaksanitizer":
		return "lsan"
	case "memorysanitizer":
		return "msan"
	case "threadsanitizer":
		return "tsan"
	case "undefinedbehaviorsanitizer":
		return "ubsan"
	}
	return strings.ToLower(s)
}

// relTo makes a build-machine absolute path project-relative. Besides shortening
// it, this keeps the local checkout path — which contains a home directory and a
// username — out of a report that may be sent to an upstream maintainer.
func relTo(p, root string) string {
	if p == "" || root == "" {
		return p
	}
	root = strings.TrimSuffix(root, "/")
	if strings.HasPrefix(p, root+"/") {
		return p[len(root)+1:]
	}
	return p
}

// reHomePath matches an operator's home directory inside a frame line.
var reHomePath = regexp.MustCompile(`(?:/home/[^/\s:)]+|/Users/[^/\s:)]+|/root)(/[^\s:)]*)?`)

// scrubLocalPaths removes the machine an artifact was produced on from text that
// leaves it. Frame.Raw keeps the whole unparsed line, so an unsymbolized stack
// carried "/home/<user>/Desktop/…/.cache/oss-cve-bin/wren-….bin" into the
// explanation — and the explanation is attached to crash artifacts that go to an
// upstream maintainer. Only the leading home prefix goes; the rest of the line,
// including the offset and BuildId a maintainer needs, is kept.
func scrubLocalPaths(s string) string {
	if s == "" {
		return s
	}
	return reHomePath.ReplaceAllStringFunc(s, func(m string) string {
		if i := strings.Index(m, "/.cache/"); i >= 0 {
			return "<local>" + m[i:]
		}
		if i := strings.LastIndex(m, "/"); i >= 0 {
			return "<local>/" + m[i+1:]
		}
		return "<local>"
	})
}

// Options tunes which frame counts as "the code under test".
type Options struct {
	// SourceRoot, when set, marks frames whose file sits under it as the target's
	// own code. Frames outside it (libc, the sanitizer runtime, the fuzz driver)
	// are skipped when choosing the crash frame.
	SourceRoot string

	// KnownSanitizer and KnownKind carry a classification the caller already
	// holds. The stored tail is the last 800 bytes of output, so on a deep stack
	// the banner and the SUMMARY line are both cut off and nothing in the text
	// names the fault — while the pipeline has already classified it. Without
	// these, a real wren UBSan finding rendered as "the sanitizer output could
	// not be read" next to a record that said sanitizer_class=ubsan.
	KnownSanitizer string
	KnownKind      string
}

// noiseFrame reports whether a frame belongs to machinery rather than the code
// being tested. These paths are where a sanitizer trace spends its first frames.
func noiseFrame(f Frame) bool {
	hay := strings.ToLower(f.File + " " + f.Function)
	for _, s := range []string{
		"compiler-rt", "sanitizer_common", "asan_interceptors", "/llvm/",
		"libfuzzer", "fuzzerloop", "fuzzerdriver", "llvmfuzzertestoneinput",
		"__interceptor_", "__asan_", "__sanitizer_",
		"/usr/include/", "/usr/lib/", "glibc", "libc_start",
	} {
		if strings.Contains(hay, s) {
			return true
		}
	}
	return false
}

// parseFrames pulls the stack frames out of one ASAN stack block.
func parseFrames(block string) []Frame {
	var out []Frame
	for _, ln := range strings.Split(block, "\n") {
		m := reFrame.FindStringSubmatch(ln)
		if m == nil {
			continue
		}
		idx, _ := strconv.Atoi(m[1])
		f := Frame{Index: idx, Function: m[2]}
		loc := strings.TrimSpace(m[3])
		// Unsymbolized frames look like "(/tmp/hunt-a/harness+0x4c3a11)".
		if strings.HasPrefix(loc, "(") || loc == "" {
			f.Raw = loc
			out = append(out, f)
			continue
		}
		if fm := reFileLine.FindStringSubmatch(loc); fm != nil {
			f.File = strings.TrimSpace(fm[1])
			f.Line, _ = strconv.Atoi(fm[2])
			if fm[3] != "" {
				f.Col, _ = strconv.Atoi(fm[3])
			}
		} else {
			f.Raw = loc
		}
		out = append(out, f)
	}
	return out
}

// splitStacks returns the frame block for the fault, and the blocks that follow
// the "allocated by" / "freed by" markers. ASAN always prints the faulting stack
// first, then annotated ones.
func splitStacks(raw string) (fault, alloc, freed string) {
	lines := strings.Split(raw, "\n")
	cur := &fault
	for _, ln := range lines {
		low := strings.ToLower(ln)
		switch {
		case strings.Contains(low, "allocated by thread"):
			cur = &alloc
			continue
		case strings.Contains(low, "freed by thread"):
			cur = &freed
			continue
		case strings.Contains(low, "previously allocated by"):
			cur = &alloc
			continue
		case strings.HasPrefix(strings.TrimSpace(low), "summary:"):
			cur = new(string) // stop collecting
			continue
		}
		*cur += ln + "\n"
	}
	return fault, alloc, freed
}

// pick returns the first frame worth showing a human: the first one inside
// SourceRoot if we know it, otherwise the first non-machinery frame, otherwise
// the first frame at all so the report is never empty.
func pick(frames []Frame, root string) *Frame {
	if len(frames) == 0 {
		return nil
	}
	if root != "" {
		for i := range frames {
			if frames[i].File != "" && strings.HasPrefix(frames[i].File, root) && !noiseFrame(frames[i]) {
				f := frames[i]
				return &f
			}
		}
	}
	for i := range frames {
		if frames[i].Symbolized() && !noiseFrame(frames[i]) && frameInsideRoot(frames[i].File, root) {
			f := frames[i]
			return &f
		}
	}
	for i := range frames {
		if !noiseFrame(frames[i]) && frameInsideRoot(frames[i].File, root) {
			f := frames[i]
			return &f
		}
	}
	if root != "" {
		return nil
	}
	f := frames[0]
	return &f
}

// Explain parses a sanitizer report. It never returns an error: a report it
// cannot read yields an Explanation whose Unknowns say what was missing.
func Explain(raw string, opt Options) Explanation {
	e := Explanation{}
	if strings.TrimSpace(raw) == "" {
		e.Unknowns = append(e.Unknowns, "the sanitizer produced no output")
		return e
	}

	if m := reError.FindStringSubmatch(raw); m != nil {
		e.Sanitizer = sanitizerName(m[1])
		e.Kind = strings.ToLower(m[2])
	}
	sum := reSummary.FindStringSubmatch(raw)
	if e.Kind == "" && sum != nil {
		// A truncated tail loses the banner; SUMMARY carries the same two facts.
		e.Sanitizer = sanitizerName(sum[1])
		e.Kind = strings.ToLower(sum[2])
	}
	// Fall back to what the caller already knows before declaring the kind
	// unknown: an 800-byte tail of a deep stack can contain frames and nothing
	// else, while the finding record carries the classification.
	if e.Sanitizer == "" && opt.KnownSanitizer != "" {
		e.Sanitizer = sanitizerName(opt.KnownSanitizer)
	}
	if e.Kind == "" && opt.KnownKind != "" {
		e.Kind = strings.ToLower(strings.TrimSpace(opt.KnownKind))
		e.Unknowns = append(e.Unknowns,
			"the stored output was truncated past the banner and SUMMARY line; the fault kind comes "+
				"from the run's own classification, not from the text below")
	}
	if e.Kind == "" {
		e.Unknowns = append(e.Unknowns, "neither an error banner nor a SUMMARY line, so the fault kind is unknown")
	}

	if m := reAccess.FindStringSubmatch(raw); m != nil {
		e.Access.Op = strings.ToLower(m[1])
		e.Access.Size, _ = strconv.Atoi(m[2])
	}

	switch {
	case reLocatedOut.MatchString(raw):
		m := reLocatedOut.FindStringSubmatch(raw)
		e.Region.Offset, _ = strconv.Atoi(m[1])
		switch strings.ToLower(m[2]) {
		case "right", "after":
			e.Region.Relation = "after"
		default:
			e.Region.Relation = "before"
		}
		e.Region.Size, _ = strconv.Atoi(m[3])
	case reLocatedIn.MatchString(raw):
		m := reLocatedIn.FindStringSubmatch(raw)
		e.Region.Offset, _ = strconv.Atoi(m[1])
		e.Region.Size, _ = strconv.Atoi(m[2])
		e.Region.Relation = "inside"
	}
	if strings.Contains(strings.ToLower(raw), "freed by thread") {
		if e.Region.Relation == "" || e.Region.Relation == "inside" {
			e.Region.Relation = "freed"
		}
		if e.Region.Size == 0 {
			if m := reFreedSize.FindStringSubmatch(raw); m != nil {
				e.Region.Size, _ = strconv.Atoi(m[1])
			}
		}
	}

	faultBlk, allocBlk, freedBlk := splitStacks(raw)
	e.Stack = parseFrames(faultBlk)
	e.Allocated = pick(parseFrames(allocBlk), opt.SourceRoot)
	e.Freed = pick(parseFrames(freedBlk), opt.SourceRoot)

	// A tail cut from the front keeps the deepest frames and drops the fault itself.
	// Presenting the earliest surviving frame as "where the bug is" would name a
	// caller, so detect the cut and prefer SUMMARY's own fault location.
	truncated := false
	if idx := reFrameIdx.FindAllStringSubmatch(raw, -1); len(idx) > 0 {
		low := -1
		for _, m := range idx {
			n, _ := strconv.Atoi(m[1])
			if low < 0 || n < low {
				low = n
			}
		}
		truncated = low > 0
	}

	e.Crash = pick(e.Stack, opt.SourceRoot)
	if sum != nil && sum[3] != "" {
		if fm := reFileLine.FindStringSubmatch(sum[3]); fm != nil {
			sf := Frame{File: strings.TrimSpace(fm[1]), Function: sum[4]}
			sf.Line, _ = strconv.Atoi(fm[2])
			if fm[3] != "" {
				sf.Col, _ = strconv.Atoi(fm[3])
			}
			// Trust SUMMARY over a surviving caller frame, and when nothing symbolized.
			if truncated || e.Crash == nil || !e.Crash.Symbolized() {
				e.Crash = &sf
			}
		}
	}
	if truncated && e.Crash == nil {
		e.Unknowns = append(e.Unknowns,
			"the sanitizer output was truncated before the faulting frame, so the fault site is not in this report")
	}

	// Keep the local checkout path out of the finding.
	for i := range e.Stack {
		e.Stack[i].File = relTo(e.Stack[i].File, opt.SourceRoot)
		e.Stack[i].Raw = scrubLocalPaths(e.Stack[i].Raw)
	}
	for _, f := range []*Frame{e.Crash, e.Allocated, e.Freed} {
		if f != nil {
			f.File = relTo(f.File, opt.SourceRoot)
			f.Raw = scrubLocalPaths(f.Raw)
		}
	}

	if e.Crash == nil {
		// "No stack frames" and "frames with no symbols" are different answers for
		// whoever has to act on this. Raw frame lines still carry addresses and a
		// BuildId, which a maintainer can symbolize themselves; saying there are
		// none tells them not to bother.
		if n := len(reFrameIdx.FindAllStringIndex(raw, -1)); n > 0 {
			e.Unknowns = append(e.Unknowns, fmt.Sprintf(
				"%d stack frames are present but none carry a file or function — addresses and BuildId "+
					"are in the raw output below and can be symbolized against the same build", n))
		} else {
			e.Unknowns = append(e.Unknowns, "no stack frames in the report")
		}
	} else if !e.Crash.Symbolized() {
		e.Unknowns = append(e.Unknowns,
			"the stack did not symbolize, so there is no function or line — rebuild the target with -g and llvm-symbolizer on PATH")
	}
	if m := reRuntimeErr.FindStringSubmatch(raw); m != nil {
		e.Detail = strings.TrimSpace(m[2])
		// UBSan names neither itself nor the fault kind on this line, but the line
		// only exists because UBSan printed it.
		if e.Sanitizer == "" {
			e.Sanitizer = "ubsan"
		}
		if e.Kind == "" {
			e.Kind = "undefined-behavior"
			// This was counted as a gap a moment ago; it no longer is.
			e.Unknowns = dropUnknown(e.Unknowns, "fault kind is unknown")
		}
		if m[1] != "" && (e.Crash == nil || !e.Crash.Symbolized()) {
			if fm := reFileLine.FindStringSubmatch(m[1]); fm != nil {
				rf := Frame{File: strings.TrimSpace(fm[1])}
				rf.Line, _ = strconv.Atoi(fm[2])
				if fm[3] != "" {
					rf.Col, _ = strconv.Atoi(fm[3])
				}
				rf.File = relTo(rf.File, opt.SourceRoot)
				e.Crash = &rf
			}
		}
	}
	// Only a memory error has a read/write to be missing. UBSan and leaks do not,
	// and listing it for them turns the honest-gaps section into noise.
	if e.Access.Op == "" && memoryFault(e.Kind) {
		e.Unknowns = append(e.Unknowns, "the report did not say whether the access was a read or a write")
	}

	e.Headline = headline(e)
	return e
}

// headline writes one sentence from the facts that are present. Each clause is
// added only when its inputs exist, so the sentence degrades instead of lying.
func headline(e Explanation) string {
	if e.Kind == "" {
		return ""
	}
	kind := strings.ReplaceAll(e.Kind, "-", " ")
	phrase := kindPhrase(e.Kind)

	var where string
	if e.Crash != nil && e.Crash.Function != "" {
		where = " in " + e.Crash.Function
		if e.Crash.Symbolized() {
			where += fmt.Sprintf(" (%s:%d)", shortPath(e.Crash.File), e.Crash.Line)
		}
	}

	var what string
	switch {
	case e.Region.Relation == "freed":
		what = "touches memory that was already freed"
		if e.Access.Op != "" && e.Access.Size > 0 {
			what = fmt.Sprintf("%ss %d byte%s of memory that was already freed",
				e.Access.Op, e.Access.Size, plural(e.Access.Size))
		}
	case e.Region.Relation == "after" && e.Region.Size > 0:
		what = fmt.Sprintf("runs %d byte%s past the end of a %d-byte buffer",
			e.Region.Offset, plural(e.Region.Offset), e.Region.Size)
		if e.Access.Op != "" && e.Access.Size > 0 {
			what = fmt.Sprintf("%ss %d byte%s starting %d byte%s past the end of a %d-byte buffer",
				e.Access.Op, e.Access.Size, plural(e.Access.Size),
				e.Region.Offset, plural(e.Region.Offset), e.Region.Size)
		}
	case e.Region.Relation == "before" && e.Region.Size > 0:
		what = fmt.Sprintf("reaches %d byte%s before the start of a %d-byte buffer",
			e.Region.Offset, plural(e.Region.Offset), e.Region.Size)
	case e.Access.Op != "" && e.Access.Size > 0:
		what = fmt.Sprintf("%ss %d byte%s out of bounds", e.Access.Op, e.Access.Size, plural(e.Access.Size))
	}

	if what == "" {
		if e.Detail != "" {
			// The sanitizer said it better than a template can.
			return fmt.Sprintf("%s%s: %s.", upperFirst(phrase), where, e.Detail)
		}
		if where == "" {
			return fmt.Sprintf("The target hit %s.", phrase)
		}
		return fmt.Sprintf("The target hit %s%s.", phrase, where)
	}
	return fmt.Sprintf("The code%s %s (%s).", where, what, kind)
}

// dropUnknown removes a gap that a later, better source has since filled.
func dropUnknown(list []string, substr string) []string {
	out := list[:0]
	for _, u := range list {
		if !strings.Contains(u, substr) {
			out = append(out, u)
		}
	}
	return out
}

// memoryFault reports whether the kind is an out-of-bounds or lifetime error,
// the only family where a read/write and a region size exist to be reported.
func memoryFault(kind string) bool {
	for _, s := range []string{"overflow", "use-after", "double-free", "out-of-bounds", "invalid-free", "wild"} {
		if strings.Contains(kind, s) {
			return true
		}
	}
	return false
}

// kindPhrase writes the fault kind as English prose. "undefined-behavior" and
// the leak kinds are mass nouns and take no article.
func kindPhrase(kind string) string {
	k := strings.ReplaceAll(kind, "-", " ")
	switch {
	case strings.Contains(k, "undefined behavior"), strings.Contains(k, "leak"),
		strings.Contains(k, "data race"), strings.Contains(k, "uninitialized"):
		return k
	}
	if k == "" {
		return k
	}
	if strings.ContainsRune("aeiou", rune(k[0])) {
		return "an " + k
	}
	return "a " + k
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// shortPath trims a build-machine prefix so the reader sees the project-relative
// path they would open, not /tmp/hunt-xxxx/clone/....
func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func shortPath(p string) string {
	for _, marker := range []string{"/src/", "/clone/", "/source/"} {
		if i := strings.LastIndex(p, marker); i >= 0 {
			return p[i+len(marker):]
		}
	}
	return p
}
