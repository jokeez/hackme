package main

import (
	"context"
	"testing"
	"time"

	"hackme/internal/fuzzingcli"
	"hackme/internal/sandbox"
)

// With no hackme tree on disk (the standalone binary), loadPackWasm must still
// return a valid guard module for every shipped pack, from the bytes embedded
// in the binary. Each is validated through the real sandbox gate.
func TestLoadPackWasmFallsBackToEmbedded(t *testing.T) {
	noTree := t.TempDir() // a real dir with no tasks/ tree
	tmp := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	packs := fuzzingcli.ListGuardPacks()
	if len(packs) == 0 {
		t.Fatal("no guard packs")
	}
	for _, p := range packs {
		raw, err := loadPackWasm(ctx, noTree, tmp, p)
		if err != nil {
			t.Fatalf("pack %s: expected embedded fallback with no tree, got %v", p.ID, err)
		}
		if len(raw) == 0 {
			t.Fatalf("pack %s: empty embedded wasm", p.ID)
		}
		if err := sandbox.ValidateCheckWasm(ctx, raw); err != nil {
			t.Fatalf("pack %s: embedded wasm fails sandbox gate: %v", p.ID, err)
		}
	}
}
