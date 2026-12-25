package main

import "testing"

func TestRemapCanonicalPseudonymKeysRestoresLocalID(t *testing.T) {
	raw := "worker-desk-1"
	pseudo := publicWorkerPseudoKey(raw)
	remote := workerSettlementState{Workers: map[string]workerSettlementStateEntry{
		pseudo: {SettledHMC: 3.5, LastSettleUnix: 50},
	}}
	local := map[string]workerSettlementStateEntry{raw: {SettledHMC: 1}}
	got := remapCanonicalPseudonymKeys(remote, local, nil)
	if _, ok := got.Workers[raw]; !ok {
		t.Fatalf("pseudonym was not remapped: %#v", got.Workers)
	}
	if _, leaked := got.Workers[pseudo]; leaked {
		t.Fatal("remapped state must not keep the public key beside the raw id")
	}
}
