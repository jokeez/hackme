package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"testing"
	"time"

	"hackme/internal/lanpool"
	"hackme/internal/worksubmit"
)

func TestClaimPossessionRejectsForeignIPWithoutSignature(t *testing.T) {
	wm := &workManager{
		hybridSignerStrict: true,
		worker: map[string]workerPayoutStat{
			"victim-rig": {LastClientIP: "203.0.113.10", LastSeenUnix: time.Now().Unix()},
		},
		claimNonceSeen: map[string]uint64{},
	}
	_, reason := wm.checkClaimPossession("victim-rig", "", "", "", 0, 1000, "poh", "198.51.100.7")
	if reason != "claim_signature_required" {
		t.Fatalf("foreign unsigned claim: %q", reason)
	}
	_, reason = wm.checkClaimPossession("victim-rig", "", "", "", 0, 1000, "poh", "203.0.113.10")
	if reason != "" {
		t.Fatalf("same-ip legacy claim must stay compatible: %q", reason)
	}
}

func TestClaimPossessionAcceptsFreshSignatureAndRejectsReplay(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	wm := &workManager{hybridSignerStrict: true, worker: map[string]workerPayoutStat{}, claimNonceSeen: map[string]uint64{}}
	nonce := uint64(time.Now().UnixNano())
	sig := hex.EncodeToString(ed25519.Sign(priv, worksubmit.CanonicalClaimBytes("rig-a", 1000, nonce, "poh")))
	signed, reason := wm.checkClaimPossession("rig-a", hex.EncodeToString(pub), sig, "ed25519", nonce, 1000, "poh", "203.0.113.4")
	if !signed || reason != "" {
		t.Fatalf("signed claim rejected: signed=%v reason=%q", signed, reason)
	}
	_, reason = wm.checkClaimPossession("rig-a", hex.EncodeToString(pub), sig, "ed25519", nonce, 1000, "poh", "203.0.113.4")
	if reason != "claim_nonce_replay" {
		t.Fatalf("replay: %q", reason)
	}
}

func TestClaimPossessionUsesRegistryIPAfterRestart(t *testing.T) {
	reg := lanpool.NewRegistry()
	if err := reg.Upsert("203.0.113.10:9", lanpool.PushWorkBody{WorkerID: "victim-rig", HashrateGHS: 1}); err != nil {
		t.Fatal(err)
	}
	wm := &workManager{
		hybridSignerStrict: true,
		worker:             map[string]workerPayoutStat{},
		claimNonceSeen:     map[string]uint64{},
		peerReg:            reg,
	}
	_, reason := wm.checkClaimPossession("victim-rig", "", "", "", 0, 1000, "poh", "198.51.100.7")
	if reason != "claim_signature_required" {
		t.Fatalf("registry IP must block a foreign unsigned claim after restart: %q", reason)
	}
}

func TestClaimPossessionIgnoresLoopbackRegistryIP(t *testing.T) {
	reg := lanpool.NewRegistry()
	if err := reg.Upsert("127.0.0.1:9", lanpool.PushWorkBody{WorkerID: "victim-rig", HashrateGHS: 1}); err != nil {
		t.Fatal(err)
	}
	wm := &workManager{
		hybridSignerStrict: true,
		worker:             map[string]workerPayoutStat{},
		claimNonceSeen:     map[string]uint64{},
		peerReg:            reg,
	}
	_, reason := wm.checkClaimPossession("victim-rig", "", "", "", 0, 1000, "poh", "203.0.113.10")
	if reason != "" {
		t.Fatalf("loopback proxy IP must not lock an unsigned claim: %q", reason)
	}
}

func TestWorkerLeaseCallerUsesRegistryIPAfterRestart(t *testing.T) {
	reg := lanpool.NewRegistry()
	if err := reg.Upsert("203.0.113.10:9", lanpool.PushWorkBody{WorkerID: "lease-owner", HashrateGHS: 1}); err != nil {
		t.Fatal(err)
	}
	wm := &workManager{worker: map[string]workerPayoutStat{}, peerReg: reg}
	if wm.workerLeaseCallerOK("lease-owner", "198.51.100.9") {
		t.Fatal("registry IP must block a foreign corpus caller after restart")
	}
	if !wm.workerLeaseCallerOK("lease-owner", "203.0.113.10") {
		t.Fatal("lease owner IP from the registry must pass")
	}
}

func TestWorkerLeaseCallerRejectsOtherIP(t *testing.T) {
	wm := &workManager{worker: map[string]workerPayoutStat{
		"lease-owner": {LastClientIP: "203.0.113.10"},
	}}
	if wm.workerLeaseCallerOK("lease-owner", "198.51.100.9") {
		t.Fatal("corpus caller from another IP must be rejected")
	}
	if !wm.workerLeaseCallerOK("lease-owner", "203.0.113.10") {
		t.Fatal("lease owner IP must pass")
	}
	if wm.workerLeaseCallerOK("lease-owner", "") {
		t.Fatal("empty caller IP must not pass once the owner IP is recorded")
	}
}
