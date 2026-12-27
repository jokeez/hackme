package hunt

import (
	"testing"
)

func TestMintingHubIgnoresIsolateAndSandboxOptOut(t *testing.T) {
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "1")
	t.Setenv("HACKME_HUNT_ISOLATE_STRICT", "0")
	t.Setenv("HACKME_HUNT_ISOLATE_REQUIRE", "0")
	t.Setenv("HACKME_HUNT_BUILD_SANDBOX", "0")
	if !IsolateStrict() {
		t.Fatal("minting hub must keep isolate STRICT on")
	}
	if !IsolateRequired() {
		t.Fatal("minting hub must keep isolate REQUIRE on")
	}
	if !BuildSandboxEnabled() {
		t.Fatal("minting hub must keep harness build sandbox on")
	}
	if HuntCageOptOutAllowed() {
		t.Fatal("minting hub must not allow cage opt-out")
	}
}

func TestCoordinatorForceIgnoresIsolateOptOut(t *testing.T) {
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "")
	t.Setenv("HACKME_HUNT_ISOLATE_STRICT", "0")
	t.Setenv("HACKME_HUNT_BUILD_SANDBOX", "0")
	if IsolateStrict() {
		t.Fatal("desk isolate opt-out should apply before coordinator force")
	}
	ForceProductionHuntCage()
	t.Cleanup(func() { productionHuntCage.Store(false) })
	if !IsolateStrict() || !BuildSandboxEnabled() {
		t.Fatal("coordinator process must ignore isolate/sandbox opt-out")
	}
}

func TestForcedHuntCageIgnoresDeskOptOut(t *testing.T) {
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "")
	t.Setenv("HACKME_HUNT_ISOLATE_STRICT", "0")
	t.Setenv("HACKME_HUNT_BUILD_SANDBOX", "0")
	if IsolateStrict() || BuildSandboxEnabled() {
		t.Fatal("desk opt-out should apply outside paid/CI Hunt")
	}
	defer withForcedHuntCage()()
	if !IsolateStrict() || !IsolateRequired() || !BuildSandboxEnabled() {
		t.Fatal("paid/CI Hunt must ignore desk cage opt-out")
	}
}

func skipUnlessHuntCage(t *testing.T) {
	t.Helper()
	if !BubblewrapWorking() {
		t.Skip("paid/CI Hunt requires a working bwrap cage")
	}
}
