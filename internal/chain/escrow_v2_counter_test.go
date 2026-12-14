package chain

import (
	"context"
	"testing"
)

func TestEscrowV2KernelCorruptCounterIsHardError(t *testing.T) {
	for _, asset := range []string{FeeAssetHMC, FeeAssetSUP} {
		t.Run(asset, func(t *testing.T) {
			const addr = "HMC-1111111111111111"
			svc, db := openChainDB(t, "corrupt-counter.db", addr)
			setAccountUnits(t, db, addr, 20*UnitsPerHMC)
			b := escrowOpenV2Body{OperationID: "corrupt-counter", Open: escrowV2TermsFromLegacy(reservationTestBody("corrupt-counter", addr))}
			b.Open.FeeAsset = asset
			b.Open.FeeBurnUnits = 1
			key := metaTotalBurnedUnits
			if asset == FeeAssetHMC {
				b.Open.DebitUnits++
			} else {
				key = metaSUPTotalBurnedUnits
				b.Open.FeeSUPUnits = SUPFeeRateToHMCFee
				if _, err := db.Exec(`UPDATE accounts SET balance_sup_units=10 WHERE address=?`, addr); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.Exec(`INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, "corrupt"); err != nil {
				t.Fatal(err)
			}
			balance := accountUnits(t, db, addr)
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			_, err = svc.applyFuzzEscrowOpenV2Kernel(context.Background(), tx, 5, 1700000005, b)
			if err == nil {
				t.Fatal("corrupt burn counter silently overwritten")
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			var counter string
			if err := db.QueryRow(`SELECT value FROM meta WHERE key=?`, key).Scan(&counter); err != nil || counter != "corrupt" {
				t.Fatalf("counter=%q %v", counter, err)
			}
			if accountUnits(t, db, addr) != balance {
				t.Fatal("debit survived corrupt counter error")
			}
			for _, table := range []string{"fuzz_campaign_escrow", "fuzz_escrow_open_receipts"} {
				var n int
				if err := db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil || n != 0 {
					t.Fatalf("partial %s=%d %v", table, n, err)
				}
			}
		})
	}
}
