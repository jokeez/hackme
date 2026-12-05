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
	"regexp"
	"strconv"
	"strings"
)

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

// Options tunes which frame counts as "the code under test".
type Options struct {
	// SourceRoot, when set, marks frames whose file sits under it as the target's
	// own code. Frames outside it (libc, the sanitizer runtime, the fuzz driver)
	// are skipped when choosing the crash frame.
	SourceRoot string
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
		if frames[i].Symbolized() && !noiseFrame(frames[i]) {
			f := frames[i]
			return &f
		}
	}
	for i := range frames {
		if !noiseFrame(frames[i]) {
			f := frames[i]
			return &f
		}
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
	} else {
		e.Unknowns = append(e.Unknowns, "no sanitizer error banner, so the fault kind is unknown")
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
	e.Crash = pick(e.Stack, opt.SourceRoot)
	e.Allocated = pick(parseFrames(allocBlk), opt.SourceRoot)
	e.Freed = pick(parseFrames(freedBlk), opt.SourceRoot)

	if e.Crash == nil {
		e.Unknowns = append(e.Unknowns, "no stack frames in the report")
	} else if !e.Crash.Symbolized() {
		e.Unknowns = append(e.Unknowns,
			"the stack did not symbolize, so there is no function or line — rebuild the target with -g and llvm-symbolizer on PATH")
	}
	if e.Access.Op == "" && e.Kind != "" && e.Kind != "memory-leak" {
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
		if where == "" {
			return fmt.Sprintf("The target hit a %s.", kind)
		}
		return fmt.Sprintf("The target hit a %s%s.", kind, where)
	}
	return fmt.Sprintf("The code%s %s (%s).", where, what, kind)
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// shortPath trims a build-machine prefix so the reader sees the project-relative
// path they would open, not /tmp/hunt-xxxx/clone/....
func shortPath(p string) string {
	for _, marker := range []string{"/src/", "/clone/", "/source/"} {
		if i := strings.LastIndex(p, marker); i >= 0 {
			return p[i+len(marker):]
		}
	}
	return p
}
