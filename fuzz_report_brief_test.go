package main

import (
	"strings"
	"testing"
)

// A repro command shown to a customer must not carry the coordinator's own
// filesystem layout: they cannot reach it, and it is our server's shape.
func TestLocaliseReproDropsServerPaths(t *testing.T) {
	in := "HACKME_FUZZ_INPUT_HEX=0100000100 wasm=/home/kapa/Desktop/HackMe/data/fuzz-artifacts/campaign-x/guard.wasm"
	got := localiseRepro(in)

	if strings.Contains(got, "/home/") || strings.Contains(got, "fuzz-artifacts") {
		t.Fatalf("server path survived: %q", got)
	}
	if !strings.Contains(got, "wasm=./guard.wasm") {
		t.Fatalf("file name must be kept: %q", got)
	}
	// The input, which is the part that reproduces, must be untouched.
	if !strings.Contains(got, "HACKME_FUZZ_INPUT_HEX=0100000100") {
		t.Fatalf("input lost: %q", got)
	}
	// A command with no paths must come back unchanged.
	if plain := "./target < case.bin"; localiseRepro(plain) != plain {
		t.Fatalf("plain command altered: %q", localiseRepro(plain))
	}
	quoted := `go run ./tools/check_repro -wasm "data/fuzz-artifacts/camp-1/guard.wasm" -input "0x4c210"`
	got = localiseRepro(quoted)
	if strings.Contains(got, "fuzz-artifacts") || strings.Contains(got, "camp-1") {
		t.Fatalf("quoted server path survived: %q", got)
	}
	if !strings.Contains(got, `"./guard.wasm"`) {
		t.Fatalf("quoted file name lost: %q", got)
	}
	if !strings.Contains(got, "./tools/check_repro") || !strings.Contains(got, "0x4c210") {
		t.Fatalf("tool or input altered: %q", got)
	}
}

// A finding triaged as coverage noise must not wear a HIGH badge. The severity
// label follows the campaign semantics; the gate counts crash-class only and has
// always ignored this label, so showing it as HIGH scared customers about
// something we do not act on either.
func TestNoiseIsNotBadgedHigh(t *testing.T) {
	noise := fuzzProductTopIssue{Severity: "high", TriageClass: "coverage_noise"}
	if got := badgeSeverity(noise); got != "noise" {
		t.Fatalf("coverage noise badged as %q", got)
	}
	hyg := fuzzProductTopIssue{Severity: "critical", TriageClass: "sanitizer_hygiene"}
	if got := badgeSeverity(hyg); got != "hygiene" {
		t.Fatalf("hygiene badged as %q", got)
	}
	// A real crash-class finding keeps its severity — this must not mute those.
	crash := fuzzProductTopIssue{Severity: "critical", TriageClass: "crash"}
	if got := badgeSeverity(crash); got != "critical" {
		t.Fatalf("crash severity was muted to %q", got)
	}
	if got := badgeSeverity(fuzzProductTopIssue{}); got != "info" {
		t.Fatalf("empty severity should fall back to info, got %q", got)
	}
}
