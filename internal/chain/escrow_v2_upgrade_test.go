package chain

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestEscrowReservationLegacyIdentityUpgrade(t *testing.T) {
	const addr = "HMC-1111111111111111"
	for _, mode := range []string{"valid", "legacy-empty-fee", "changed", "corrupt-hash", "corrupt-body", "terminal"} {
		t.Run(mode, func(t *testing.T) {
			svc, db := openChainDB(t, "identity-upgrade.db", addr)
			setAccountUnits(t, db, addr, 10*UnitsPerHMC)
			body := reservationTestBody("upgrade", addr)
			if mode == "legacy-empty-fee" {
				body.FeeAsset = ""
			}
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			oldHash := (BlockTx{Kind: "local_fuzz_escrow_intent_v1", Body: raw}).HashHex()
			state := "pending"
			switch mode {
			case "corrupt-hash":
				oldHash = "corrupt"
			case "corrupt-body":
				raw = []byte(`{}`)
			case "terminal":
				state = "cancelled"
			}
			if _, err := db.Exec(`INSERT INTO local_fuzz_escrow_intents(campaign_id,body_hash,body_json,state) VALUES(?,?,?,?)`, body.CampaignID, oldHash, string(raw), state); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`INSERT INTO local_fuzz_escrow_reservations(campaign_id,resource_kind,address,units) VALUES(?,'hmc',?,?)`, body.CampaignID, addr, body.DebitUnits); err != nil {
				t.Fatal(err)
			}
			before := escrowV2CanonicalSnapshot(t, svc)
			if mode == "changed" {
				body.EscrowSplit = "40_60"
			}
			body.CreatedAt++
			body.DebitWallet = !body.DebitWallet
			hash, err := svc.reserveFuzzEscrowIntent(context.Background(), body)
			if mode == "valid" || mode == "legacy-empty-fee" {
				if err != nil || hash == oldHash {
					t.Fatalf("upgrade failed: %s %v", hash, err)
				}
				again, retryErr := svc.reserveFuzzEscrowIntent(context.Background(), body)
				if retryErr != nil || again != hash {
					t.Fatalf("retry: %s %v", again, retryErr)
				}
			} else if mode == "terminal" {
				if !errors.Is(err, errEscrowIntentTerminal) {
					t.Fatalf("terminal: %v", err)
				}
			} else if !errors.Is(err, errEscrowIntentConflict) {
				t.Fatalf("unsafe upgrade accepted: %v", err)
			}
			var count int
			var units uint64
			var storedHash string
			if err := db.QueryRow(`SELECT COUNT(*),COALESCE(SUM(units),0) FROM local_fuzz_escrow_reservations`).Scan(&count, &units); err != nil || count != 1 || units != body.DebitUnits {
				t.Fatalf("reservation changed: %d %d %v", count, units, err)
			}
			if err := db.QueryRow(`SELECT body_hash FROM local_fuzz_escrow_intents WHERE campaign_id=?`, body.CampaignID).Scan(&storedHash); err != nil {
				t.Fatal(err)
			}
			if mode != "valid" && mode != "legacy-empty-fee" && storedHash != oldHash {
				t.Fatal("failed upgrade mutated identity")
			}
			if escrowV2CanonicalSnapshot(t, svc) != before {
				t.Fatal("upgrade changed canonical state")
			}
		})
	}
}
