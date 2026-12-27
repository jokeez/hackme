package fuzzingcli

import (
	"context"
	"encoding/hex"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hackme/internal/sandbox"
)

// Every shipped guard pack must resolve to a valid guard WASM from the embedded
// bytes alone — no monorepo tree, no built artifact on disk. This is the exact
// condition of the standalone Marketplace binary. The bytes are validated
// through the real sandbox gate (the same gate the pool enforces), so a stale
// or malformed embedded artifact fails here, not in a customer's CI.
func TestEmbeddedPacksResolveAndValidate(t *testing.T) {
	emptyRoot := t.TempDir() // no tasks/artifacts/security here

	packs := ListGuardPacks()
	if len(packs) == 0 {
		t.Fatal("no guard packs declared")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	seenEmbedded := map[string]bool{}
	for _, p := range packs {
		wasmHex, absPath, err := LoadPackWasmHex(emptyRoot, p)
		if err != nil {
			t.Fatalf("pack %s: embedded load failed with no repo tree: %v", p.ID, err)
		}
		if absPath != "embedded:"+path.Base(p.WasmRelPath) {
			t.Fatalf("pack %s: expected embedded source, got %q", p.ID, absPath)
		}
		raw, err := hex.DecodeString(wasmHex)
		if err != nil || len(raw) == 0 {
			t.Fatalf("pack %s: bad embedded hex (len=%d err=%v)", p.ID, len(raw), err)
		}
		if err := sandbox.ValidateCheckWasm(ctx, raw); err != nil {
			t.Fatalf("pack %s: embedded wasm fails the sandbox gate: %v", p.ID, err)
		}
		seenEmbedded[path.Base(p.WasmRelPath)] = true
	}

	// No embedded artifact should be orphaned (present in embedded/ but unused
	// by any pack) — that is drift waiting to mislead.
	for _, name := range EmbeddedPackWasmNames() {
		if !seenEmbedded[name] {
			t.Fatalf("embedded artifact %q is not referenced by any shipped pack", name)
		}
	}
}

// Hub deploy ships sources and excludes tasks/artifacts/. A missing artifact
// must still resolve from the embedded pack, including malformed_state.
func TestMissingArtifactFallsBackToEmbeddedWhenSourcePresent(t *testing.T) {
	p, err := GuardPackFor("malformed_state")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	src := filepath.Join(root, filepath.FromSlash(p.SourceRelPath))
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("// source present, artifact absent\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wasmHex, absPath, err := LoadPackWasmHex(root, p)
	if err != nil {
		t.Fatalf("missing artifact with source present: %v", err)
	}
	if absPath != "embedded:"+path.Base(p.WasmRelPath) {
		t.Fatalf("expected embedded fallback, got %q", absPath)
	}
	raw, err := hex.DecodeString(wasmHex)
	if err != nil || len(raw) == 0 {
		t.Fatalf("bad embedded hex len=%d err=%v", len(raw), err)
	}
}

// On-disk artifacts still win when present: the embedded copy is a fallback,
// not an override.
func TestOnDiskPackWasmPreferredOverEmbedded(t *testing.T) {
	packs := ListGuardPacks()
	if len(packs) == 0 {
		t.Fatal("no packs")
	}
	p := packs[0]
	root := t.TempDir()
	rel := p.WasmRelPath
	abs := path.Join(root, rel)
	if err := mkdirAllFor(abs); err != nil {
		t.Fatal(err)
	}
	marker := []byte("\x00asm\x01\x00\x00\x00disk-copy-marker")
	if err := writeFileFor(abs, marker); err != nil {
		t.Fatal(err)
	}
	wasmHex, absPath, err := LoadPackWasmHex(root, p)
	if err != nil {
		t.Fatalf("on-disk load: %v", err)
	}
	if absPath == "embedded:"+path.Base(p.WasmRelPath) {
		t.Fatal("on-disk artifact must be preferred over the embedded copy")
	}
	if got, _ := hex.DecodeString(wasmHex); string(got) != string(marker) {
		t.Fatal("on-disk bytes were not returned")
	}
}

// Regression guard: a symlink-escape at a pack path whose file name DOES match
// an embedded artifact must still be rejected outright. The embedded fallback
// is for an absent artifact, never a way to paper over a confinement failure on
// a present (malicious) one.
func TestSymlinkEscapeNotMaskedByEmbedded(t *testing.T) {
	packs := ListGuardPacks()
	if len(packs) == 0 {
		t.Fatal("no packs")
	}
	p := packs[0] // a real pack; its basename has an embedded copy
	root := t.TempDir()
	rel := p.WasmRelPath
	abs := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.wasm")
	if err := os.WriteFile(secret, []byte("\x00asm\x01\x00\x00\x00attacker-controlled"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, abs); err != nil {
		t.Fatal(err)
	}
	_, absPath, err := LoadPackWasmHex(root, p)
	if err == nil {
		t.Fatalf("symlink escape must be rejected even when an embedded copy exists (got absPath=%q)", absPath)
	}
	if !strings.Contains(err.Error(), "symlink") && !strings.Contains(err.Error(), "escapes") {
		t.Fatalf("expected a confinement error, got %v", err)
	}
}
