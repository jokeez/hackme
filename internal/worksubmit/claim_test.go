package worksubmit

import "testing"

func TestCanonicalClaimBytesBindsLaneAndBatch(t *testing.T) {
	a := CanonicalClaimBytes("rig", 4, 9, "fuzz")
	b := CanonicalClaimBytes("rig", 4, 9, "poh")
	c := CanonicalClaimBytes("rig", 8, 9, "fuzz")
	if string(a) == string(b) || string(a) == string(c) {
		t.Fatalf("claim bytes must bind lane and batch: %s %s %s", a, b, c)
	}
}
