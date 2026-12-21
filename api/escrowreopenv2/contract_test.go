package escrowreopenv2

import "testing"

func TestCanonicalReopenContract(t *testing.T) {
	b := Body{
		OperationID: "reopen-1", CampaignID: "campaign-1", DebitUnits: 10,
		DebitAddress: "HMC-1111111111111111", PayerAddress: "HMC-3333333333333333",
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
	long := b
	long.DebitAddress = "HMC-1111111111111111aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if err := long.ValidateTerms(); err != nil {
		t.Fatal(err)
	}
	shortDebit := long
	shortDebit.DebitAddress = "HMC-1111111111111111"
	if shortDebit.DebitAddress == long.DebitAddress {
		t.Fatal("fixture collapsed the long debit")
	}
}
