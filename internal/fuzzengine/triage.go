package fuzzengine

import (
	"fmt"
	"strings"
)

// Triage describes how developers should interpret a finding (not a CVE claim).
type Triage struct {
	Class       string `json:"class"`
	Label       string `json:"label"`
	Note        string `json:"note"`
	ZeroDayHint string `json:"zero_day_hint"`
}

// IsCrashClass reports whether a finding belongs in the customer top triage
// (crash / hang / ASan / memory) rather than detector coverage noise.
func IsCrashClass(findingType string) bool {
	ft := strings.TrimSpace(strings.ToLower(findingType))
	if ft == "" {
		return false
	}
	switch ft {
	case "guard_violation": // the customer's own guard said "bug" — a finding, not noise
		return true
	case "crash", "hang", "timeout", "timeout_hang", "asan", "ubsan", "msan", "tsan",
		"memory", "memory_error", "leak", "oom", "segfault", "sigsegv", "abort",
		"native_crash", "heap_overflow", "stack_overflow", "use_after_free":
		return true
	}
	for _, needle := range []string{
		"crash", "hang", "asan", "ubsan", "msan", "tsan", "segfault",
		"sigsegv", "oom", "leak", "memory", "timeout", "abort",
	} {
		if strings.Contains(ft, needle) {
			return true
		}
	}
	return false
}

// IsHangOnly reports hang/timeout findings that should not get full crash energy.
// Memory/sanitizer crashes that also mention timeout stay crash-class (not hang-only).
func IsHangOnly(findingType string) bool {
	ft := strings.TrimSpace(strings.ToLower(findingType))
	if ft == "" {
		return false
	}
	switch ft {
	case "hang", "timeout", "timeout_hang":
		return true
	}
	hasHang := strings.Contains(ft, "hang") || strings.Contains(ft, "timeout")
	if !hasHang {
		return false
	}
	// Exclude sanitizer / memory crash classes.
	for _, needle := range []string{
		"asan", "ubsan", "msan", "tsan", "segfault", "sigsegv",
		"oom", "leak", "memory", "overflow", "use_after", "abort", "crash",
	} {
		if strings.Contains(ft, needle) {
			return false
		}
	}
	return true
}

// IsHangTrap reports whether an exec trap string looks like hang/timeout (pre-classify).
func IsHangTrap(trap string) bool {
	t := strings.TrimSpace(strings.ToLower(trap))
	if t == "" {
		return false
	}
	if strings.Contains(t, "deadline exceeded") || strings.Contains(t, "context canceled") {
		// Wasm harness timeouts are often harness_runtime, not schedule hang energy.
		return false
	}
	return strings.Contains(t, "hang") || strings.Contains(t, "timed out") ||
		(strings.Contains(t, "timeout") && !strings.Contains(t, "harness"))
}

// IsCoverageNoise reports detector / property / guard signals that should stay
// in the report appendix, not the crash-first top issues list.
func IsCoverageNoise(findingType string) bool {
	if IsCrashClass(findingType) {
		return false
	}
	ft := strings.TrimSpace(strings.ToLower(findingType))
	switch ft {
	case "property_violation", "security_violation", "consensus_script_push",
		"interesting_input", "sandbox_reject", "harness_runtime",
		FindingInvariantBreak, FindingInvariantFailClose:
		return true
	}
	for _, needle := range []string{"property", "detector", "guard", "violation", "signal"} {
		if strings.Contains(ft, needle) {
			return true
		}
	}
	return false
}

// ClassifyFinding returns triage metadata for report HTML/JSON.
func ClassifyFinding(findingType, severity string) Triage {
	ft := strings.TrimSpace(strings.ToLower(findingType))
	sev := strings.TrimSpace(strings.ToLower(severity))
	_ = sev
	if IsCrashClass(ft) {
		label := "Crash / trap"
		note := "Sandbox or harness reported a crash-class signal. Reproduce with repro_cmd; confirm in native upstream only before claiming 0-day."
		switch {
		case strings.Contains(ft, "hang") || strings.Contains(ft, "timeout"):
			label = "Hang / timeout"
			note = "Execution exceeded time budget or hung. Reproduce locally; confirm against native target before severity claims."
		case strings.Contains(ft, "asan") || strings.Contains(ft, "ubsan") || strings.Contains(ft, "msan") ||
			strings.Contains(ft, "tsan") || strings.Contains(ft, "memory") || strings.Contains(ft, "leak") ||
			strings.Contains(ft, "oom") || strings.Contains(ft, "overflow") || strings.Contains(ft, "use_after"):
			label = "Memory / sanitizer"
			note = "Sanitizer or memory-safety signal. Reproduce with the same input; treat as crash-class until cleared."
		case strings.Contains(ft, "native"):
			label = "Native crash"
			note = "Native/upstream repro confirmed a crash. Highest priority for customer triage."
		}
		return Triage{
			Class:       "needs_triage",
			Label:       label,
			Note:        note,
			ZeroDayHint: "unknown_until_native_repro",
		}
	}
	switch ft {
	case "sandbox_reject", "harness_runtime":
		return Triage{
			Class:       "harness_noise",
			Label:       "Harness / runtime",
			Note:        "Sandbox cache, validation, or WASM runtime failure — not a bug in the fuzz target. Fix the harness/runtime before treating as a finding.",
			ZeroDayHint: "low",
		}
	case "property_violation":
		return Triage{
			Class:       "expected_signal",
			Label:       "Coverage noise",
			Note:        "check() returned outside the accepting set (detector/PoW semantics). Appendix-only: not a crash-class issue.",
			ZeroDayHint: "low",
		}
	case FindingInvariantBreak:
		return Triage{
			Class:       "invariant_signal",
			Label:       "Invariant break",
			Note:        "Coordinator/node rechecked a Dig invariant and the guard returned 0. This is a malformed state/output on that input, not a crash and not a full audit.",
			ZeroDayHint: "low",
		}
	case FindingInvariantFailClose:
		return Triage{
			Class:       "invariant_fail_close",
			Label:       "Invariant fail-close",
			Note:        "The invariant check timed out, trapped, or returned a value other than 0 or 1. The run is not CLEAN. This is not a claimed bug in the target.",
			ZeroDayHint: "low",
		}
	case "consensus_script_push", "security_violation", "interesting_input":
		return Triage{
			Class:       "coverage_noise",
			Label:       "Coverage noise",
			Note:        "Detector/guard signal. Listed under coverage noise — not a crash/hang/ASan finding.",
			ZeroDayHint: "low",
		}
	case "sanitizer_informational":
		return Triage{
			Class:       "sanitizer_hygiene",
			Label:       "Sanitizer hygiene",
			Note:        "UBSan/LSan informational signal — quality/triage lane, not bounty-eligible. Fix before release on hardened builds.",
			ZeroDayHint: "low",
		}
	default:
		if IsCoverageNoise(ft) {
			return Triage{
				Class:       "coverage_noise",
				Label:       "Coverage noise",
				Note:        "Non-crash detector/property signal. Appendix-only for customer reports.",
				ZeroDayHint: "low",
			}
		}
		return Triage{
			Class:       "review",
			Label:       "Review",
			Note:        "Manual review recommended.",
			ZeroDayHint: "unknown",
		}
	}
}

// ReproCmdTool returns a copy-paste local repro command when wasm path is known.
func ReproCmdTool(wasmPath string, input uint64) string {
	if strings.TrimSpace(wasmPath) == "" {
		return ReproCmd(input)
	}
	return fmt.Sprintf("go run ./tools/check_repro -wasm %q -input %q", wasmPath, fmt.Sprintf("0x%x", input))
}

// CustomerGuardFinding promotes a detector/property violation from a guard the customer
// wrote themselves (config customer_guard=true) to guard_violation. Shipped detector packs
// keep their violations in the coverage-noise appendix (they fire on test templates), but
// for a customer guard a violation is exactly the bug they asked us to find: it must reach
// top issues and fail the CI gate (customer e2e 2026-11-13: 256 violations, gate PASS).
func CustomerGuardFinding(cfg map[string]any, findingType, severity string) (string, string) {
	if cfg == nil {
		return findingType, severity
	}
	v := strings.TrimSpace(strings.ToLower(toString(cfg["customer_guard"])))
	if v != "1" && v != "true" {
		return findingType, severity
	}
	switch strings.TrimSpace(strings.ToLower(findingType)) {
	case "security_violation", "property_violation":
		return "guard_violation", "high"
	}
	return findingType, severity
}
