package chain

import (
	"context"
	"testing"

	"hackme/api/escrowv2"
)

func TestEscrowV2PublicContractHashAndUnregisteredDispatcher(t *testing.T) {
	const addr = "HMC-1111111111111111"
	svc, db := openChainDB(t, "v2-public-contract.db", addr)
	setAccountUnits(t, db, addr, 20*UnitsPerHMC)
	b := escrowv2.Body{OperationID: "op-1", Open: escrowv2.Open{CampaignID: "campaign-1", DebitAddress: addr, DebitUnits: 102, BudgetUnits: 100, RunsPoolUnits: 20, BountyPoolUnits: 80, BudgetRuns: 2, PerRunUnits: 10, EscrowSplit: "20_80", FeeAsset: "HMC", FeeBurnUnits: 1, FeePlatformUnits: 1}}
	before := escrowV2CanonicalSnapshot(t, svc)
	raw, err := b.CanonicalJSON()
	if err != nil {
		t.Fatal(err)
	}
	hash, err := b.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	bt := BlockTx{Kind: escrowv2.Kind, Body: raw}
	if hash != bt.HashHex() {
		t.Fatalf("public %s != committed %s", hash, bt.HashHex())
	}
	if escrowV2CanonicalSnapshot(t, svc) != before {
		t.Fatal("constructing contract changed canonical state")
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	applied, code, err := svc.applyEconomyBlockTx(context.Background(), tx, 1_000_000, 1700000000, bt)
	if applied || code != "unknown_kind" || err == nil {
		t.Fatalf("v2 became registered: %v %s %v", applied, code, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if escrowV2CanonicalSnapshot(t, svc) != before {
		t.Fatal("unregistered dispatcher changed canonical state")
	}
}
