package fuzzupstream

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"hackme/internal/fuzzengine"
)

// HarnessRunner optionally replaces bare exec. Hunt coordinator prove sets this
// to hunt.RunIsolated so customer harnesses never run unsandboxed on the hub.
type HarnessRunner func(ctx context.Context, bin string, args []string, env []string, stdin []byte, wall time.Duration) (combinedOut string, err error)

// RunInputOpts configures one ASAN/UBSan/LSan stdin harness execution.
type RunInputOpts struct {
	MaxInput    int
	DetectLeaks bool
	Runner      HarnessRunner
	// UBSANContinue keeps the process alive after undefined behavior
	// (halt_on_error=0). Coverage-prove oneshots set this so a CLEAN worker
	// execution is not classified as a crash. Crash confirmation leaves it
	// false and keeps halt_on_error=1. Zero value preserves the halt default.
	UBSANContinue bool
}

// SanitizerInfo is a classified sanitizer signal from harness stderr.
type SanitizerInfo struct {
	Class    string `json:"sanitizer_class"`   // asan, ubsan, lsan, msan
	Subtype  string `json:"sanitizer_subtype"` // heap-buffer-overflow, shift-overflow, ...
	Raw      string `json:"sanitizer_raw,omitempty"`
	Label    string `json:"sanitizer_label,omitempty"`
	Security bool   `json:"security"`
	// PC is the module-relative failing instruction ("+0x..."), set for security
	// ASAN reports. It is not an absolute address and not a filesystem path.
	PC string `json:"pc,omitempty"`
	// Site is the bounty identity: function/source stack, or a slide-stable
	// offset shape. Empty means PC is the whole identity.
	Site string `json:"site,omitempty"`
}

// DefaultRunInputOpts returns global Hunt stdin exec defaults.
func DefaultRunInputOpts() RunInputOpts {
	return defaultRunInputOpts(65536)
}

// DetectLeaksEnabled is the default LSan toggle (env HACKME_HUNT_DETECT_LEAKS).
func DetectLeaksEnabled() bool {
	return DetectLeaksDefault()
}

// RunInputOptsFromConfig reads max_input_bytes and hunt_detect_leaks from campaign config.
func RunInputOptsFromConfig(cfg map[string]any) RunInputOpts {
	opts := DefaultRunInputOpts()
	if cfg == nil {
		return opts
	}
	if v, ok := cfg["max_input_bytes"]; ok {
		if n := intFromConfig(v); n > 0 {
			opts.MaxInput = n
		}
	}
	if v, ok := cfg["hunt_detect_leaks"]; ok {
		opts.DetectLeaks = truthyConfig(v)
	}
	return opts
}

// ClassifySanitizer parses harness output and fills display label.
func ClassifySanitizer(blob string) SanitizerInfo {
	info, ok := ClassifySanitizerOutput(blob)
	if !ok {
		return SanitizerInfo{}
	}
	info.Label = SanitizerDisplayLabel(info)
	if info.Security {
		info.PC = fuzzengine.FirstFailingModulePC(blob)
		info.Site = fuzzengine.StableBugSite(blob)
	}
	return info
}

// SanitizerDisplayLabel renders customer-facing class · subtype text.
func SanitizerDisplayLabel(info SanitizerInfo) string {
	if info.Class == "" {
		return ""
	}
	sub := info.Subtype
	if sub == "" {
		sub = "unknown"
	}
	return sanitizerClassDisplay(info.Class) + " · " + sub
}

func sanitizerClassDisplay(class string) string {
	switch strings.ToLower(strings.TrimSpace(class)) {
	case "asan":
		return "ASAN"
	case "ubsan":
		return "UBSan"
	case "lsan":
		return "LSan"
	case "msan":
		return "MSAN"
	default:
		return strings.ToUpper(class)
	}
}

func intFromConfig(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	case string:
		var n int
		_, _ = fmt.Sscanf(strings.TrimSpace(x), "%d", &n)
		return n
	default:
		return 0
	}
}

func truthyConfig(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		s := strings.TrimSpace(strings.ToLower(x))
		return s == "1" || s == "true" || s == "yes" || s == "on"
	case int:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return x != 0
	default:
		return false
	}
}

// DetectLeaksDefault reads HACKME_HUNT_DETECT_LEAKS (default on).
func DetectLeaksDefault() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_HUNT_DETECT_LEAKS")))
	switch v {
	case "0", "false", "no", "off":
		return false
	default:
		return true
	}
}

func defaultRunInputOpts(maxInput int) RunInputOpts {
	if maxInput <= 0 {
		maxInput = 65536
	}
	return RunInputOpts{
		MaxInput:    maxInput,
		DetectLeaks: DetectLeaksDefault(),
	}
}

func asanOptions(detectLeaks bool) string {
	leak := "0"
	if detectLeaks {
		leak = "1"
	}
	// Match the libFuzzer worker. symbolize=1 invokes llvm-symbolizer and can
	// hang the 8s prove wall after the ERROR line, which drops the crash.
	// symbolize=0 still prints (module+0xoffset); abort_on_error makes ASAN exit.
	return "detect_leaks=" + leak + ":abort_on_error=1:halt_on_error=1:allocator_may_return_null=1:symbolize=0:print_stacktrace=1"
}

// ClassifySanitizerOutput parses full harness output into class/subtype/tier.
// asanDiagnosticKinds returns what AddressSanitizer named on its own ERROR and
// SUMMARY lines, lowercased - "heap-use-after-free", "global-buffer-overflow"
// and so on. Everything else in a report, stack frames and source paths
// included, is evidence about where, not about what.
func asanDiagnosticKinds(low string) []string {
	const marker = "addresssanitizer:"
	var out []string
	for i := 0; ; {
		j := strings.Index(low[i:], marker)
		if j < 0 {
			break
		}
		rest := low[i+j+len(marker):]
		rest = strings.TrimLeft(rest, " \t")
		end := strings.IndexAny(rest, " \t\r\n")
		if end < 0 {
			end = len(rest)
		}
		if kind := strings.TrimSpace(rest[:end]); kind != "" {
			out = append(out, kind)
		}
		i += j + len(marker)
	}
	return out
}

func ClassifySanitizerOutput(blob string) (info SanitizerInfo, ok bool) {
	blob = strings.TrimSpace(blob)
	if blob == "" {
		return SanitizerInfo{}, false
	}
	low := strings.ToLower(blob)

	// What the sanitizer actually called it, taken from its own diagnostic
	// lines rather than from anywhere in the blob. A stack frame can carry a
	// path like /src/global-buffer-overflow.cc, and a whole-blob substring
	// match would read that filename as the diagnosis and rename somebody
	// else's use-after-free.
	kinds := asanDiagnosticKinds(low)
	kindHas := func(sig string) bool {
		for _, k := range kinds {
			if strings.Contains(k, sig) {
				return true
			}
		}
		return false
	}

	// ASAN memory safety first (bounty lane).
	for _, pair := range []struct {
		sig, subtype string
	}{
		{"heap-buffer-overflow", "heap-buffer-overflow"},
		{"stack-buffer-overflow", "stack-buffer-overflow"},
		// Was missing, so a global overflow fell through to the guess below and
		// came back labelled "stack-buffer-overflow" - a different bug class,
		// with a different fix and different exploitability. crash_bucket.go
		// already knew this class; the two classifiers simply disagreed.
		{"global-buffer-overflow", "global-buffer-overflow"},
		{"heap-use-after-free", "use-after-free"},
		{"use-after-free", "use-after-free"},
		{"double-free", "double-free"},
		{"attempting double-free", "double-free"},
		{"segv on unknown address", "segv-unknown"},
	} {
		// Prefer the diagnostic kind; fall back to the blob only when the
		// report carries no recognisable ASAN diagnostic line at all, which is
		// how older captures and trimmed logs arrive.
		hit := kindHas(pair.sig)
		if len(kinds) == 0 {
			hit = strings.Contains(low, pair.sig)
		}
		if hit {
			return SanitizerInfo{
				Class: "asan", Subtype: pair.subtype, Raw: pair.sig, Security: true,
			}, true
		}
	}
	// Integrated LSan under the AddressSanitizer banner (common with detect_leaks=1):
	// "SUMMARY: AddressSanitizer: N byte(s) leaked …" is hygiene, not CVE-class.
	if strings.Contains(low, "summary: addresssanitizer") &&
		(strings.Contains(low, "leaked") || strings.Contains(low, "leak of")) {
		return SanitizerInfo{Class: "lsan", Subtype: "memory-leak", Raw: "SUMMARY: AddressSanitizer (leak)", Security: false}, true
	}

	if strings.Contains(low, "summary: addresssanitizer") {
		// A bare word is not evidence. Every ASAN report carries stack traces,
		// so "stack" appears in all of them and this guess used to name a stack
		// overflow for anything it could not place. Only an explicit
		// "<kind>-buffer-overflow" counts; otherwise say address-sanitizer and
		// let triage decide, which is honest rather than confidently wrong.
		sub := "address-sanitizer"
		switch {
		case strings.Contains(low, "stack-buffer-overflow"):
			sub = "stack-buffer-overflow"
		case strings.Contains(low, "heap-buffer-overflow"):
			sub = "heap-buffer-overflow"
		case strings.Contains(low, "global-buffer-overflow"):
			sub = "global-buffer-overflow"
		}
		return SanitizerInfo{Class: "asan", Subtype: sub, Raw: "SUMMARY: AddressSanitizer", Security: true}, true
	}

	// LeakSanitizer (informational hygiene).
	if strings.Contains(low, "summary: leaksanitizer") ||
		strings.Contains(low, "detected memory leaks") ||
		strings.Contains(low, "direct leak") ||
		strings.Contains(low, "indirect leak") {
		sub := "memory-leak"
		switch {
		case strings.Contains(low, "direct leak"):
			sub = "direct-leak"
		case strings.Contains(low, "indirect leak"):
			sub = "indirect-leak"
		}
		return SanitizerInfo{Class: "lsan", Subtype: sub, Raw: "SUMMARY: LeakSanitizer", Security: false}, true
	}

	// MemorySanitizer — triage only (uninitialized use); do not auto-claim CVE.
	if strings.Contains(low, "memorysanitizer") || strings.Contains(low, "use-of-uninitialized-value") {
		sub := "uninitialized-value"
		if strings.Contains(low, "use-of-uninitialized-value") {
			sub = "use-of-uninitialized-value"
		}
		return SanitizerInfo{Class: "msan", Subtype: sub, Raw: "MemorySanitizer", Security: false}, true
	}

	// UBSan / runtime UB (informational).
	if strings.Contains(low, "runtime error:") || strings.Contains(low, "undefinedbehaviorsanitizer") {
		sub := classifyUBSanSubtype(low)
		raw := "runtime error:"
		if strings.Contains(low, "summary: undefinedbehaviorsanitizer") {
			raw = "SUMMARY: UndefinedBehaviorSanitizer"
		}
		return SanitizerInfo{Class: "ubsan", Subtype: sub, Raw: raw, Security: false}, true
	}
	return SanitizerInfo{}, false
}

func classifyUBSanSubtype(low string) string {
	switch {
	case strings.Contains(low, "shift exponent") || strings.Contains(low, "shift base"):
		return "shift-overflow"
	case strings.Contains(low, "signed integer overflow"):
		return "signed-overflow"
	case strings.Contains(low, "unsigned integer overflow"):
		return "unsigned-overflow"
	case strings.Contains(low, "integer overflow"):
		return "integer-overflow"
	case strings.Contains(low, "division by zero") || strings.Contains(low, "divide by zero"):
		return "div-by-zero"
	case strings.Contains(low, "member call on address") || strings.Contains(low, "member access within"):
		return "null-deref"
	case strings.Contains(low, "null pointer"):
		return "null-deref"
	case strings.Contains(low, "function pointer") || strings.Contains(low, "function type") ||
		strings.Contains(low, "incompatible function"):
		return "function-pointer-cast"
	case strings.Contains(low, "misaligned address"):
		return "misaligned-pointer"
	case strings.Contains(low, "load of value") && strings.Contains(low, "not a valid"):
		return "invalid-bool-load"
	case strings.Contains(low, "not a valid value for enumeration"):
		return "invalid-enum"
	case strings.Contains(low, "dynamic type mismatch"):
		return "vptr-type-mismatch"
	case strings.Contains(low, "non-positive vla"):
		return "invalid-vla"
	case strings.Contains(low, "alignment"):
		return "alignment-violation"
	default:
		return "undefined-behavior"
	}
}

// hasASANBanner is the canonical AddressSanitizer report prefix. A bare
// substring such as "heap-buffer-overflow" in target stdout is not enough.
func hasASANBanner(blob string) bool {
	low := strings.ToLower(blob)
	return strings.Contains(low, "error: addresssanitizer") || strings.Contains(low, "summary: addresssanitizer")
}

// IsSecuritySanitizer reports bounty-eligible ASAN-class signals.
func IsSecuritySanitizer(san string) bool {
	if !hasASANBanner(san) {
		return false
	}
	info, ok := ClassifySanitizerOutput(san)
	if ok {
		return info.Security
	}
	// Legacy raw token from detectSanitizer.
	if strings.Contains(san, "UndefinedBehaviorSanitizer") || strings.Contains(san, "runtime error:") {
		return false
	}
	if strings.Contains(san, "LeakSanitizer") || strings.Contains(san, "leak") {
		return false
	}
	return strings.Contains(san, "AddressSanitizer") ||
		strings.Contains(san, "heap-buffer-overflow") ||
		strings.Contains(san, "stack-buffer-overflow") ||
		strings.Contains(san, "use-after-free") ||
		strings.Contains(san, "double-free") ||
		strings.Contains(san, "SEGV on unknown address")
}

// IsInformationalSanitizer reports UBSan/LSan hygiene signals (finding, not bounty).
func IsInformationalSanitizer(san string) bool {
	info, ok := ClassifySanitizerOutput(san)
	if ok {
		return !info.Security
	}
	return strings.Contains(san, "UndefinedBehaviorSanitizer") ||
		strings.Contains(san, "runtime error:") ||
		strings.Contains(san, "LeakSanitizer")
}

// HuntTrap encodes sanitizer class/subtype for pool worker ↔ coordinator exchange.
func HuntTrap(info SanitizerInfo) string {
	if info.Class == "" {
		return "hunt_crash:unknown"
	}
	if info.Security {
		sub := info.Subtype
		if sub == "" {
			sub = "address-sanitizer"
		}
		trap := "hunt_crash:" + sub
		pc := fuzzengine.CanonicalModulePC(info.PC)
		if pc != "" {
			trap += " pc=" + pc
		}
		site := strings.TrimSpace(info.Site)
		if site != "" && site != pc && site != strings.TrimSpace(info.PC) {
			trap += " site=" + site
		}
		return trap
	}
	sub := info.Subtype
	if sub == "" {
		sub = "undefined-behavior"
	}
	return "hunt_sanitizer:" + info.Class + "/" + sub
}

// FormatHuntTrap is an alias for HuntTrap (pool trap wire format).
func FormatHuntTrap(info SanitizerInfo) string {
	return HuntTrap(info)
}

// ParseHuntTrap decodes hunt_crash / hunt_sanitizer trap strings.
func ParseHuntTrap(trap string) (SanitizerInfo, bool) {
	trap = strings.TrimSpace(trap)
	switch {
	case strings.HasPrefix(trap, "hunt_sanitizer:"):
		rest := strings.TrimPrefix(trap, "hunt_sanitizer:")
		parts := strings.SplitN(rest, "/", 2)
		info := SanitizerInfo{Class: parts[0], Security: false}
		if len(parts) == 2 {
			info.Subtype = parts[1]
		}
		info.Label = SanitizerDisplayLabel(info)
		return info, info.Class != ""
	case strings.HasPrefix(trap, "hunt_crash:"):
		rest := strings.TrimPrefix(trap, "hunt_crash:")
		sub := rest
		pc := ""
		site := ""
		if i := strings.IndexAny(rest, " \t\r\n"); i >= 0 {
			sub = rest[:i]
			tail := strings.TrimSpace(rest[i+1:])
			for _, f := range strings.Fields(tail) {
				if strings.HasPrefix(strings.ToLower(f), "pc=") {
					pc = fuzzengine.CanonicalModulePC(f)
				}
				if strings.HasPrefix(f, "site=") {
					site = strings.TrimPrefix(f, "site=")
				}
			}
		}
		info := SanitizerInfo{Class: "asan", Subtype: sub, Security: true, PC: pc, Site: site}
		info.Label = SanitizerDisplayLabel(info)
		return info, true
	default:
		return SanitizerInfo{}, false
	}
}

// InformationalSeverity maps hygiene subtypes to report severity (never bounty).
func InformationalSeverity(info SanitizerInfo) string {
	switch info.Class {
	case "lsan":
		return "low"
	case "ubsan":
		switch info.Subtype {
		case "null-deref", "function-pointer-cast", "misaligned-pointer":
			return "low"
		case "shift-overflow", "signed-overflow", "integer-overflow", "div-by-zero":
			return "info"
		default:
			return "info"
		}
	default:
		return "info"
	}
}

// InformationalTitle builds a customer-facing finding title.
func InformationalTitle(info SanitizerInfo, target string) string {
	target = strings.TrimSpace(target)
	if target == "" {
		target = "target"
	}
	label := sanitizerClassDisplay(info.Class) + " " + strings.ReplaceAll(info.Subtype, "-", " ")
	return "Hunt " + label + " on " + target
}
