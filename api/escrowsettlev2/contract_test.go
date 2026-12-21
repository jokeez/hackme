package escrowsettlev2

import (
	"bytes"
	"testing"
)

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
	live := b
	live.EventID = "outbox:campaign-1:7"
	if err := live.ValidateTerms(); err != nil {
		t.Fatal(err)
	}
	colonOp := b
	colonOp.OperationID = "outbox:campaign-1:7"
	if err := colonOp.ValidateTerms(); err == nil {
		t.Fatal("operation id must stay on the strict charset")
	}
	longEvent := b
	longEvent.EventID = "outbox:" + string(bytes.Repeat([]byte("a"), 120)) + ":12"
	if len(longEvent.EventID) <= 128 {
		t.Fatal("fixture must exceed the old 128-byte cap")
	}
	if err := longEvent.ValidateTerms(); err != nil {
		t.Fatal(err)
	}
}
