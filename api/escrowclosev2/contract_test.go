package escrowclosev2

import "testing"

func fixture() Body {
	return Body{
		OperationID: "close-1", CampaignID: "campaign-1",
		RefundUnits: 30, RunsRefundUnits: 10, BountyRefundUnits: 20,
		DebitAddress: "HMC-1111111111111111", PayerAddress: "",
	}
}

const golden = `{"operation_id":"close-1","campaign_id":"campaign-1","refund_units":30,"runs_refund_units":10,"bounty_refund_units":20,"debit_address":"HMC-1111111111111111","payer_address":""}`

func TestCanonicalCloseContract(t *testing.T) {
	b := fixture()
	if err := b.ValidateTerms(); err != nil {
		t.Fatal(err)
	}
	raw, err := b.CanonicalJSON()
	if err != nil || string(raw) != golden {
		t.Fatalf("canonical=%s err=%v", raw, err)
	}
	got, err := DecodeCanonical(raw)
	if err != nil || got != b {
		t.Fatalf("decode=%+v %v", got, err)
	}
	if _, err := DecodeCanonical(append(raw, ' ')); err == nil {
		t.Fatal("trailing space accepted")
	}
	long := b
	long.DebitAddress = "HMC-1111111111111111aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if len(long.DebitAddress) != 68 {
		t.Fatalf("long addr len %d", len(long.DebitAddress))
	}
	if err := long.ValidateTerms(); err != nil {
		t.Fatal(err)
	}
	shortHash, _ := b.Fingerprint()
	longHash, _ := long.Fingerprint()
	if shortHash == longHash {
		t.Fatal("long debit collapsed into the short fingerprint")
	}
}
