package main

import (
	"testing"

	"hackme/internal/workersettle"
)

// An earlier-sorting sibling with a different payout address must not take the
// folded settler id away from the member that already holds the lifetime accrual.
func TestFleetFoldEarlierSiblingKeepsLifetimeExportKey(t *testing.T) {
	t.Setenv("HACKME_COORDINATOR_AUTO_PRUNE_IDLE", "0")
	const addrA = "0x1111111111111111111111111111111111111111"
	const addrB = "0x2222222222222222222222222222222222222222"
	const units = uint64(1_000_000_000)

	wm := &workManager{
		worker: map[string]workerPayoutStat{
			"rig-gpu1": {PayoutUnits: units, PayoutHMC: 10, PayoutSUP: 2.5, PayoutAddress: addrA},
			"rig-gpu0": {PayoutUnits: 65536, PayoutHMC: 0.00065536, PayoutAddress: addrB},
		},
		abuse:           make(map[string]workerAbuseState),
		active:          make(map[workKey]leaseRecord),
		dropReasonCount: map[string]uint64{},
	}
	out := wm.stats(true)["workers"].(map[string]workerPayoutStat)
	folded := out["rig"]
	if folded.PayoutUnits != units || folded.PayoutAddress != addrA {
		t.Fatalf("lifetime member lost the folded key: %+v", folded)
	}
	if _, ejected := out["rig-gpu1"]; ejected {
		t.Fatal("lifetime member was exported under a fresh settler id")
	}
	sib, ok := out["rig-gpu0"]
	if !ok || sib.PayoutAddress != addrB {
		t.Fatalf("earlier sibling should export separately: %+v", sib)
	}
	d := workersettle.ComputeAccrualDelta(folded.PayoutUnits, units, 0)
	if d.DeltaUnits != 0 {
		t.Fatalf("settled watermark reopened: delta=%d", d.DeltaUnits)
	}
}
