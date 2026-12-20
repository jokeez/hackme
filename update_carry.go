package main

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/pem"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "embed"
)

// Published rc20 cannot be rewritten. Its Linux updater copies linux/lib and
// replaces update_hackme_miner.sh, so the next payload can leave a key under
// lib/. Its Windows updater copies only binaries, so a zip hop keeps the old
// script and never drops the public key. The new binary repairs that install
// on start: it writes the committed public key and, when the local updater
// still has no signature check, replaces the updater scripts.

//go:embed scripts/release/keys/hackme_update_ed25519.pub.pem
var embeddedUpdatePubPEM []byte

//go:embed scripts/ops/update_hackme_miner.ps1
var embeddedUpdatePS1 []byte

//go:embed scripts/ops/update_hackme_miner.sh
var embeddedUpdateSH []byte

//go:embed scripts/ops/update_hackme_miner.bat
var embeddedUpdateBAT []byte

func carryUpdateTrust() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	if sym, err := filepath.EvalSymlinks(exe); err == nil && sym != "" {
		exe = sym
	}
	if strings.Contains(strings.ToLower(exe), "go-build") {
		return
	}
	carryUpdateTrustIn(filepath.Dir(exe))
}

func carryUpdateTrustIn(dir string) {
	if dir == "" {
		return
	}
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
		return
	}
	if !looksLikeUpdateInstall(dir) {
		return
	}
	if err := ensureUpdatePubKey(dir); err != nil {
		fmt.Fprintf(os.Stderr, "hackme: update key carry: %v\n", err)
		return
	}
	refreshLegacyUpdater(dir, "update_hackme_miner.ps1", embeddedUpdatePS1, 0644)
	refreshLegacyUpdater(dir, "update_hackme_miner.bat", embeddedUpdateBAT, 0644)
	refreshLegacyUpdater(dir, "update_hackme_miner.sh", embeddedUpdateSH, 0755)
}

func looksLikeUpdateInstall(dir string) bool {
	for _, name := range []string{
		"update_hackme_miner.ps1",
		"update_hackme_miner.sh",
		"BUILD_INFO.txt",
		"hackme.env",
		"unins000.exe",
	} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return true
		}
	}
	return false
}

func ensureUpdatePubKey(dir string) error {
	top := filepath.Join(dir, "hackme_update_ed25519.pub.pem")
	if st, err := os.Stat(top); err == nil && st.Size() > 0 {
		return nil
	}
	lib := filepath.Join(dir, "lib", "hackme_update_ed25519.pub.pem")
	if raw, err := os.ReadFile(lib); err == nil && len(raw) > 0 {
		return os.WriteFile(top, raw, 0644)
	}
	if len(embeddedUpdatePubPEM) == 0 {
		return fmt.Errorf("embedded update public key is empty")
	}
	return os.WriteFile(top, embeddedUpdatePubPEM, 0644)
}

func refreshLegacyUpdater(dir, name string, body []byte, mode os.FileMode) {
	if len(body) == 0 {
		return
	}
	path := filepath.Join(dir, name)
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	if strings.Contains(string(raw), "ed25519 latest.json.sig") {
		return
	}
	_ = os.WriteFile(path, body, mode)
}

func runVerifyUpdateSig(args []string) {
	fs := flag.NewFlagSet("verify-update-sig", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	pubPath := fs.String("pubkey", "", "ed25519 public key PEM")
	inPath := fs.String("in", "", "signed file")
	sigPath := fs.String("sig", "", "detached signature")
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}
	if *pubPath == "" || *inPath == "" || *sigPath == "" {
		fmt.Fprintln(os.Stderr, "usage: hackme -verify-update-sig -pubkey PEM -in FILE -sig SIG")
		os.Exit(2)
	}
	if err := verifyUpdateSigFiles(*pubPath, *inPath, *sigPath); err != nil {
		fmt.Fprintf(os.Stderr, "hackme: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("ed25519 latest.json.sig ok")
}

func verifyUpdateSigFiles(pubPath, inPath, sigPath string) error {
	pubPEM, err := os.ReadFile(pubPath)
	if err != nil {
		return err
	}
	block, _ := pem.Decode(pubPEM)
	if block == nil {
		return fmt.Errorf("public key is not PEM")
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return fmt.Errorf("public key: %w", err)
	}
	pub, ok := parsed.(ed25519.PublicKey)
	if !ok {
		return fmt.Errorf("public key is not ed25519")
	}
	msg, err := os.ReadFile(inPath)
	if err != nil {
		return err
	}
	sig, err := os.ReadFile(sigPath)
	if err != nil {
		return err
	}
	if len(sig) != ed25519.SignatureSize {
		return fmt.Errorf("signature length %d, want %d", len(sig), ed25519.SignatureSize)
	}
	if !ed25519.Verify(pub, msg, sig) {
		return fmt.Errorf("signature verify failed")
	}
	return nil
}
