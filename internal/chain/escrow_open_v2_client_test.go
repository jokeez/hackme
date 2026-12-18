package chain

import (
	"context"
	"testing"

	"hackme/internal/fuzzescrow"
)

func TestEscrowOpenV2RequiredDefaultOff(t *testing.T) {
	t.Setenv("HACKME_ESCROW_OPEN_V2_ACTIVATION_HEIGHT", "")
	ResetEscrowOpenV2ActivationHeightForTest()
	t.Cleanup(ResetEscrowOpenV2ActivationHeightForTest)

	const owner = "HMC-1111111111111111"
	svc, _ := openChainDB(t, "v2-required-default.db", owner)
	if svc.EscrowOpenV2RequiredForNextBlock(context.Background()) {
		t.Fatal("unset activation must keep legacy opens")
	}
}

func TestOpenFuzzEscrowRefusedWhenV2Required(t *testing.T) {
	activateEscrowOpenV2ForTest(t)
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "v2-legacy-refuse.db", owner)
	setAccountUnits(t, db, owner, 40*UnitsPerHMC)
	if _, err := db.Exec(`UPDATE wallet SET balance_units=?, balance_hmc=? WHERE id=1`, 40*UnitsPerHMC, 40.0); err != nil {
		t.Fatal(err)
	}
	if !svc.EscrowOpenV2RequiredForNextBlock(context.Background()) {
		t.Fatal("configured height 1 must require v2 for the next block")
	}
	if _, err := svc.OpenFuzzEscrow(context.Background(), "legacy-refused", 10, 100); err == nil {
		t.Fatal("legacy open succeeded after v2 became required")
	}
	body, debit, err := svc.BuildEscrowOpenV2FromPrice(context.Background(), "priced-v2", "", 10, 100, fuzzescrow.EscrowSplit2080, FeeAssetHMC)
	if err != nil {
		t.Fatal(err)
	}
	if debit == "" || body.Open.DebitAddress != debit || body.Open.PayerAddress != "" {
		t.Fatalf("self-funded body %+v owner %s", body.Open, debit)
	}
	if _, _, err := svc.BuildEscrowOpenV2FromPrice(context.Background(), "dust-v2", "", 0.1, 100, fuzzescrow.EscrowSplit2080, FeeAssetHMC); err == nil {
		t.Fatal("v2 price builder accepted a below-minimum budget")
	}
}

func TestAdmitEscrowPendingV2RejectsUnpricedFeeWhenEconomicsV2(t *testing.T) {
	activateEscrowOpenV2ForTest(t)
	t.Setenv("HACKME_ECONOMICS_V2_ACTIVATION_HEIGHT", "1")
	ResetEconomicsV2ActivationHeightForTest()
	t.Cleanup(ResetEconomicsV2ActivationHeightForTest)

	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "v2-admit-fee.db", owner)
	setAccountUnits(t, db, owner, 20*UnitsPerHMC)
	body, _, err := svc.BuildEscrowOpenV2FromPrice(context.Background(), "priced-admit", "", 10, 100, fuzzescrow.EscrowSplit2080, FeeAssetHMC)
	if err != nil {
		t.Fatal(err)
	}
	unpriced := body
	unpriced.Open.DebitUnits = unpriced.Open.BudgetUnits
	unpriced.Open.FeeBurnUnits = 0
	unpriced.Open.FeePlatformUnits = 0
	unpriced.Open.FeeSUPUnits = 0
	work := EscrowPendingWorkV2{CampaignType: "property", Title: "priced-admit", TargetRef: "target/unit", Config: []byte(`{"auto_runner":"0","harness":"unit"}`)}
	if _, err := svc.AdmitEscrowPendingV2(context.Background(), owner, unpriced, work); err == nil {
		t.Fatal("exported admit accepted unpriced fee terms")
	}
	if _, err := svc.AdmitEscrowPendingV2(context.Background(), owner, body, work); err != nil {
		t.Fatalf("priced admit: %v", err)
	}
}
