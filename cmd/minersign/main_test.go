package main

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"hackme/internal/worksubmit"
)

func TestCanonicalClaimBytesVerify(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	msg := worksubmit.CanonicalClaimBytes("worker-shannon", 33554432, 99, "poh")
	sig := ed25519.Sign(priv, msg)
	if !ed25519.Verify(pub, msg, sig) {
		t.Fatal("claim verify failed")
	}
	other := worksubmit.CanonicalClaimBytes("worker-shannon", 33554432, 99, "fuzz")
	if ed25519.Verify(pub, other, sig) {
		t.Fatal("poh claim signature must not verify on the fuzz lane")
	}
}

func TestPresentedMinerAddressHonorsLongForm(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	short := deriveAddress(pub)
	long := deriveLongAddress(pub)
	sum := sha256.Sum256(pub)
	wantLong := "HMC-" + hex.EncodeToString(sum[:])
	if short == long || len(short) != 20 || len(long) != 68 {
		t.Fatalf("derived forms short=%q long=%q", short, long)
	}
	if long != wantLong {
		t.Fatalf("long form %q must be the full pubkey hash %q", long, wantLong)
	}
	t.Setenv("HACKME_MINER_ADDRESS_FORM", "")
	if got := presentedMinerAddress(pub); got != short {
		t.Fatalf("default form %q want short %q", got, short)
	}
	t.Setenv("HACKME_MINER_ADDRESS_FORM", "long")
	if got := presentedMinerAddress(pub); got != long {
		t.Fatalf("long form %q want %q", got, long)
	}
	if strings.HasPrefix(presentedMinerAddress(pub), short) && presentedMinerAddress(pub) != long {
		t.Fatal("long form must not be truncated to the short sibling")
	}
}

func TestMinerSignCanonicalVerifies(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	p := worksubmit.SignPayload{
		WorkerID:    "w1",
		BaseNonce:   1,
		BatchSize:   100,
		WorkID:      "w1:1+100",
		Attempts:    100,
		Found:       false,
		FoundNonce:  0,
		ResultHash:  "",
		ProofHash:   "",
		SubmitNonce: 9,
	}
	msg := p.CanonicalJSON()
	sig := ed25519.Sign(priv, msg)
	if !ed25519.Verify(pub, msg, sig) {
		t.Fatal("verify failed")
	}
	if strings.Contains(string(msg), " ") {
		t.Fatalf("unexpected whitespace in canonical JSON: %q", msg)
	}
}
