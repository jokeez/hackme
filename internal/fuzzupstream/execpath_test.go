package fuzzupstream

import (
	"os"
	"path/filepath"
	"testing"
)

func TestValidateBinPathAllowsUnicodeAndRejectsMeta(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Иван User")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "harness")
	if err := os.WriteFile(bin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := ValidateBinPath(bin)
	if err != nil {
		t.Fatal(err)
	}
	if got == "" {
		t.Fatal("empty validated path")
	}
	if _, err := ValidateBinPath(filepath.Join(dir, "harness;id")); err == nil {
		t.Fatal("expected shell metacharacter reject")
	}
}
