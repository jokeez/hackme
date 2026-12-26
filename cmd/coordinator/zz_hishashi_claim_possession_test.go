package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"path/filepath"
	"testing"
	"time"

	"hackme/internal/lanpool"
	"hackme/internal/store"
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

func TestClaimPossessionIgnoresRegistryIPAfterRestart(t *testing.T) {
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
	if reason != "" {
		t.Fatalf("registry IP must not decide an unsigned first claim: %q", reason)
	}
	wm.worker["victim-rig"] = workerPayoutStat{LastClientIP: "203.0.113.10"}
	_, reason = wm.checkClaimPossession("victim-rig", "", "", "", 0, 1000, "poh", "198.51.100.7")
	if reason != "claim_signature_required" {
		t.Fatalf("rebound registry IP must not override the recorded submit IP: %q", reason)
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
		t.Fatalf("loopback registry IP must not lock an unsigned first claim: %q", reason)
	}
}

func TestWorkerLeaseCallerIgnoresRegistryIPAfterRestart(t *testing.T) {
	reg := lanpool.NewRegistry()
	if err := reg.Upsert("203.0.113.10:9", lanpool.PushWorkBody{WorkerID: "lease-owner", HashrateGHS: 1}); err != nil {
		t.Fatal(err)
	}
	wm := &workManager{worker: map[string]workerPayoutStat{}, peerReg: reg}
	if !wm.workerLeaseCallerOK("lease-owner", "198.51.100.9") {
		t.Fatal("first corpus caller binds its own IP when none is recorded")
	}
	if wm.workerLeaseCallerOK("lease-owner", "203.0.113.10") {
		t.Fatal("registry IP must not override the IP bound by the first corpus caller")
	}
}

func TestClaimPossessionRestoresClientIPAfterRestart(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "claim-ip.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	wm := &workManager{hybridSignerStrict: true, worker: map[string]workerPayoutStat{}, claimNonceSeen: map[string]uint64{}}
	wm.attachDedupDB(db)
	wm.noteWorkerClientIP("victim-rig", "203.0.113.10")
	wm.persistWorkerAccrual("victim-rig", true)

	wm2 := &workManager{hybridSignerStrict: true, worker: map[string]workerPayoutStat{}, claimNonceSeen: map[string]uint64{}}
	wm2.attachDedupDB(db)
	_, reason := wm2.checkClaimPossession("victim-rig", "", "", "", 0, 1000, "poh", "198.51.100.7")
	if reason != "claim_signature_required" {
		t.Fatalf("restart must keep the recorded claim IP, got %q", reason)
	}
	_, reason = wm2.checkClaimPossession("victim-rig", "", "", "", 0, 1000, "poh", "203.0.113.10")
	if reason != "" {
		t.Fatalf("same IP after restart must stay compatible: %q", reason)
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
