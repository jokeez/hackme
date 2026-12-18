package chain

import "testing"

func TestEscrowOpenV2ActivationGateDefaultOff(t *testing.T) {
	t.Setenv("HACKME_ESCROW_OPEN_V2_ACTIVATION_HEIGHT", "")
	ResetEscrowOpenV2ActivationHeightForTest()
	if EscrowOpenV2ActiveForIndex(0) || EscrowOpenV2ActiveForIndex(1_000_000) {
		t.Fatal("escrow open v2 must be OFF by default")
	}
	if EscrowOpenV2ActivationConfigured() {
		t.Fatal("default sentinel must not count as configured")
	}
	t.Setenv("HACKME_ESCROW_OPEN_V2_ACTIVATION_HEIGHT", "900000")
	ResetEscrowOpenV2ActivationHeightForTest()
	defer ResetEscrowOpenV2ActivationHeightForTest()
	if EscrowOpenV2ActiveForIndex(899_999) {
		t.Fatal("below activation must be inactive")
	}
	if !EscrowOpenV2ActiveForIndex(900_000) || !EscrowOpenV2ActiveForIndex(900_001) {
		t.Fatal("at/above activation must be active")
	}
	if EscrowOpenV2ActiveForIndex(0) {
		t.Fatal("index 0 never active")
	}
	if !EscrowOpenV2ActivationConfigured() {
		t.Fatal("explicit height must count as configured")
	}
	if _, ok := parseEscrowOpenV2SelectionKey("escrow-v2-h-9223372036854775808"); ok {
		t.Fatal("selection height above int64 must be rejected")
	}
	if h, ok := parseEscrowOpenV2SelectionKey("escrow-v2-h-900000"); !ok || h != 900000 {
		t.Fatalf("selection key parse %d %v", h, ok)
	}
}
