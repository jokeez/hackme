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
}
