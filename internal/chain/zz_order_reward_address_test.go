package chain

import "testing"

// The order-reward credit in AppendPoHBlock pays out of customer order escrow and
// decrements the escrow counter whether or not the address can ever be spent from.
// From the Economics v2 height it requires IsValidAddress; before it, prefix only,
// because pre-v2 blocks are already on the chain and must keep replaying.
//
// This pins the predicate, not the block path: it is the set of header strings the
// v2 branch accepts and rejects.
func TestOrderRewardMinerAddressPredicate(t *testing.T) {
	// The activation height is 0 — v2 inactive — in a bare process: mainnet gets it
	// from locked chain meta, and AppendPoHBlock warms that override through
	// validateV2HeaderQ before it reaches the reward credit. Set it here so the gate
	// can be asserted at all.
	t.Setenv("HACKME_ECONOMICS_V2_ACTIVATION_HEIGHT", "550000")
	ResetEconomicsV2ActivationHeightForTest()
	t.Cleanup(ResetEconomicsV2ActivationHeightForTest)

	for _, tc := range []struct {
		addr string
		ok   bool
		why  string
	}{
		{"HMC-dd2d1608462c378c", true, "legacy: HMC- + 16 lowercase hex"},
		{"HMC-" + "e55dff78252ef2f6e20c841d43d39e04e9479ed86f0ff17107f0b7e2df0f50d3", true, "long: HMC- + 64 lowercase hex"},
		{"HMC-dd2d1608462c378", false, "15 hex — the shape that stranded 60 HMC on 2026-11-07"},
		{"HMC-dd2d1608462c378cc", false, "17 hex"},
		{"HMC-DD2D1608462C378C", false, "uppercase hex is a different, unspendable string"},
		{"HMC-poolworker1", false, "prefix plus a label, which the old check accepted"},
		{"HMC-", false, "prefix alone"},
		{"", false, "empty"},
	} {
		if got := IsValidAddress(tc.addr); got != tc.ok {
			t.Errorf("IsValidAddress(%q) = %v, want %v (%s)", tc.addr, got, tc.ok, tc.why)
		}
	}
	// The gate itself: mainnet is long past the activation height, so the strict
	// branch is the live one, and genesis-era indexes keep the loose rule.
	act := EconomicsV2ActivationHeight()
	if act == 0 {
		t.Fatal("no Economics v2 activation height configured")
	}
	if !LongAddressesActiveForIndex(act) {
		t.Errorf("v2 must be active at its activation height %d", act)
	}
	if act > 1 && LongAddressesActiveForIndex(act-1) {
		t.Errorf("v2 must not be active one block before %d", act)
	}
}
