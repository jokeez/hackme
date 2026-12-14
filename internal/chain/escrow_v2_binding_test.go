package chain

import (
	"context"
	"testing"

	"hackme/api/escrowv2"
)

func TestEscrowV2PublicBodyBindsCanonicalReceipt(t *testing.T) {
	const addr = "HMC-1111111111111111"
	for _, asset := range []string{FeeAssetHMC, FeeAssetSUP} {
		t.Run(asset, func(t *testing.T) {
			svc, db := openChainDB(t, "binding.db", addr)
			setAccountUnits(t, db, addr, 20*UnitsPerHMC)
			if _, err := db.Exec(`UPDATE accounts SET balance_sup_units=100 WHERE address=?`, addr); err != nil {
				t.Fatal(err)
			}
			b := escrowv2.Body{OperationID: "public-op", Open: escrowv2.Open{CampaignID: "public-campaign", DebitAddress: addr, DebitUnits: 102, BudgetUnits: 100, RunsPoolUnits: 20, BountyPoolUnits: 80, BudgetRuns: 2, PerRunUnits: 10, EscrowSplit: "20_80", FeeAsset: asset, FeeBurnUnits: 1, FeePlatformUnits: 1}}
			if asset == FeeAssetSUP {
				b.Open.DebitUnits = 100
				b.Open.FeeSUPUnits = 2
			}
			raw, err := b.CanonicalJSON()
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := escrowv2.DecodeCanonical(raw)
			if err != nil {
				t.Fatal(err)
			}
			if err := decoded.ValidateTerms(); err != nil {
				t.Fatal(err)
			}
			expected, err := decoded.Fingerprint()
			if err != nil {
				t.Fatal(err)
			}
			result := runEscrowV2Kernel(t, svc, 5, decoded)
			if result.Outcome != "accepted" || result.BodyHash != expected {
				t.Fatalf("binding mismatch: %+v", result)
			}
			var persisted string
			if err := db.QueryRow(`SELECT body_hash FROM fuzz_escrow_open_receipts WHERE operation_id=?`, b.OperationID).Scan(&persisted); err != nil || persisted != expected {
				t.Fatalf("receipt hash=%s %v", persisted, err)
			}
		})
	}
}

func TestEscrowV2BindingRejectsPrototypeOnlyTerms(t *testing.T) {
	const addr = "HMC-1111111111111111"
	for _, field := range []string{"empty-asset", "campaign-grammar", "address-grammar", "operation-grammar", "custody"} {
		t.Run(field, func(t *testing.T) {
			svc, db := openChainDB(t, "binding-invalid.db", addr)
			setAccountUnits(t, db, addr, 20*UnitsPerHMC)
			legacy := reservationTestBody("binding", addr)
			b := escrowv2.Body{OperationID: "binding", Open: escrowV2TermsFromLegacy(legacy)}
			switch field {
			case "empty-asset":
				legacy.FeeAsset = ""
				b.Open.FeeAsset = ""
			case "campaign-grammar":
				legacy.CampaignID = "UPPER"
				b.Open.CampaignID = "UPPER"
			case "address-grammar":
				legacy.DebitAddress = "not-an-address"
				b.Open.DebitAddress = "not-an-address"
			case "operation-grammar":
				b.OperationID = "UPPER"
			case "custody":
				legacy.PayerAddress = addr
				b.Open.PayerAddress = addr
			}
			before := reservationRoot(t, svc)
			result := runEscrowV2Kernel(t, svc, 5, b)
			if result.Outcome == "accepted" {
				t.Fatal("prototype-only terms accepted")
			}
			if field != "operation-grammar" {
				if _, err := svc.reserveFuzzEscrowIntent(context.Background(), legacy); err == nil {
					t.Fatal("reservation accepted prototype-only terms")
				}
			}
			if reservationRoot(t, svc) != before {
				t.Fatal("invalid terms changed canonical root")
			}
		})
	}
}
