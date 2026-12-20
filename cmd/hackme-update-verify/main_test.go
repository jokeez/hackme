package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
)

func TestVerifyAcceptsMatchingSignature(t *testing.T) {
	dir := t.TempDir()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	pubPath := filepath.Join(dir, "pub.pem")
	if err := os.WriteFile(pubPath, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o644); err != nil {
		t.Fatal(err)
	}
	msg := []byte("{\"version\":\"0.1.0\"}\n")
	inPath := filepath.Join(dir, "latest.json")
	if err := os.WriteFile(inPath, msg, 0o644); err != nil {
		t.Fatal(err)
	}
	sigPath := filepath.Join(dir, "latest.json.sig")
	if err := os.WriteFile(sigPath, ed25519.Sign(priv, msg), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := verify(pubPath, inPath, sigPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inPath, []byte("{\"version\":\"tampered\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := verify(pubPath, inPath, sigPath); err == nil {
		t.Fatal("tampered payload must fail")
	}
}
