package fuzzingcli

import (
	"context"
	"encoding/hex"
	"testing"
	"time"

	"hackme/internal/sandbox"
)

func TestMalformedStatePackIsOptInInvariant(t *testing.T) {
	p, err := GuardPackFor("malformed_state")
	if err != nil {
		t.Fatal(err)
	}
	if p.CheckSemantics != "invariant" {
		t.Fatalf("semantics=%q", p.CheckSemantics)
	}
	cfg := ApplyPackConfig(nil, p)
	if cfg["check_semantics"] != "invariant" {
		t.Fatalf("campaign semantics=%v", cfg["check_semantics"])
	}
	secrets, _ := GuardPackFor("secrets")
	if ApplyPackConfig(nil, secrets)["check_semantics"] != "detector" {
		t.Fatal("default Dig packs must stay detector")
	}
	overflow, _ := GuardPackFor("overflow_smoke")
	if ApplyPackConfig(nil, overflow)["check_semantics"] != "detector" {
		t.Fatal("scan_smoke/overflow_smoke must stay the cheap detector gate")
	}

	wasmHex, _, err := LoadPackWasmHex(DiscoverRepoRoot(), p)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := hex.DecodeString(wasmHex)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	hold, err := sandbox.InvokeCheckOutcome(ctx, raw, 0x8101)
	if err != nil {
		t.Fatal(err)
	}
	if hold.CheckI32() != 1 {
		t.Fatalf("well-formed 0x8101 ret=%d", hold.CheckI32())
	}
	brk, err := sandbox.InvokeCheckOutcome(ctx, raw, 0)
	if err != nil {
		t.Fatal(err)
	}
	if brk.CheckI32() != 0 {
		t.Fatalf("malformed 0 ret=%d", brk.CheckI32())
	}
}
