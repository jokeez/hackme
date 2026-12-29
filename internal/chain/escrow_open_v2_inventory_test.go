package chain

import (
	"context"
	"testing"
)

func TestInventoryLegacyFuzzEscrowIsReadOnly(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "legacy-inventory.db", owner)
	ctx := context.Background()
	setAccountUnits(t, db, owner, 40*UnitsPerHMC)
	if _, err := db.Exec(`UPDATE wallet SET balance_units=?, balance_hmc=? WHERE id=1`, 40*UnitsPerHMC, 40.0); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenFuzzEscrow(ctx, "legacy-camp", 10.0, 100); err != nil {
		t.Fatal(err)
	}
	before := accountUnits(t, db, owner)
	rows, err := svc.InventoryLegacyFuzzEscrow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range rows {
		if row.CampaignID == "legacy-camp" {
			found = true
			if row.CampaignStatus != "" {
				t.Fatalf("open without campaign status %q", row.CampaignStatus)
			}
			if row.UnpaidRunsUnits == 0 || row.UnpaidBountyUnits == 0 {
				t.Fatalf("unpaid remainder missing: %#v", row)
			}
		}
	}
	if !found {
		t.Fatalf("legacy campaign missing from inventory: %+v", rows)
	}
	if accountUnits(t, db, owner) != before {
		t.Fatal("inventory changed balances")
	}
	var status string
	if err := db.QueryRow(`SELECT status FROM fuzz_campaign_escrow WHERE campaign_id='legacy-camp'`).Scan(&status); err != nil || status != "open" {
		t.Fatalf("inventory mutated escrow status %q %v", status, err)
	}
	plan, err := svc.PlanLegacyFuzzEscrowDrain(ctx)
	if err != nil {
		t.Fatal(err)
	}
	planned := false
	for _, row := range plan {
		if row.CampaignID == "legacy-camp" {
			planned = true
			if row.Action != "hold_for_review" || row.RefundPolicy != "unpaid_only" {
				t.Fatalf("drain plan %#v", row)
			}
		}
	}
	if !planned {
		t.Fatal("legacy campaign missing from drain plan")
	}
	if accountUnits(t, db, owner) != before {
		t.Fatal("drain plan changed balances")
	}
	if err := db.QueryRow(`SELECT status FROM fuzz_campaign_escrow WHERE campaign_id='legacy-camp'`).Scan(&status); err != nil || status != "open" {
		t.Fatalf("drain plan mutated escrow status %q %v", status, err)
	}
}

func TestLegacyDrainPlanHoldsRunningAndClosesIdle(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "legacy-drain-class.db", owner)
	ctx := context.Background()
	setAccountUnits(t, db, owner, 80*UnitsPerHMC)
	if _, err := db.Exec(`UPDATE wallet SET balance_units=?, balance_hmc=? WHERE id=1`, 80*UnitsPerHMC, 80.0); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenFuzzEscrow(ctx, "drain-running", 10.0, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenFuzzEscrow(ctx, "drain-done", 10.0, 100); err != nil {
		t.Fatal(err)
	}
	now := int64(1)
	if _, err := db.Exec(`INSERT INTO fuzz_campaigns(id,campaign_type,status,title,created_at) VALUES
		('drain-running','hunt','running','run',?),
		('drain-done','hunt','completed','done',?)`, now, now); err != nil {
		t.Fatal(err)
	}
	plan, err := svc.PlanLegacyFuzzEscrowDrain(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]LegacyFuzzEscrowDrainPlanRow{}
	for _, row := range plan {
		got[row.CampaignID] = row
	}
	if got["drain-running"].Action != "hold_until_idle" {
		t.Fatalf("running plan %#v", got["drain-running"])
	}
	if got["drain-done"].Action != "close_unpaid_remainder" || got["drain-done"].RefundPolicy != "unpaid_only" {
		t.Fatalf("completed plan %#v", got["drain-done"])
	}
	var open int
	if err := db.QueryRow(`SELECT COUNT(*) FROM fuzz_campaign_escrow WHERE status='open'`).Scan(&open); err != nil || open != 2 {
		t.Fatalf("classified plan mutated open rows %d %v", open, err)
	}
}

func TestLegacyDrainPlanHoldsPausedCampaign(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "legacy-drain-paused.db", owner)
	ctx := context.Background()
	setAccountUnits(t, db, owner, 40*UnitsPerHMC)
	if _, err := db.Exec(`UPDATE wallet SET balance_units=?, balance_hmc=? WHERE id=1`, 40*UnitsPerHMC, 40.0); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenFuzzEscrow(ctx, "drain-paused", 10.0, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO fuzz_campaigns(id,campaign_type,status,title,created_at) VALUES
		('drain-paused','hunt','paused','pause',1)`); err != nil {
		t.Fatal(err)
	}
	plan, err := svc.PlanLegacyFuzzEscrowDrain(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan) != 1 || plan[0].Action != "hold_until_idle" {
		t.Fatalf("paused plan %#v", plan)
	}
}

func TestInventoryOpenFuzzEscrowV2IsReadOnlyAndSeparateFromLegacy(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "v2-open-inventory.db", owner)
	ctx := context.Background()
	setAccountUnits(t, db, owner, 80*UnitsPerHMC)
	if _, err := db.Exec(`UPDATE wallet SET balance_units=?, balance_hmc=? WHERE id=1`, 80*UnitsPerHMC, 80.0); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenFuzzEscrow(ctx, "legacy-open", 10.0, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenFuzzEscrow(ctx, "v2-open", 10.0, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO fuzz_escrow_open_receipts(operation_id, campaign_id, body_hash, outcome, block_index, block_time)
		VALUES ('op-v2-open', 'v2-open', 'hash-v2-open', 'accepted', 645001, 1)`); err != nil {
		t.Fatal(err)
	}
	before := accountUnits(t, db, owner)
	legacy, err := svc.InventoryLegacyFuzzEscrow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	v2, err := svc.InventoryOpenFuzzEscrowV2(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(legacy) != 1 || legacy[0].CampaignID != "legacy-open" {
		t.Fatalf("legacy inventory %#v", legacy)
	}
	if len(v2) != 1 || v2[0].CampaignID != "v2-open" {
		t.Fatalf("v2 inventory %#v", v2)
	}
	if accountUnits(t, db, owner) != before {
		t.Fatal("v2 inventory changed balances")
	}
	var open int
	if err := db.QueryRow(`SELECT COUNT(*) FROM fuzz_campaign_escrow WHERE status='open'`).Scan(&open); err != nil || open != 2 {
		t.Fatalf("inventory mutated open rows %d %v", open, err)
	}
}

func TestInventoryIncludesBountyPaidRemainder(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "inventory-bounty-paid.db", owner)
	ctx := context.Background()
	setAccountUnits(t, db, owner, 80*UnitsPerHMC)
	if _, err := db.Exec(`UPDATE wallet SET balance_units=?, balance_hmc=? WHERE id=1`, 80*UnitsPerHMC, 80.0); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenFuzzEscrow(ctx, "legacy-bounty-paid", 10.0, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenFuzzEscrow(ctx, "v2-bounty-paid", 10.0, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO fuzz_escrow_open_receipts(operation_id, campaign_id, body_hash, outcome, block_index, block_time)
		VALUES ('op-v2-bounty', 'v2-bounty-paid', 'hash-v2-bounty', 'accepted', 645001, 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE fuzz_campaign_escrow SET status='bounty_paid' WHERE campaign_id IN ('legacy-bounty-paid','v2-bounty-paid')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO fuzz_campaigns(id,campaign_type,status,title,created_at) VALUES
		('legacy-bounty-paid','hunt','completed','legacy',1),
		('v2-bounty-paid','hunt','running','v2',1)`); err != nil {
		t.Fatal(err)
	}
	before := accountUnits(t, db, owner)
	legacy, err := svc.InventoryLegacyFuzzEscrow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	v2, err := svc.InventoryOpenFuzzEscrowV2(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(legacy) != 1 || legacy[0].CampaignID != "legacy-bounty-paid" || legacy[0].Status != "bounty_paid" {
		t.Fatalf("legacy bounty_paid remainder missing: %#v", legacy)
	}
	if legacy[0].UnpaidRunsUnits == 0 && legacy[0].UnpaidBountyUnits == 0 {
		t.Fatalf("bounty_paid remainder reported as empty: %#v", legacy[0])
	}
	if len(v2) != 1 || v2[0].CampaignID != "v2-bounty-paid" || v2[0].Status != "bounty_paid" {
		t.Fatalf("v2 bounty_paid remainder missing: %#v", v2)
	}
	legacyPlan, err := svc.PlanLegacyFuzzEscrowDrain(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(legacyPlan) != 1 || legacyPlan[0].Action != "close_unpaid_remainder" {
		t.Fatalf("legacy bounty_paid drain %#v", legacyPlan)
	}
	v2Plan, err := svc.PlanOpenFuzzEscrowV2Drain(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(v2Plan) != 1 || v2Plan[0].Action != "hold_until_idle" {
		t.Fatalf("running v2 bounty_paid drain %#v", v2Plan)
	}
	if accountUnits(t, db, owner) != before {
		t.Fatal("bounty_paid inventory changed balances")
	}
}
