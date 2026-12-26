package main

import "testing"

func TestFleetFoldSummedAddressBeatsSingleForeignRow(t *testing.T) {
	t.Setenv("HACKME_COORDINATOR_AUTO_PRUNE_IDLE", "0")
	const fleet = "HMC-aaaaaaaaaaaaaaaa"
	const foreign = "HMC-bbbbbbbbbbbbbbbb"
	wm := &workManager{
		worker: map[string]workerPayoutStat{
			"rig-gpu0": {PayoutUnits: 40, PayoutHMC: 0.0000004, PayoutAddress: fleet},
			"rig-gpu1": {PayoutUnits: 40, PayoutHMC: 0.0000004, PayoutAddress: fleet},
			"rig-gpu2": {PayoutUnits: 50, PayoutHMC: 0.0000005, PayoutAddress: foreign},
		},
		abuse:           make(map[string]workerAbuseState),
		active:          make(map[workKey]leaseRecord),
		dropReasonCount: map[string]uint64{},
	}
	out := wm.stats(true)["workers"].(map[string]workerPayoutStat)
	folded := out["rig"]
	if folded.PayoutAddress != fleet || folded.PayoutUnits != 80 {
		t.Fatalf("summed fleet lost the folded key: %+v", folded)
	}
	sib, ok := out["rig-gpu2"]
	if !ok || sib.PayoutAddress != foreign {
		t.Fatalf("foreign sibling should export separately: %+v", sib)
	}
	if _, ejected := out["rig-gpu0"]; ejected {
		t.Fatal("fleet member was ejected onto a fresh settler id")
	}
}

func TestFleetAddressConflictsCountsCurrentRebuildOnly(t *testing.T) {
	t.Setenv("HACKME_COORDINATOR_AUTO_PRUNE_IDLE", "0")
	wm := &workManager{
		worker: map[string]workerPayoutStat{
			"rig-gpu0": {PayoutUnits: 10, PayoutAddress: "HMC-aaaaaaaaaaaaaaaa"},
			"rig-gpu1": {PayoutUnits: 10, PayoutAddress: "HMC-bbbbbbbbbbbbbbbb"},
		},
		abuse:           make(map[string]workerAbuseState),
		active:          make(map[workKey]leaseRecord),
		dropReasonCount: map[string]uint64{},
	}
	firstOut := wm.stats(true)
	first := wm.fleetAddressConflicts
	secondOut := wm.stats(true)
	if first == 0 {
		t.Fatal("expected a conflict on the split fleet")
	}
	if wm.fleetAddressConflicts != first {
		t.Fatalf("conflict counter grew across rebuilds: %d then %d", first, wm.fleetAddressConflicts)
	}
	if got, _ := firstOut["fleet_address_conflicts"].(uint64); got != first {
		t.Fatalf("stats response conflicts=%v want %d", firstOut["fleet_address_conflicts"], first)
	}
	if got, _ := secondOut["fleet_address_conflicts"].(uint64); got != first {
		t.Fatalf("second stats response conflicts=%v want %d", secondOut["fleet_address_conflicts"], first)
	}
}
