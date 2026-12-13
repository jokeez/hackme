package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"hackme/internal/fuzzingcli"
)

// Exercise both production exec sites, not just compilerEnv in isolation. The
// fake compiler fails if it can read any of the parent's fake credentials and
// emits a minimal WASM module otherwise. No Rust toolchain or GPU is required.
func TestGuardCompilerEntryPointsScrubSecrets(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake compiler uses a POSIX shell")
	}
	bin := t.TempDir()
	compiler := `#!/bin/sh
set -eu
for name in HACKME_CI_TOKEN HACKME_ORDERS_PUBLISH_TOKEN HACKME_ORDERS_DELEGATE_KEY GITHUB_TOKEN AWS_SECRET_ACCESS_KEY; do
  eval 'value=${'"$name"'-}'
  if [ -n "$value" ]; then
    printf 'compiler inherited %s\n' "$name" >&2
    exit 42
  fi
done
out=''
while [ "$#" -gt 0 ]; do
  if [ "$1" = '-o' ]; then
    shift
    out="$1"
    break
  fi
  shift
done
[ -n "$out" ]
printf '\000asm\001\000\000\000' > "$out"
`
	if err := os.WriteFile(filepath.Join(bin, "rustc"), []byte(compiler), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, name := range []string{"HACKME_CI_TOKEN", "HACKME_ORDERS_PUBLISH_TOKEN", "HACKME_ORDERS_DELEGATE_KEY", "GITHUB_TOKEN", "AWS_SECRET_ACCESS_KEY"} {
		t.Setenv(name, "test-only-canary-not-a-real-secret")
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "guard.rs"), []byte("// fake compiler input"), 0o600); err != nil {
		t.Fatal(err)
	}
	want := []byte{'\x00', 'a', 's', 'm', 1, 0, 0, 0}
	t.Run("custom_source", func(t *testing.T) {
		out, err := buildGuard(context.Background(), "rust", root, "guard.rs", t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(out)
		if err != nil || !bytes.Equal(raw, want) {
			t.Fatalf("compiler output=%x err=%v", raw, err)
		}
	})
	t.Run("shipped_pack_source_fallback", func(t *testing.T) {
		pack := fuzzingcli.GuardPack{ID: "env-probe", WasmRelPath: "missing.wasm", SourceRelPath: "guard.rs"}
		raw, err := loadPackWasm(context.Background(), root, t.TempDir(), pack)
		if err != nil || !bytes.Equal(raw, want) {
			t.Fatalf("compiler output=%x err=%v", raw, err)
		}
	})
}
