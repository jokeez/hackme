package hunt

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestSynthHarnessBuildsAndCallsNamedSymbol(t *testing.T) {
	if _, err := os.Stat("/usr/bin/clang"); err != nil {
		t.Skip("clang required")
	}
	t.Setenv("HACKME_HUNT_ISOLATE_STRICT", "0")
	t.Setenv("HACKME_HUNT_BUILD_SANDBOX", "0")
	pin := t.TempDir()
	if err := os.MkdirAll(filepath.Join(pin, "include"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(pin, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pin, "include", "parser.h"), []byte("#pragma once\nint parse_packet(const unsigned char *data, unsigned long size);\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pin, "src", "parser.c"), []byte("#include \"parser.h\"\nint parse_packet(const unsigned char *data, unsigned long size) {\n  if (size > 0 && data[0] == 0xff) return 1;\n  return 0;\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rel, err := WriteSynthHarness(pin, "include/parser.h", "parse_packet", "bytes_size")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	build, err := BuildInventoryHarness(context.Background(), root, HarnessBuildRequest{
		Pin:       &RepoPinResult{Path: pin, CommitSHA: "cccccccccccccccccccccccccccccccccccccccc"},
		SourceRel: rel,
	})
	if err != nil {
		t.Fatal(err)
	}
	if build == nil || !build.BuildOK || build.BinaryPath == "" {
		t.Fatalf("build=%#v", build)
	}
}
