package chain

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestStripManifestDropsUnknownPadding(t *testing.T) {
	raw := []byte(`{"id":"ord-pad","kind":"synthetic_poh_v1","reward_hmc":1,"payer_ref":"cust","pad":"` + strings.Repeat("x", 64) + `"}`)
	got, err := stripManifestPayerRef(raw)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), "payer_ref") || strings.Contains(string(got), `"pad"`) || strings.Contains(string(got), "cust") {
		t.Fatalf("committed manifest kept private or unknown fields: %s", got)
	}
	if !strings.Contains(string(got), "ord-pad") {
		t.Fatalf("known id dropped: %s", got)
	}
}

func TestTruncateKeepsSettleBehindPaddedOrders(t *testing.T) {
	pad := strings.Repeat("a", 700*1024)
	body, _ := json.Marshal(map[string]string{"m": pad})
	var set []BlockTx
	for i := 0; i < 4; i++ {
		set = append(set, BlockTx{Kind: BlockTxOrderCreate, Body: body})
	}
	set = append(set, BlockTx{Kind: BlockTxFuzzSettle, Body: json.RawMessage(`{"settle_kind":"run"}`)})
	kept, err := truncateCommittedSetToBudget(set)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, bt := range kept {
		if bt.Kind == BlockTxFuzzSettle {
			found = true
		}
	}
	if !found {
		t.Fatal("padded order_create prefix dropped the settle entry")
	}
}
