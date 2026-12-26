package chain

import (
	"context"
	"path/filepath"
	"testing"

	"hackme/internal/nodecrypto"
	"hackme/internal/store"
)

func TestFollowerReplayDoesNotRebindHubWallet(t *testing.T) {
	t.Setenv("HACKME_P2P_SYNC_STATE_REPLAY_ENABLED", "1")
	t.Setenv("HACKME_SKIP_WALLET_REBIND", "")
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "follower.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	signer, err := nodecrypto.LoadOrCreate(filepath.Join(t.TempDir(), "signer"))
	if err != nil {
		t.Fatal(err)
	}
	svc := NewWithSigner(db, signer)
	if _, _, err := svc.InitGenesis(ctx, "HMC-genminer00000001"); err != nil {
		t.Fatal(err)
	}
	const hub = "HMC-dfc143732a1fc3bc"
	const units = uint64(6_460_910_326)
	if _, err := db.ExecContext(ctx, `UPDATE wallet SET address=?, balance_units=? WHERE id=1`, hub, units); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO accounts (address, balance_units, next_nonce, updated_at) VALUES (?, ?, 0, strftime('%s','now'))
		ON CONFLICT(address) DO UPDATE SET balance_units=excluded.balance_units`, hub, units); err != nil {
		t.Fatal(err)
	}
	if err := svc.RebindWalletToSigner(ctx); err != nil {
		t.Fatal(err)
	}
	var walletAddr string
	var hubBal, signerBal uint64
	if err := db.QueryRowContext(ctx, `SELECT address FROM wallet WHERE id=1`).Scan(&walletAddr); err != nil {
		t.Fatal(err)
	}
	if walletAddr != hub {
		t.Fatalf("follower rebind moved wallet to %s", walletAddr)
	}
	if err := db.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address=?`, hub).Scan(&hubBal); err != nil {
		t.Fatal(err)
	}
	if hubBal != units {
		t.Fatalf("hub balance = %d, want %d", hubBal, units)
	}
	_ = db.QueryRowContext(ctx, `SELECT COALESCE(balance_units,0) FROM accounts WHERE address=?`, signer.Address()).Scan(&signerBal)
	if signerBal != 0 {
		t.Fatalf("follower signer received %d units", signerBal)
	}
}
