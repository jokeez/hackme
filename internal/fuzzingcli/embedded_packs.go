package fuzzingcli

import (
	"embed"
	"io/fs"
	"path"
)

// Shipped guard WASM, compiled into the binary so a Dig that names a dig_preset
// or guard_pack works without the monorepo tree on disk — the standalone
// Marketplace action downloads one binary and no repo. These are the canonical
// artifacts for the packs declared in packs.go; the build-from-source path in
// ResolvePackWasm stays the developer/CI way to regenerate them from the .rs
// sources under tasks/sources/security.
//
//go:embed embedded/*.wasm
var embeddedPackFS embed.FS

// embeddedPackWasm returns the shipped bytes for a pack's WasmRelPath, matched
// by file name. ok is false when no artifact is embedded for that name.
func embeddedPackWasm(wasmRelPath string) (raw []byte, ok bool) {
	name := path.Base(wasmRelPath)
	if name == "" || name == "." || name == "/" {
		return nil, false
	}
	b, err := embeddedPackFS.ReadFile("embedded/" + name)
	if err != nil {
		return nil, false
	}
	return b, true
}

// EmbeddedPackWasm returns the shipped guard bytes compiled into the binary for
// a pack's WasmRelPath, matched by file name. ok is false when none is embedded.
// Callers use it as a last-resort source when no artifact and no source exist on
// disk (the standalone binary with no monorepo tree).
func EmbeddedPackWasm(wasmRelPath string) (raw []byte, ok bool) {
	return embeddedPackWasm(wasmRelPath)
}

// EmbeddedPackWasmNames lists the embedded artifact file names (for tests and
// release-time sync checks).
func EmbeddedPackWasmNames() []string {
	entries, err := fs.ReadDir(embeddedPackFS, "embedded")
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out
}
