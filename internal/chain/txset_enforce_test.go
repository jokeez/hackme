package chain

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"hackme/internal/block"
	"hackme/internal/store"
)

// TestApplyCommittedBlockTransfers exercises the at/above-activation apply path: a block carries a
// committed transfer set + root, applyCommittedBlockTxs verifies the root and applies exactly
// that set, and a tampered root is rejected with ErrTxSetRootMismatch and applies nothing.
func TestApplyCommittedBlockTransfers(t *testing.T) {
	ResetTxSetActivationHeightForTest()
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "enforce.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := New(db)
	if _, _, err := svc.InitGenesis(ctx, "HMC-genminer00000001"); err != nil {
		t.Fatal(err)
	}
	pubA, privA, _ := ed25519.GenerateKey(rand.Reader)
	pubB, _, _ := ed25519.GenerateKey(rand.Reader)
	addrA, _ := addressFromPubKeyHex(hex.EncodeToString(pubA))
	addrB, _ := addressFromPubKeyHex(hex.EncodeToString(pubB))
	if _, err := db.ExecContext(ctx, `INSERT INTO accounts (address, balance_units, next_nonce, updated_at) VALUES (?, ?, 0, strftime('%s','now'))`, addrA, uint64(2_000_000)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, metaTotalMintedUnits, "2000000"); err != nil {
		t.Fatal(err)
	}

	tx := TransferTx{
		TxType: "transfer_v1", From: addrA, To: addrB, AmountUnits: 500_000,
		FeeUnits: DefaultTransferMinFee, Nonce: 0, TimestampUnix: time.Now().Unix(),
		PubKeyEd25519: hex.EncodeToString(pubA),
	}
	tx = signTransfer(t, tx, privA)
	h, err := tx.HashHex()
	if err != nil {
		t.Fatal(err)
	}
	tier, err := committedTransferTier([]pendingTransfer{{hash: h, tx: tx}})
	if err != nil {
		t.Fatal(err)
	}
	set, err := encodeCommittedSet(tier)
	if err != nil {
		t.Fatal(err)
	}
	root, err := committedSetRoot(tier)
	if err != nil {
		t.Fatal(err)
	}

	// Good block: committed root matches the set -> applied.
	good := &block.Block{Index: 5, Hash: "hash-5", TxSet: set, TxSetRoot: root}
	dbtx, _ := db.BeginTx(ctx, nil)
	if err := svc.applyCommittedBlockTxs(ctx, dbtx, good); err != nil {
		_ = dbtx.Rollback()
		t.Fatalf("apply committed set: %v", err)
	}
	if err := dbtx.Commit(); err != nil {
		t.Fatal(err)
	}
	var balB, balA uint64
	_ = db.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address=?`, addrB).Scan(&balB)
	_ = db.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address=?`, addrA).Scan(&balA)
	if balB != 500_000 {
		t.Fatalf("receiver balance = %d, want 500000", balB)
	}
	if balA != 2_000_000-500_000-DefaultTransferMinFee {
		t.Fatalf("sender balance = %d, want %d", balA, 2_000_000-500_000-DefaultTransferMinFee)
	}

	// Tampered root: rejected, nothing applied.
	tampered := &block.Block{Index: 6, Hash: "hash-6", TxSet: set, TxSetRoot: "deadbeefdeadbeef"}
	dbtx2, _ := db.BeginTx(ctx, nil)
	err = svc.applyCommittedBlockTxs(ctx, dbtx2, tampered)
	_ = dbtx2.Rollback()
	if !errors.Is(err, ErrTxSetRootMismatch) {
		t.Fatalf("tampered root: want ErrTxSetRootMismatch, got %v", err)
	}
}

// TestAppendPoHBlockCommitsTxSetWhenActive drives the producer with the activation height forced to
// 1: AppendPoHBlock must fill the block's tx set + root and apply it via the committed path.
func TestAppendPoHBlockCommitsTxSetWhenActive(t *testing.T) {
	t.Setenv("HACKME_TXSET_ACTIVATION_HEIGHT", "1")
	ResetTxSetActivationHeightForTest()
	defer ResetTxSetActivationHeightForTest()
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "enforce-mine.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := New(db)
	if _, _, err := svc.InitGenesis(ctx, "HMC-genminer00000001"); err != nil {
		t.Fatal(err)
	}
	pubA, privA, _ := ed25519.GenerateKey(rand.Reader)
	pubB, _, _ := ed25519.GenerateKey(rand.Reader)
	addrA, _ := addressFromPubKeyHex(hex.EncodeToString(pubA))
	addrB, _ := addressFromPubKeyHex(hex.EncodeToString(pubB))
	if _, err := db.ExecContext(ctx, `INSERT INTO accounts (address, balance_units, next_nonce, updated_at) VALUES (?, ?, 0, strftime('%s','now'))`, addrA, uint64(2_000_000)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, metaTotalMintedUnits, "2000000"); err != nil {
		t.Fatal(err)
	}
	tx := TransferTx{
		TxType: "transfer_v1", From: addrA, To: addrB, AmountUnits: 500_000,
		FeeUnits: DefaultTransferMinFee, Nonce: 0, TimestampUnix: time.Now().Unix(),
		PubKeyEd25519: hex.EncodeToString(pubA),
	}
	tx = signTransfer(t, tx, privA)
	if _, _, err := svc.SubmitTransferTx(ctx, tx); err != nil {
		t.Fatal(err)
	}
	m, err := svc.PoHTargetMod(ctx)
	if err != nil {
		t.Fatal(err)
	}
	n, e := firstPoHHit(m)
	b, err := svc.AppendPoHBlock(ctx, "HMC-node", n, e, 0, m, "")
	if err != nil {
		t.Fatalf("mine: %v", err)
	}
	if b.TxSetRoot == "" || len(b.TxSet) != 1 {
		t.Fatalf("block did not commit the tx set: root=%q n=%d", b.TxSetRoot, len(b.TxSet))
	}
	var balB uint64
	_ = db.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address=?`, addrB).Scan(&balB)
	if balB != 500_000 {
		t.Fatalf("receiver credited via committed path = %d, want 500000", balB)
	}
}
