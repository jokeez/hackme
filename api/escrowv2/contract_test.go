package escrowv2

import (
	"bytes"
	"math"
	"strings"
	"testing"
)

func fixture() Body {
	return Body{OperationID: "op-1", Open: Open{CampaignID: "campaign-1", DebitAddress: "HMC-1111111111111111", DebitUnits: 102, BudgetUnits: 100, RunsPoolUnits: 20, BountyPoolUnits: 80, BudgetRuns: 2, PerRunUnits: 10, EscrowSplit: "20_80", FeeAsset: "HMC", FeeBurnUnits: 1, FeePlatformUnits: 1}}
}

const golden = `{"operation_id":"op-1","open":{"campaign_id":"campaign-1","payer_address":"","debit_address":"HMC-1111111111111111","debit_units":102,"budget_units":100,"runs_pool_units":20,"bounty_pool_units":80,"budget_runs":2,"per_run_units":10,"escrow_split":"20_80","fee_asset":"HMC","fee_burn_units":1,"fee_platform_units":1,"fee_sup_units":0}}`

func TestCanonicalContract(t *testing.T) {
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
	hash, err := b.Fingerprint()
	if err != nil || hash != "fa2ede554f10c21256b1e3c5c4579aad6fb8a410ed54a2c253ae64478492598e" {
		t.Fatalf("fingerprint=%s %v", hash, err)
	}
	// Assert state-independent fingerprint changes with committed terms.
	b.Open.PayerAddress = "HMC-2222222222222222"
	changed, _ := b.Fingerprint()
	if hash == changed {
		t.Fatal("payer missing from fingerprint")
	}
}

func TestRejectNoncanonicalWire(t *testing.T) {
	cases := []string{
		"", "null", "{}", " " + golden, golden + "\n", golden + "{}",
		strings.Replace(golden, `"operation_id":"op-1"`, `"operation_id":"op-1","operation_id":"op-1"`, 1),
		strings.Replace(golden, `"operation_id"`, `"Operation_ID"`, 1),
		strings.Replace(golden, `"op-1"`, `"op`+string(rune(92))+`u002d1"`, 1),
		strings.Replace(golden, `"payer_address":"",`, "", 1),
		strings.Replace(golden, `"fee_sup_units":0`, `"fee_sup_units":null`, 1),
		strings.Replace(golden, `"fee_sup_units":0`, `"fee_sup_units":0,"created_at":0`, 1),
		strings.Replace(golden, `"fee_sup_units":0`, `"fee_sup_units":0,"debit_wallet":false`, 1),
		strings.Replace(golden, `"fee_sup_units":0`, `"fee_sup_units":0,"version":2`, 1),
		strings.Replace(golden, `"debit_units":102`, `"debit_units":1.02e2`, 1),
		strings.Replace(golden, `"debit_units":102`, `"debit_units":"102"`, 1),
		strings.Replace(golden, `"debit_units":102`, `"debit_units":-1`, 1),
		strings.Replace(golden, `"debit_units":102`, `"debit_units":18446744073709551616`, 1),
		strings.Replace(golden, `"operation_id":"op-1","open":`, `"open":`, 1),
		strings.Repeat(" ", MaxBodyBytes+1),
	}
	for i, raw := range cases {
		if _, err := DecodeCanonical([]byte(raw)); err == nil {
			t.Errorf("case %d accepted: %s", i, raw)
		}
	}
}

func TestLosslessUnsignedAndInvalidUTF8(t *testing.T) {
	b := fixture()
	b.Open.DebitUnits = math.MaxUint64
	raw, err := b.CanonicalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte("18446744073709551615")) {
		t.Fatal(string(raw))
	}
	got, err := DecodeCanonical(raw)
	if err != nil || got != b {
		t.Fatalf("integer changed: %+v %v", got, err)
	}
	if b.ValidateTerms() == nil {
		t.Fatal("SQL overflow accepted as valid terms")
	}
	b.OperationID = string([]byte{0xff})
	if _, err := b.CanonicalJSON(); err == nil {
		t.Fatal("invalid UTF8 normalized")
	}
}

func TestTermValidation(t *testing.T) {
	cases := []struct {
		name   string
		change func(*Body)
	}{
		{"op-empty", func(b *Body) { b.OperationID = "" }},
		{"op-space", func(b *Body) { b.OperationID = "op 1" }},
		{"op-unicode", func(b *Body) { b.OperationID = "op-é" }},
		{"op-long", func(b *Body) { b.OperationID = strings.Repeat("a", 129) }},
		{"campaign-case", func(b *Body) { b.Open.CampaignID = "Campaign" }},
		{"address", func(b *Body) { b.Open.DebitAddress = "HMC-AAAAAAAAAAAAAAAA" }},
		{"payer", func(b *Body) { b.Open.PayerAddress = "HMC-" + strings.Repeat("a", 64) }},
		{"asset", func(b *Body) { b.Open.FeeAsset = "hmc" }},
		{"empty-asset", func(b *Body) { b.Open.FeeAsset = "" }},
		{"split", func(b *Body) { b.Open.EscrowSplit = "80_20" }},
		{"zero-budget", func(b *Body) { b.Open.BudgetUnits = 0 }},
		{"zero-runs", func(b *Body) { b.Open.BudgetRuns = 0 }},
		{"pool-sum", func(b *Body) { b.Open.BountyPoolUnits++ }},
		{"run-product", func(b *Body) { b.Open.PerRunUnits++ }},
		{"run-overflow", func(b *Body) { b.Open.PerRunUnits = math.MaxInt64; b.Open.BudgetRuns = 2 }},
		{"fee-overflow", func(b *Body) { b.Open.FeeBurnUnits = math.MaxInt64 }},
		{"debit", func(b *Body) { b.Open.DebitUnits++ }},
		{"unexpected-sup", func(b *Body) { b.Open.FeeSUPUnits = 1 }},
		{"sql-range", func(b *Body) { b.Open.BudgetRuns = math.MaxUint64 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := fixture()
			tc.change(&b)
			if b.ValidateTerms() == nil {
				t.Fatal("invalid terms accepted")
			}
		})
	}
	b := fixture()
	b.Open.FeeAsset = "SUP"
	b.Open.FeeSUPUnits = 2
	b.Open.DebitUnits = 100
	if err := b.ValidateTerms(); err != nil {
		t.Fatal(err)
	}
	b.Open.FeeSUPUnits++
	if b.ValidateTerms() == nil {
		t.Fatal("bad SUP conversion")
	}
}

func FuzzCanonicalRoundTrip(f *testing.F) {
	f.Add([]byte(golden))
	f.Add([]byte("null"))
	f.Fuzz(func(t *testing.T, raw []byte) {
		b, err := DecodeCanonical(raw)
		if err != nil {
			return
		}
		canonical, err := b.CanonicalJSON()
		if err != nil || !bytes.Equal(raw, canonical) {
			t.Fatalf("noncanonical accepted: %q %v", raw, err)
		}
	})
}
