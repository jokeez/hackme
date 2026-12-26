package chain

import (
	"strings"
	"testing"
)

func TestSupAndHmsMemoCapMatchesHMC(t *testing.T) {
	from := "HMC-0000000000000001"
	to := "HMC-0000000000000002"
	long := strings.Repeat("m", maxTransferMemoBytes+1)
	if code, _ := ValidateSupTransferShape(SupTransferTx{
		TxType: "transfer_sup_v1", From: from, To: to, AmountUnits: 1, FeeUnits: DefaultSUPTransferMinFee, Memo: long,
	}); code != "memo_too_long" {
		t.Fatalf("SUP memo cap: %q", code)
	}
	if code, _ := ValidateHmsTransferShape(HmsTransferTx{
		TxType: "transfer_hms_v1", From: from, To: to, AmountUnits: 1, FeeUnits: DefaultHMSTransferMinFee, Memo: long,
	}); code != "memo_too_long" {
		t.Fatalf("HMS memo cap: %q", code)
	}
	ok := strings.Repeat("m", maxTransferMemoBytes)
	if code, msg := ValidateSupTransferShape(SupTransferTx{
		TxType: "transfer_sup_v1", From: from, To: to, AmountUnits: 1, FeeUnits: DefaultSUPTransferMinFee, Memo: ok,
	}); code != "" {
		t.Fatalf("SUP memo at cap rejected: %s %s", code, msg)
	}
}
