package chain

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"testing"
	"time"
)

func supBal(t *testing.T, svc *Service, ctx context.Context, addr string) uint64 {
	t.Helper()
	var u uint64
	_ = svc.db.QueryRowContext(ctx, `SELECT COALESCE(balance_sup_units,0) FROM accounts WHERE address=?`, addr).Scan(&u)
	return u
}

func TestSupTransferAndMintRideInBlock(t *testing.T) {
	// Setup mints the starter SUP synchronously (activation off), then turn activation on.
	ResetTxSetActivationHeightForTest()
	ResetEconomyInBlockActivationHeightForTest()
	ctx := context.Background()
	svc, addrA, privA, addrB := supTestWallet(t)

	t.Setenv("HACKME_TXSET_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT", "1")
	ResetTxSetActivationHeightForTest()
	ResetEconomyInBlockActivationHeightForTest()
	defer ResetTxSetActivationHeightForTest()
	defer ResetEconomyInBlockActivationHeightForTest()

	pubA := privA.Public().(ed25519.PublicKey)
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
	if _, st, err := svc.SubmitSupTransferTx(ctx, tx); err != nil || st != "pending" {
		t.Fatalf("submit sup transfer: st=%q err=%v", st, err)
	}
	// Mint to addrB via the admin path: enqueues a candidate at/above the height.
	if code, err := svc.MintSUP(ctx, addrB, SUPToUnits(1.0), "mint-b"); err != nil || code != "" {
		t.Fatalf("MintSUP enqueue: code=%q err=%v", code, err)
	}

	beforeA := supBal(t, svc, ctx, addrA)

	m, err := svc.PoHTargetMod(ctx)
	if err != nil {
		t.Fatal(err)
	}
	n, e := firstPoHHit(m)
	b, err := svc.AppendPoHBlock(ctx, "HMC-node", n, e, 0, m, "")
	if err != nil {
		t.Fatalf("mine: %v", err)
	}
	// committed set carries the SUP transfer (tier 3) + the SUP mint (economy tier).
	if len(b.TxSet) != 2 {
		t.Fatalf("committed set = %d, want 2 (transfer + mint)", len(b.TxSet))
	}

	// addrB receives the transferred 1 SUP and the minted 1 SUP.
	if got := supBal(t, svc, ctx, addrB); got != SUPToUnits(2.0) {
		t.Fatalf("addrB SUP = %d, want %d", got, SUPToUnits(2.0))
	}
	// addrA debited amount + fee.
	wantA := beforeA - SUPToUnits(1.0) - DefaultSUPTransferMinFee
	if got := supBal(t, svc, ctx, addrA); got != wantA {
		t.Fatalf("addrA SUP = %d, want %d", got, wantA)
	}
	var pending int
	_ = svc.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM economy_pool WHERE status='pending'`).Scan(&pending)
	if pending != 0 {
		t.Fatalf("economy_pool still has %d pending", pending)
	}
	var poolN int
	_ = svc.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sup_tx_pool WHERE status='pending'`).Scan(&poolN)
	if poolN != 0 {
		t.Fatalf("sup_tx_pool still has %d pending", poolN)
	}
}

func TestApplySupMintCapAndIdempotency(t *testing.T) {
	ResetEconomyInBlockActivationHeightForTest()
	ctx := context.Background()
	svc, _, _, addrB := supTestWallet(t) // 5 SUP minted; v2 off so admin mint is live, cap = 21M SUP

	// Cap breach -> hard block error (21M SUP + the 5 already minted exceeds the 21M cap).
	dbtx, _ := svc.db.BeginTx(ctx, nil)
	_, _, err := svc.applySupMintV1(ctx, dbtx, 5, 1_700_000_000, SupMintBody{To: addrB, AmountUnits: SUPToUnits(MaxSupplySUP), Memo: "over"})
	_ = dbtx.Rollback()
	if err == nil || err != ErrSupMintCapExceeded {
		t.Fatalf("cap breach: want ErrSupMintCapExceeded, got %v", err)
	}

	body := SupMintBody{To: addrB, AmountUnits: SUPToUnits(1.0), Memo: "dup"}
	dbtx2, _ := svc.db.BeginTx(ctx, nil)
	applied, _, err := svc.applySupMintV1(ctx, dbtx2, 5, 1_700_000_000, body)
	if err != nil || !applied {
		_ = dbtx2.Rollback()
		t.Fatalf("first mint: applied=%v err=%v", applied, err)
	}
	if err := dbtx2.Commit(); err != nil {
		t.Fatal(err)
	}
	dbtx3, _ := svc.db.BeginTx(ctx, nil)
	applied2, rej, err := svc.applySupMintV1(ctx, dbtx3, 6, 1_700_000_100, body)
	_ = dbtx3.Rollback()
	if err != nil || applied2 || rej != "idempotent_replay" {
		t.Fatalf("replay: applied=%v rej=%q err=%v", applied2, rej, err)
	}
}
