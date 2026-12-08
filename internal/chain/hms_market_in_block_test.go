package chain

import (
	"context"
	"path/filepath"
	"testing"

	"hackme/internal/hms"
	"hackme/internal/store"
)

func marketSvc(t *testing.T) (*Service, context.Context) {
	t.Helper()
	t.Setenv("HMS_MARKET_PAYMENT_HMAC_SECRET", "test-hmac-secret")
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "chain.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := New(db)
	if _, _, err := svc.InitGenesis(ctx, DevFeeAddress); err != nil {
		t.Fatal(err)
	}
	return svc, ctx
}

func TestHmsMarketPayRidesInBlock(t *testing.T) {
	t.Setenv("HACKME_TXSET_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT", "1")
	ResetTxSetActivationHeightForTest()
	ResetEconomyInBlockActivationHeightForTest()
	defer ResetTxSetActivationHeightForTest()
	defer ResetEconomyInBlockActivationHeightForTest()

	svc, ctx := marketSvc(t)
	q, err := hms.QuoteStorageOrder(1<<30, 30)
	if err != nil {
		t.Fatal(err)
	}

	var balBefore uint64
	_ = svc.db.QueryRowContext(ctx, `SELECT balance_units FROM wallet WHERE id=1`).Scan(&balBefore)

	// Admin path at/above the height enqueues and returns the receipt; no debit yet.
	res, err := svc.PayHMSStorageMarket(ctx, "bk", 1<<30, 30, q.QuoteHash, "k1")
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if res.PaymentProof == "" || res.PaymentID == "" {
		t.Fatalf("receipt not produced at submit: %+v", res)
	}
	var balPending uint64
	_ = svc.db.QueryRowContext(ctx, `SELECT balance_units FROM wallet WHERE id=1`).Scan(&balPending)
	if balPending != balBefore {
		t.Fatalf("wallet moved before inclusion: %d -> %d", balBefore, balPending)
	}
	var pending int
	_ = svc.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM economy_pool WHERE kind=? AND status='pending'`, BlockTxHmsMarketPay).Scan(&pending)
	if pending != 1 {
		t.Fatalf("market pending = %d, want 1", pending)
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
	if len(b.TxSet) != 1 {
		t.Fatalf("committed set = %d, want 1", len(b.TxSet))
	}

	var balAfter uint64
	_ = svc.db.QueryRowContext(ctx, `SELECT balance_units FROM wallet WHERE id=1`).Scan(&balAfter)
	// DevFee == wallet here, so the fee returns to the wallet and the net debit is the storage leg.
	wantNet := HMCToUnits(res.StorageHMC)
	if balBefore-balAfter != wantNet {
		t.Fatalf("net debit = %d, want storage %d (before %d after %d)", balBefore-balAfter, wantNet, balBefore, balAfter)
	}
	var poolN int
	_ = svc.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM economy_pool WHERE status='pending'`).Scan(&poolN)
	if poolN != 0 {
		t.Fatalf("economy_pool still has %d pending", poolN)
	}
	var escrow uint64
	_ = svc.db.QueryRowContext(ctx, `SELECT CAST(value AS INTEGER) FROM meta WHERE key=?`, metaHMSMarketEscrowUnits).Scan(&escrow)
	if escrow == 0 {
		t.Fatal("market escrow counter not raised")
	}
}

func TestApplyHmsMarketPayIdempotent(t *testing.T) {
	ResetEconomyInBlockActivationHeightForTest()
	svc, ctx := marketSvc(t)
	q, err := hms.QuoteStorageOrder(1<<30, 30)
	if err != nil {
		t.Fatal(err)
	}
	body, _, err := svc.priceHmsMarketPay(1<<30, 30, q.QuoteHash, "idem-k")
	if err != nil {
		t.Fatal(err)
	}
	dbtx, _ := svc.db.BeginTx(ctx, nil)
	applied, rej, err := svc.applyHmsMarketPayV1(ctx, dbtx, 5, 1_700_000_000, body)
	if err != nil || !applied || rej != "" {
		_ = dbtx.Rollback()
		t.Fatalf("first apply: applied=%v rej=%q err=%v", applied, rej, err)
	}
	if err := dbtx.Commit(); err != nil {
		t.Fatal(err)
	}
	dbtx2, _ := svc.db.BeginTx(ctx, nil)
	applied2, rej2, err := svc.applyHmsMarketPayV1(ctx, dbtx2, 6, 1_700_000_100, body)
	_ = dbtx2.Rollback()
	if err != nil || applied2 || rej2 != "idempotent_replay" {
		t.Fatalf("replay: applied=%v rej=%q err=%v, want false/idempotent_replay/nil", applied2, rej2, err)
	}
}
