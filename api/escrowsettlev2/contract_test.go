package escrowsettlev2

import "testing"

func TestCanonicalSettleContract(t *testing.T) {
	b := Body{
		OperationID: "settle-1", EventID: "event-1", SettleKind: "run",
		CampaignID: "campaign-1", MinerAddress: "HMC-2222222222222222",
		PayUnits: 10, FeeUnits: 0, FloorBPS: 0,
	}
	if err := b.ValidateTerms(); err != nil {
		t.Fatal(err)
	}
	raw, err := b.CanonicalJSON()
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeCanonical(raw)
	if err != nil || got != b {
		t.Fatalf("decode=%+v %v", got, err)
	}
	closeBody := b
	closeBody.SettleKind = "close"
	if err := closeBody.ValidateTerms(); err == nil {
		t.Fatal("close is not a settle v2 kind")
	}
}
