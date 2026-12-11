package poolsync

import (
	"math"
	"testing"

	"hackme/internal/chain"
)

func TestEscrowBudgetCoveringClaimV2PostFee(t *testing.T) {
	chain.ResetEconomicsV2ActivationHeightForTest()
	t.Cleanup(chain.ResetEconomicsV2ActivationHeightForTest)
	t.Setenv("HACKME_ECONOMICS_V2_ACTIVATION_HEIGHT", "1")
	chain.ResetEconomicsV2ActivationHeightForTest()

	const price = 100.0
	need := EscrowBudgetCoveringClaim(price, 1)
	if need <= 0 || need >= price {
		t.Fatalf("v2 covering claim for %.2f = %.8f, want post-fee < price", price, need)
	}
	// Era-0 10% → 90 HMC escrow.
	if math.Abs(need-90.0) > 1e-6 {
		t.Fatalf("need=%.8f want 90", need)
	}
}

func TestMatchOpenHubEscrowV2PriceClaimPasses(t *testing.T) {
	chain.ResetEconomicsV2ActivationHeightForTest()
	t.Cleanup(chain.ResetEconomicsV2ActivationHeightForTest)
	t.Setenv("HACKME_ECONOMICS_V2_ACTIVATION_HEIGHT", "1")
	chain.ResetEconomicsV2ActivationHeightForTest()

	const price = 60.0
	need := EscrowBudgetCoveringClaim(price, 1)
	row := &chain.FuzzEscrowRow{
		CampaignID: "camp-v2", BudgetHMC: need, BudgetRuns: 8, Status: "open",
		FeeAsset: chain.FeeAssetHMC,
	}
	fpPrice := EscrowPrepaidFingerprintParts("camp-v2", price, 8, "open")
	if err := MatchOpenHubEscrowForPrepaidAt(row, "camp-v2", price, 8, fpPrice, 1); err != nil {
		t.Fatalf("legitimate v2 escrow must pass mint-ticket coverage: %v", err)
	}
	fpRow := EscrowPrepaidFingerprintParts("camp-v2", need, 8, "open")
	if err := MatchOpenHubEscrowForPrepaidAt(row, "camp-v2", price, 8, fpRow, 1); err != nil {
		t.Fatalf("post-fee fingerprint must also pass: %v", err)
	}
	// Dust escrow must still fail a large price claim.
	dust := &chain.FuzzEscrowRow{CampaignID: "camp-v2", BudgetHMC: 1.0, BudgetRuns: 8, Status: "open", FeeAsset: chain.FeeAssetHMC}
	if err := MatchOpenHubEscrowForPrepaidAt(dust, "camp-v2", price, 8, fpPrice, 1); err == nil {
		t.Fatal("dust escrow must not cover a 60 HMC price claim")
	}
}

func TestEscrowBudgetCoveringClaimPreV2(t *testing.T) {
	chain.ResetEconomicsV2ActivationHeightForTest()
	t.Cleanup(chain.ResetEconomicsV2ActivationHeightForTest)
	t.Setenv("HACKME_ECONOMICS_V2_ACTIVATION_HEIGHT", "999999")
	chain.ResetEconomicsV2ActivationHeightForTest()

	const price = 100.0
	need := EscrowBudgetCoveringClaim(price, 100)
	if math.Abs(need-price) > 1e-9 {
		t.Fatalf("pre-v2 need=%.8f want %.8f", need, price)
	}
}

// A v1 row locked the full customer price. After the fork the tip-era formula
// would accept a lock of 100 against a claim of ~111. The row's empty fee_asset
// keeps the full-claim requirement.
func TestMatchOpenHubEscrowV1RowKeepsFullClaimAfterFork(t *testing.T) {
	chain.ResetEconomicsV2ActivationHeightForTest()
	t.Cleanup(chain.ResetEconomicsV2ActivationHeightForTest)
	t.Setenv("HACKME_ECONOMICS_V2_ACTIVATION_HEIGHT", "1")
	chain.ResetEconomicsV2ActivationHeightForTest()

	const price = 100.0
	row := &chain.FuzzEscrowRow{
		CampaignID: "camp-v1", BudgetHMC: price, BudgetRuns: 4, Status: "open",
	}
	fp := EscrowPrepaidFingerprintParts("camp-v1", price, 4, "open")
	if err := MatchOpenHubEscrowForPrepaidAt(row, "camp-v1", price, 4, fp, 550000); err != nil {
		t.Fatalf("v1 lock must still cover its own price: %v", err)
	}
	inflated := price / 0.9
	fpInf := EscrowPrepaidFingerprintParts("camp-v1", inflated, 4, "open")
	if err := MatchOpenHubEscrowForPrepaidAt(row, "camp-v1", inflated, 4, fpInf, 550000); err == nil {
		t.Fatal("v1 lock must not cover a post-fee inflated price")
	}
}

// v2 covering follows the tip the caller passes. FuzzEscrowRow stores fee_asset
// and the post-fee budget, not the open-era tip or the fee rate. Live rows were
// opened in the current fee era, so that tip remainder is the lock they hold.
// Requiring the full customer price would reject those rows. A later burn epoch
// is not reconstructed here: the row has no open height to price against.
func TestEscrowV2CoveringUsesCallerTipNotStoredOpenEra(t *testing.T) {
	chain.ResetEconomicsV2ActivationHeightForTest()
	t.Cleanup(chain.ResetEconomicsV2ActivationHeightForTest)
	t.Setenv("HACKME_ECONOMICS_V2_ACTIVATION_HEIGHT", "1")
	chain.ResetEconomicsV2ActivationHeightForTest()

	const price = 100.0
	row := &chain.FuzzEscrowRow{
		CampaignID: "camp-era", BudgetHMC: 90, BudgetRuns: 1, Status: "open",
		FeeAsset: chain.FeeAssetHMC,
	}
	now := escrowNeedForOpenRow(row, price, 1)
	if math.Abs(now-90) > 1e-6 {
		t.Fatalf("current-era need=%.8f want 90", now)
	}
	laterTip := chain.V2RewardHalvingIntervalBlocks
	later := escrowNeedForOpenRow(row, price, laterTip)
	if later <= now {
		t.Fatalf("next burn epoch need=%.8f want > %.8f (row has no open-era rate to pin)", later, now)
	}
	fp := EscrowPrepaidFingerprintParts("camp-era", price, 1, "open")
	if err := MatchOpenHubEscrowForPrepaidAt(row, "camp-era", price, 1, fp, 1); err != nil {
		t.Fatalf("current-era v2 lock must still cover its price: %v", err)
	}
	// Empty fee_asset stays a full-price v1 lock at either tip.
	v1 := &chain.FuzzEscrowRow{CampaignID: "camp-era", BudgetHMC: price, BudgetRuns: 1, Status: "open"}
	if got := escrowNeedForOpenRow(v1, price, laterTip); math.Abs(got-price) > 1e-9 {
		t.Fatalf("v1 need at later tip=%.8f want %.8f", got, price)
	}
}
