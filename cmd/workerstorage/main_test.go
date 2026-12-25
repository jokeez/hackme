package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadOrCreateStorageKeyPersists(t *testing.T) {
	dir := t.TempDir()
	pub1, _, err := loadOrCreateStorageKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	pub2, _, err := loadOrCreateStorageKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(pub1, pub2) {
		t.Fatal("workerstorage generated a new key on reload")
	}
	info, err := os.Stat(filepath.Join(dir, "worker_ed25519.seed"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("seed mode %o", info.Mode().Perm())
	}
}
