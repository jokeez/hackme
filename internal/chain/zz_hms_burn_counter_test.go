package chain

// The HMS burn counter was written with both its read and its write discarded:
//
//	burnedU, _ := s.hmsTotalBurnedUnits(ctx, txq)
//	_ = s.upsertMetaUint(ctx, txq, metaHMSTotalBurnedUnits, burnedU+burnFee)
//
// A failing read left burnedU at zero, so the counter was rewritten as this
// transfer's burn alone and the accumulated total vanished; a failing write lost
// the burn. Either way the transaction still committed, leaving held HMS and
// minted-burned disagreeing. The invariant timer would alarm, but only after the
// books were wrong and with no record of which transfer did it.
//
// These pin the two properties that failure would have broken: the counter
// accumulates across transfers rather than being replaced, and the HMS identity
// holds to the unit after each one.

import (
	"context"
	"testing"
)

func hmsBooks(ctx context.Context, t *testing.T, svc *Service) (held, minted, burned uint64) {
	t.Helper()
	if err := svc.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(balance_hms_units), 0) FROM accounts`).Scan(&held); err != nil {
		t.Fatalf("held: %v", err)
	}
	var err error
	if minted, err = svc.metaUint(ctx, svc.db, metaHMSTotalMintedUnits, 0); err != nil {
		t.Fatalf("minted: %v", err)
	}
	if burned, err = svc.metaUint(ctx, svc.db, metaHMSTotalBurnedUnits, 0); err != nil {
		t.Fatalf("burned: %v", err)
	}
	return held, minted, burned
}

func TestHMSTransferBurnCounterAccumulates(t *testing.T) {
	ctx := context.Background()
	svc, addrA, privA := hmsSettleWallet(t)
	const toB = "HMC-cccccccccccccccc"

	perTransfer := uint64(float64(DefaultHMSTransferMinFee) * HMSNetworkFeeBurnShare)
	if perTransfer == 0 {
		t.Skipf("fee %d x share %v rounds to no burn; nothing to count",
			DefaultHMSTransferMinFee, HMSNetworkFeeBurnShare)
	}

	_, mintedStart, burnedStart := hmsBooks(ctx, t, svc)

	for i := uint64(0); i < 2; i++ {
		tx := hmsSettleTx(t, svc, addrA, toB, HMSToUnits(1.0), i, privA)
		if _, st, err := svc.SubmitHmsTransferTx(ctx, tx); err != nil || st != "pending" {
			t.Fatalf("transfer %d: st=%q err=%v", i, st, err)
		}
		hmsSettleAppendBlock(t, svc)

		held, minted, burned := hmsBooks(ctx, t, svc)
		wantBurned := burnedStart + perTransfer*(i+1)
		if burned != wantBurned {
			// The reset shape shows up here as burned == perTransfer after the
			// second transfer instead of twice that.
			t.Fatalf("after transfer %d: burned = %d, want %d (accumulated, not replaced)",
				i, burned, wantBurned)
		}
		if minted != mintedStart {
			t.Fatalf("after transfer %d: minted moved %d -> %d; a transfer must not mint",
				i, mintedStart, minted)
		}
		if held != minted-burned {
			t.Fatalf("after transfer %d: held %d != minted-burned %d (off by %d)",
				i, held, minted-burned, int64(held)-int64(minted-burned))
		}
	}
}
