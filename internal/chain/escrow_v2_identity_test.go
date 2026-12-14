package chain

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func TestEscrowReservationIgnoresLocalMetadata(t *testing.T) {
	const addr = "HMC-1111111111111111"
	svc, db := openChainDB(t, "local-metadata.db", addr)
	setAccountUnits(t, db, addr, 20*UnitsPerHMC)
	body := reservationTestBody("metadata", addr)
	first, err := svc.reserveFuzzEscrowIntent(context.Background(), body)
	if err != nil {
		t.Fatal(err)
	}
	before := escrowV2CanonicalSnapshot(t, svc)
	body.CreatedAt++
	body.DebitWallet = !body.DebitWallet
	again, err := svc.reserveFuzzEscrowIntent(context.Background(), body)
	if err != nil || again != first {
		t.Fatalf("local metadata changed identity: %s %v", again, err)
	}
	var raw string
	if err := db.QueryRow(`SELECT body_json FROM local_fuzz_escrow_intents WHERE campaign_id=?`, body.CampaignID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "created_at") || strings.Contains(raw, "debit_wallet") {
		t.Fatal("local fields persisted in identity")
	}
	if escrowV2CanonicalSnapshot(t, svc) != before {
		t.Fatal("retry changed canonical state")
	}
	// The conversion also removes those fields from canonical receipt identity.
	b := escrowOpenV2Body{OperationID: "metadata", Open: escrowV2TermsFromLegacy(body)}
	result := runEscrowV2Kernel(t, svc, 5, b)
	if result.Outcome != "accepted" {
		t.Fatalf("open: %+v", result)
	}
	body.CreatedAt++
	body.DebitWallet = !body.DebitWallet
	b.Open = escrowV2TermsFromLegacy(body)
	replay := runEscrowV2Kernel(t, svc, 6, b)
	if !replay.Replay || replay.BodyHash != result.BodyHash {
		t.Fatalf("metadata retry: %+v", replay)
	}
}

func TestEscrowReservationKernelTermsAgreement(t *testing.T) {
	const addr = "HMC-1111111111111111"
	cases := []struct {
		name   string
		change func(*FuzzEscrowOpenBody)
	}{
		{"fee-case", func(b *FuzzEscrowOpenBody) { b.FeeAsset = "hmc" }},
		{"fee-space", func(b *FuzzEscrowOpenBody) { b.FeeAsset = " HMC " }},
		{"split", func(b *FuzzEscrowOpenBody) { b.EscrowSplit = "80_20" }},
		{"long-campaign", func(b *FuzzEscrowOpenBody) { b.CampaignID = strings.Repeat("x", 257) }},
		{"utf8", func(b *FuzzEscrowOpenBody) { b.CampaignID = string([]byte{255}) }},
		{"zero-pay", func(b *FuzzEscrowOpenBody) { b.RunsPoolUnits = 0; b.PerRunUnits = 0; b.BountyPoolUnits = b.BudgetUnits }},
		{"negative-runs", func(b *FuzzEscrowOpenBody) { b.BudgetRuns = -1 }},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			svc, db := openChainDB(t, "agreement.db", addr)
			setAccountUnits(t, db, addr, 20*UnitsPerHMC)
			body := reservationTestBody("agreement", addr)
			tt.change(&body)
			if _, err := svc.reserveFuzzEscrowIntent(context.Background(), body); err == nil {
				t.Fatal("reservation accepted invalid terms")
			}
			var count int
			if err := db.QueryRow(`SELECT COUNT(*) FROM local_fuzz_escrow_intents`).Scan(&count); err != nil || count != 0 {
				t.Fatalf("invalid terms persisted: %d %v", count, err)
			}
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			result, err := svc.applyFuzzEscrowOpenV2Kernel(context.Background(), tx, 5, 1700000005, escrowOpenV2Body{OperationID: "agreement", Open: escrowV2TermsFromLegacy(body)})
			if err == nil && result.Outcome == "accepted" {
				t.Fatal("kernel accepted invalid terms")
			}
		})
	}
}

func TestEscrowV2PortableRunCount(t *testing.T) {
	const addr = "HMC-1111111111111111"
	svc, db := openChainDB(t, "portable-runs.db", addr)
	const runs = uint64(math.MaxInt32) + 1
	setAccountUnits(t, db, addr, runs)
	b := escrowOpenV2Body{OperationID: "portable", Open: escrowV2Open{CampaignID: "portable", DebitAddress: addr, DebitUnits: runs, BudgetUnits: runs, RunsPoolUnits: runs, BudgetRuns: runs, PerRunUnits: 1, EscrowSplit: "20_80", FeeAsset: FeeAssetHMC}}
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	var decoded escrowOpenV2Body
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded != b {
		t.Fatalf("portable decode: %v", err)
	}
	if got := runEscrowV2Kernel(t, svc, 5, decoded); got.Outcome != "accepted" {
		t.Fatalf("portable booking: %+v", got)
	}
	decoded.OperationID = "too-large"
	decoded.Open.BudgetRuns = math.MaxUint64
	if got := runEscrowV2Kernel(t, svc, 6, decoded); got.Outcome != "invalid_terms" {
		t.Fatalf("oversize run count: %+v", got)
	}
}
