// hackme-update-verify checks a detached ed25519 latest.json.sig.
// Windows PowerShell 5.1 has no openssl, so the updater calls this helper.
//
//	hackme-update-verify -pubkey hackme_update_ed25519.pub.pem -in latest.json -sig latest.json.sig
package main

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/pem"
	"flag"
	"fmt"
	"os"
)

func main() {
	pubPath := flag.String("pubkey", "", "ed25519 public key PEM")
	inPath := flag.String("in", "", "signed file")
	sigPath := flag.String("sig", "", "detached signature")
	flag.Parse()
	if *pubPath == "" || *inPath == "" || *sigPath == "" {
		fmt.Fprintln(os.Stderr, "usage: hackme-update-verify -pubkey PEM -in FILE -sig SIG")
		os.Exit(2)
	}
	if err := verify(*pubPath, *inPath, *sigPath); err != nil {
		fmt.Fprintf(os.Stderr, "hackme-update-verify: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("ed25519 latest.json.sig ok")
}

func verify(pubPath, inPath, sigPath string) error {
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
