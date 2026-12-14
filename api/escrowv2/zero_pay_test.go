package escrowv2

import "testing"

func TestRejectZeroPayRunCampaign(t *testing.T) {
	b := fixture()
	b.Open.RunsPoolUnits = 0
	b.Open.BountyPoolUnits = b.Open.BudgetUnits
	b.Open.PerRunUnits = 0
	b.Open.BudgetRuns = 1
	if b.ValidateTerms() == nil {
		t.Fatal("zero-pay runs accepted as valid terms")
	}
}
