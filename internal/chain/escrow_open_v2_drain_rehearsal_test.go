package chain

import (
	"context"
	"testing"
)

func TestLegacyDrainCloseRehearsalUnpaidOnly(t *testing.T) {
	activateEconomyForTest(t)
	t.Setenv("HACKME_ESCROW_OPEN_V2_ACTIVATION_HEIGHT", "")
	ResetEscrowOpenV2ActivationHeightForTest()
	t.Cleanup(ResetEscrowOpenV2ActivationHeightForTest)

	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "legacy-drain-rehearsal.db", owner)
	ctx := context.Background()
	setAccountUnits(t, db, owner, 40*UnitsPerHMC)
	if _, err := db.Exec(`UPDATE wallet SET balance_units=?, balance_hmc=? WHERE id=1`, 40*UnitsPerHMC, 40.0); err != nil {
		t.Fatal(err)
	}
	opened, err := svc.OpenFuzzEscrow(ctx, "drain-legacy", 10.0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO fuzz_campaigns(id,campaign_type,status,title,created_at) VALUES ('drain-legacy','fuzz','completed','drain',1)`); err != nil {
		t.Fatal(err)
	}
	appendTestPoH(t, svc)
	plan, err := svc.PlanLegacyFuzzEscrowDrain(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range plan {
		if row.CampaignID == "drain-legacy" {
			found = true
			if row.Action != "close_unpaid_remainder" || row.RefundPolicy != "unpaid_only" {
				t.Fatalf("drain plan %#v", row)
			}
		}
	}
	if !found {
		t.Fatal("open legacy row missing from drain plan")
	}
	beforeClose := accountUnits(t, db, owner)
	closed, err := svc.CancelFuzzEscrow(ctx, "drain-legacy")
	if err != nil {
		t.Fatal(err)
	}
	if closed.Status != "closed" {
		t.Fatalf("close status %s", closed.Status)
	}
	queued, err := svc.FuzzEscrowCloseQueued(ctx, "drain-legacy")
	if err != nil {
		t.Fatal(err)
	}
	row, err := svc.GetFuzzEscrow(ctx, "drain-legacy")
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != "closed" && !queued {
		t.Fatalf("close neither applied nor queued: status=%s queued=%v", row.Status, queued)
	}
	appendTestPoH(t, svc)
	queued, err = svc.FuzzEscrowCloseQueued(ctx, "drain-legacy")
	if err != nil || queued {
		t.Fatalf("close stayed queued after inclusion: %v %v", queued, err)
	}
	after, err := svc.InventoryLegacyFuzzEscrow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range after {
		if row.CampaignID == "drain-legacy" {
			t.Fatal("closed legacy row stayed in inventory")
		}
	}
	afterClose := accountUnits(t, db, owner)
	if afterClose <= beforeClose {
		t.Fatalf("unpaid remainder was not returned: %d -> %d", beforeClose, afterClose)
	}
	if afterClose-beforeClose > HMCToUnits(opened.BudgetHMC)+HMCToUnits(BaseRewardForBlockIndex(2))+HMCToUnits(1) {
		t.Fatalf("drain refunded more than unpaid remainder plus block reward: %d", afterClose-beforeClose)
	}
	again, err := svc.CancelFuzzEscrow(ctx, "drain-legacy")
	if err != nil {
		t.Fatal(err)
	}
	if again.Status != "closed" {
		t.Fatalf("second close status %s", again.Status)
	}
	if accountUnits(t, db, owner) != afterClose {
		t.Fatal("second close refunded again")
	}
}
