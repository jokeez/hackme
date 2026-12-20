package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCarryUpdateTrustRepairsKeylessInstall(t *testing.T) {
	dir := t.TempDir()
	legacy := "# HackMe miner self-update\n# verifies SHA256 only\n"
	if err := os.WriteFile(filepath.Join(dir, "update_hackme_miner.ps1"), []byte(legacy), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "update_hackme_miner.sh"), []byte(legacy), 0755); err != nil {
		t.Fatal(err)
	}
	carryUpdateTrustIn(dir)
	got, err := os.ReadFile(filepath.Join(dir, "hackme_update_ed25519.pub.pem"))
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join("scripts", "release", "keys", "hackme_update_ed25519.pub.pem"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatal("carried public key does not match the committed update key")
	}
	ps1, err := os.ReadFile(filepath.Join(dir, "update_hackme_miner.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ps1), "ed25519 latest.json.sig") {
		t.Fatal("legacy Windows updater was not replaced")
	}
	sh, err := os.ReadFile(filepath.Join(dir, "update_hackme_miner.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sh), "ed25519 latest.json.sig") {
		t.Fatal("legacy Linux updater was not replaced")
	}
}

func TestCarryUpdateTrustSkipsSourceTree(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "update_hackme_miner.sh"), []byte("legacy\n"), 0755); err != nil {
		t.Fatal(err)
	}
	carryUpdateTrustIn(dir)
	if _, err := os.Stat(filepath.Join(dir, "hackme_update_ed25519.pub.pem")); err == nil {
		t.Fatal("source tree received an update key")
	}
}

func TestCarryUpdateTrustPromotesLibKey(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "lib"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "BUILD_INFO.txt"), []byte("version=0.1.0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	want := []byte("-----BEGIN PUBLIC KEY-----\nlib-key\n-----END PUBLIC KEY-----\n")
	if err := os.WriteFile(filepath.Join(dir, "lib", "hackme_update_ed25519.pub.pem"), want, 0644); err != nil {
		t.Fatal(err)
	}
	carryUpdateTrustIn(dir)
	got, err := os.ReadFile(filepath.Join(dir, "hackme_update_ed25519.pub.pem"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatal("lib key was not promoted beside the updater")
	}
}

func TestVerifyUpdateSigFiles(t *testing.T) {
	dir := t.TempDir()
	pub := filepath.Join("scripts", "release", "keys", "hackme_update_ed25519.pub.pem")
	in := filepath.Join(dir, "latest.json")
	sig := in + ".sig"
	if err := os.WriteFile(in, []byte("{\"schema\":\"hackme.release.latest.v1\"}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := verifyUpdateSigFiles(pub, in, sig); err == nil {
		t.Fatal("missing signature verified")
	}
}
