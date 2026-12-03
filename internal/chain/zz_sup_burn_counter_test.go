package chain

// The burn share of a SUP transfer fee leaves the sender's balance. If the burn
// counter does not follow it, SUP's books lose units with nothing recording where
// they went — which is what was happening on mainnet: balances ran roughly 900
// units per hour below minted - burned under ordinary fleet settlement traffic,
// and the gap could not be attributed after the fact.

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"testing"
	"time"
)

func TestSupTransferFeeBurnIsCounted(t *testing.T) {
	ctx := context.Background()
	svc, addrA, privA, addrB := supTestWallet(t)
	pubA := privA.Public().(ed25519.PublicKey)

	before, err := svc.metaUint(ctx, svc.db, metaSUPTotalBurnedUnits, 0)
	if err != nil {
		t.Fatal(err)
	}
	heldBefore, mintedBefore := supBooks(ctx, t, svc)
	if heldBefore != mintedBefore-before {
		t.Fatalf("books do not close before the transfer: held %d, minted %d, burned %d", heldBefore, mintedBefore, before)
	}

	tx := SupTransferTx{
		TxType:        "transfer_sup_v1",
		From:          addrA,
		To:            addrB,
		AmountUnits:   SUPToUnits(1.0),
		FeeUnits:      DefaultSUPTransferMinFee,
		Nonce:         0,
		TimestampUnix: time.Now().Unix(),
		PubKeyEd25519: hex.EncodeToString(pubA),
	}
	tx = signSupTransfer(t, tx, privA)
	if _, _, err := svc.SubmitSupTransferTx(ctx, tx); err != nil {
		t.Fatal(err)
	}
	m, err := svc.PoHTargetMod(ctx)
	if err != nil {
		t.Fatal(err)
	}
	n, e := firstPoHHit(m)
	if _, err := svc.AppendPoHBlock(ctx, "HMC-node", n, e, 0, m, ""); err != nil {
		t.Fatal(err)
	}

	wantBurn := uint64(float64(DefaultSUPTransferMinFee) * NetworkFeeBurnShare)
	if wantBurn == 0 {
		t.Skip("fee burn share rounds to zero at the minimum fee")
	}
	after, err := svc.metaUint(ctx, svc.db, metaSUPTotalBurnedUnits, 0)
	if err != nil {
		t.Fatal(err)
	}
	if after != before+wantBurn {
		t.Fatalf("SUP burn counter = %d, want %d (+%d for the burned fee share)", after, before+wantBurn, wantBurn)
	}

	// The real invariant: what accounts hold must equal minted - burned, to the unit.
	held, minted := supBooks(ctx, t, svc)
	if held != minted-after {
		t.Fatalf("SUP books do not close: held %d != minted %d - burned %d (off by %d)",
			held, minted, after, int64(held)-int64(minted-after))
	}
}

func supBooks(ctx context.Context, t *testing.T, svc *Service) (held uint64, minted uint64) {
	t.Helper()
	if err := svc.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(balance_sup_units),0) FROM accounts`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	var err error
	if minted, err = svc.metaUint(ctx, svc.db, metaSUPTotalMintedUnits, 0); err != nil {
		t.Fatal(err)
	}
	return held, minted
}
