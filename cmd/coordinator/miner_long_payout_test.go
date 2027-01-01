package main

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"hackme/internal/chain"
	"hackme/internal/poolfuzz"
)

func longAddrOf(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return "HMC-" + hex.EncodeToString(sum[:])
}

func TestPayoutAddressForMinerKeepsExactOwnedForm(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	short := signerAddr(pub)
	long := longAddrOf(pub)

	got, ok := payoutAddressForMiner(pubHex, "")
	if !ok || got != short {
		t.Fatalf("empty hint must lock short, got %q ok=%v", got, ok)
	}
	got, ok = payoutAddressForMiner(pubHex, long)
	if !ok || got != long {
		t.Fatalf("owned long must stay long, got %q ok=%v", got, ok)
	}
	if strings.HasPrefix(got, short) && got != long {
		t.Fatal("long payout must not be truncated")
	}
	forged := short + strings.Repeat("0", 48)
	if forged == long {
		forged = short + strings.Repeat("1", 48)
	}
	if _, ok := payoutAddressForMiner(pubHex, forged); ok {
		t.Fatal("forged long with matching prefix must be rejected")
	}
	if _, ok := payoutAddressForMiner(pubHex, "HMC-ffffffffffffffff"); ok {
		t.Fatal("foreign short must be rejected")
	}
}

func TestEmptyClaimHintLocksShortNotLong(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	short := signerAddr(pub)
	long := longAddrOf(pub)
	wm := &workManager{
		hybridSignerEnabled: true,
		claimRequirePubKey:  true,
		worker:              map[string]workerPayoutStat{},
	}
	if ok, reason := wm.checkClaimMinerIdentity("rig-empty", pubHex, ""); !ok {
		t.Fatalf("empty hint claim: %s", reason)
	}
	wm.bindClaimPayout("rig-empty", pubHex, "")
	got := wm.lockedPayoutAddress("rig-empty")
	if got != short {
		t.Fatalf("empty claim hint lock=%q want short %q", got, short)
	}
	if chain.IsLongAddress(got) || got == long {
		t.Fatal("empty claim hint must not become an independent long payout identity")
	}
}

func TestClaimLongAddressLocksExactForm(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	long := longAddrOf(pub)
	short := signerAddr(pub)
	wm := &workManager{
		hybridSignerEnabled: true,
		claimRequirePubKey:  true,
		worker:              map[string]workerPayoutStat{},
	}
	if ok, reason := wm.checkClaimMinerIdentity("rig-long", pubHex, long); !ok {
		t.Fatalf("owned long claim: %s", reason)
	}
	wm.bindClaimPayout("rig-long", pubHex, long)
	if got := wm.lockedPayoutAddress("rig-long"); got != long {
		t.Fatalf("lock=%q want long %q", got, long)
	}
	// Same key may later present the short form. The long lock stays.
	if ok, reason := wm.checkClaimMinerIdentity("rig-long", pubHex, short); !ok {
		t.Fatalf("short sibling of locked long: %s", reason)
	}
	wm.bindClaimPayout("rig-long", pubHex, short)
	if got := wm.lockedPayoutAddress("rig-long"); got != long {
		t.Fatalf("short sibling rebound lock to %q", got)
	}
}

func TestExistingShortLockSurvivesLongSiblingClaim(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	short := signerAddr(pub)
	long := longAddrOf(pub)
	wm := &workManager{
		hybridSignerEnabled: true,
		claimRequirePubKey:  true,
		worker: map[string]workerPayoutStat{
			"rig-short": {PayoutAddress: short},
		},
	}
	if ok, reason := wm.checkClaimMinerIdentity("rig-short", pubHex, long); !ok {
		t.Fatalf("owned long against short lock: %s", reason)
	}
	wm.bindClaimPayout("rig-short", pubHex, long)
	if got := wm.lockedPayoutAddress("rig-short"); got != short {
		t.Fatalf("existing short lock changed to %q", got)
	}
}

func TestByWalletDoesNotAliasLongAndShort(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	short := signerAddr(pub)
	long := longAddrOf(pub)
	wm := &workManager{
		worker: map[string]workerPayoutStat{
			"rig": {PayoutAddress: short, LastSeenUnix: time.Now().Unix()},
		},
	}
	if n := len(wm.workersByPayoutAddress(short)); n != 1 {
		t.Fatalf("short lookup count=%d", n)
	}
	if n := len(wm.workersByPayoutAddress(long)); n != 0 {
		t.Fatalf("long lookup must not alias short lock, count=%d", n)
	}
}

func TestFuzzSubmitAcceptsOwnedLongAndSharesNonceLane(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	pubHex := hex.EncodeToString(pub)
	long := longAddrOf(pub)
	short := signerAddr(pub)
	wm := &workManager{
		hybridSignerEnabled:  true,
		acceptedSubmitNonces: make(map[string]struct{}),
		signedSubmitNonceMax: make(map[string]uint64),
	}
	payload := poolfuzz.SubmitSignPayload{
		WorkerID: "w-long", CampaignID: "c1", ItemID: 1, InputN: 1, ActualInput: 2, CheckResult: 0, SubmitNonce: 3,
	}
	body := canonFuzzSign(payload)
	sig := hex.EncodeToString(ed25519.Sign(priv, body))
	ok, reason, payout := wm.validateFuzzHybridSignature(fuzzSubmitAuth{
		WorkerID: "w-long", MinerAddress: long, MinerPubKey: pubHex, MinerSig: sig, SubmitNonce: 3,
	}, body)
	if !ok || payout != long {
		t.Fatalf("owned long submit: ok=%v reason=%q payout=%q", ok, reason, payout)
	}
	wm.commitFuzzHybridNonce(payout, 3)

	payload.SubmitNonce = 3
	body = canonFuzzSign(payload)
	sig = hex.EncodeToString(ed25519.Sign(priv, body))
	ok, reason, _ = wm.validateFuzzHybridSignature(fuzzSubmitAuth{
		WorkerID: "w-long", MinerAddress: short, MinerPubKey: pubHex, MinerSig: sig, SubmitNonce: 3,
	}, body)
	if ok || reason != "replay" {
		t.Fatalf("short sibling must share nonce lane: ok=%v reason=%q", ok, reason)
	}

	forged := short + strings.Repeat("ab", 24)
	if forged == long {
		forged = short + strings.Repeat("cd", 24)
	}
	payload.SubmitNonce = 4
	body = canonFuzzSign(payload)
	sig = hex.EncodeToString(ed25519.Sign(priv, body))
	ok, reason, _ = wm.validateFuzzHybridSignature(fuzzSubmitAuth{
		WorkerID: "w-long", MinerAddress: forged, MinerPubKey: pubHex, MinerSig: sig, SubmitNonce: 4,
	}, body)
	if ok || reason != "pubkey_address_mismatch" {
		t.Fatalf("forged long: ok=%v reason=%q", ok, reason)
	}
}

func TestLockedPayoutDestinationKeepsBoundForm(t *testing.T) {
	short := "HMC-aaaaaaaaaaaaaaaa"
	long := "HMC-" + strings.Repeat("ab", 32)
	if got := lockedPayoutDestination(short, "", long); got != short {
		t.Fatalf("short lock must stay the payout destination, got %q", got)
	}
	if got := lockedPayoutDestination(long, "", short); got != long {
		t.Fatalf("long lock must stay the payout destination, got %q", got)
	}
	if got := lockedPayoutDestination("", short, long); got != short {
		t.Fatalf("memory lock must stay the payout destination, got %q", got)
	}
	if got := lockedPayoutDestination("", "", long); got != long {
		t.Fatalf("unlocked submit keeps the presented form, got %q", got)
	}
}

func TestFuzzSubmitShortLockAcceptsLongSibling(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	short := signerAddr(pub)
	long := longAddrOf(pub)
	if !payoutSubmitMatchesLock(short, long, hex.EncodeToString(pub)) {
		t.Fatal("owned long must match existing short lock of the same key")
	}
	other, _, _ := ed25519.GenerateKey(nil)
	if payoutSubmitMatchesLock(short, longAddrOf(other), hex.EncodeToString(pub)) {
		t.Fatal("foreign long must not match short lock")
	}
	_ = priv
	if !chain.IsLongAddress(long) || !chain.IsLegacyAddress(short) {
		t.Fatal("test addresses malformed")
	}
}
