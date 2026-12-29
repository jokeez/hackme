package hunt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateSynthSpecFailClosed(t *testing.T) {
	if _, _, _, err := ValidateSynthSpec("include/parser.h", "parse_packet", "bytes_size"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range [][3]string{
		{"", "parse_packet", "bytes_size"},
		{"../secret.h", "parse_packet", "bytes_size"},
		{"/tmp/parser.h", "parse_packet", "bytes_size"},
		{"include/parser.h", "parse-packet", "bytes_size"},
		{"include/parser.h", "LLVMFuzzerTestOneInput", "bytes_size"},
		{"include/parser.c", "parse_packet", "bytes_size"},
		{"include/parser.h", "parse_packet", "whatever"},
		{"include/parser\".h", "parse_packet", "bytes_size"},
	} {
		if _, _, _, err := ValidateSynthSpec(tc[0], tc[1], tc[2]); err == nil {
			t.Fatalf("expected reject %#v", tc)
		}
	}
}

func TestWriteSynthHarnessCallsNamedSymbol(t *testing.T) {
	pin := t.TempDir()
	if err := os.MkdirAll(filepath.Join(pin, "include"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pin, "include", "parser.h"), []byte("int parse_packet(const unsigned char *data, unsigned long size);\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rel, err := WriteSynthHarness(pin, "include/parser.h", "parse_packet", "bytes_size")
	if err != nil {
		t.Fatal(err)
	}
	if rel != "include/hackme_synth_harness.c" {
		t.Fatalf("source_rel=%q", rel)
	}
	body, err := os.ReadFile(filepath.Join(pin, rel))
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	if !strings.Contains(text, "LLVMFuzzerTestOneInput") || !strings.Contains(text, "parse_packet(data, size)") {
		t.Fatalf("harness:\n%s", text)
	}
	if !strings.Contains(text, `#include "include/parser.h"`) {
		t.Fatalf("quoted include missing:\n%s", text)
	}
	if strings.Contains(text, "target_desc") {
		t.Fatal("synth harness must not treat prose as code")
	}
}

func TestWriteSynthHarnessRefusesSymlink(t *testing.T) {
	pin := t.TempDir()
	outside := filepath.Join(t.TempDir(), "wallet.seed")
	if err := os.WriteFile(outside, []byte("do-not-touch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pin, "parser.h"), []byte("int parse_packet(const unsigned char *, unsigned long);\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(pin, synthHarnessName)); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteSynthHarness(pin, "parser.h", "parse_packet", "bytes_size"); err == nil {
		t.Fatal("symlink harness path must fail closed")
	}
	got, err := os.ReadFile(outside)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "do-not-touch\n" {
		t.Fatalf("symlink target changed: %q", got)
	}
}

func TestWriteSynthHarnessRefusesCustomerFile(t *testing.T) {
	pin := t.TempDir()
	if err := os.WriteFile(filepath.Join(pin, "parser.h"), []byte("int parse_packet(const unsigned char *, unsigned long);\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pin, synthHarnessName), []byte("int customer(void){return 0;}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteSynthHarness(pin, "parser.h", "parse_packet", "bytes_size"); err == nil {
		t.Fatal("must not overwrite a customer file")
	}
}
