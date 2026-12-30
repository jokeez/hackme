package main

import (
	"context"
	"strconv"
	"testing"
	"time"

	"hackme/internal/chain"
)

func enableLongAddressesForTest(t *testing.T) {
	t.Helper()
	t.Setenv("HACKME_ECONOMICS_V2_ACTIVATION_HEIGHT", "1")
	chain.ResetEconomicsV2ActivationHeightForTest()
	t.Cleanup(chain.ResetEconomicsV2ActivationHeightForTest)
}

func fundHubAccount(t *testing.T, f *poolEscrowFixture, addr string, units uint64) {
	t.Helper()
	if _, err := f.a.db.Exec(`INSERT INTO accounts (address, balance_units, next_nonce, updated_at) VALUES (?, ?, 0, strftime('%s','now'))
		ON CONFLICT(address) DO UPDATE SET balance_units = excluded.balance_units`, addr, units); err != nil {
		t.Fatal(err)
	}
	_, _ = f.a.db.Exec(`INSERT INTO meta(key, value) VALUES('econ_total_minted_units', ?) ON CONFLICT(key) DO UPDATE SET value = CAST(value AS INTEGER) + ?`, strconv.FormatUint(units, 10), units)
}

func TestHubRefundDebitsCoveringLongAccount(t *testing.T) {
	enableLongAddressesForTest(t)
	f := newPoolEscrowFixture(t)
	ctx := context.Background()
	if err := f.a.ensureOrdersPoolEscrowTable(ctx); err != nil {
		t.Fatal(err)
	}
	short := f.a.signer.Address()
	long := f.a.signer.LongAddress()
	need := chain.HMCToUnits(2) + chain.DefaultTransferMinFee
	fundHubAccount(t, f, short, 1)
	fundHubAccount(t, f, long, need)
	camp := "campaign-pool-hub-long-refund"
	if _, err := f.a.db.Exec(`INSERT INTO orders_pool_escrow (campaign_id, funding_tx, owner, funded_units, created_at) VALUES (?,?,?,?,?)`,
		camp, poolEscrowHash(71), f.owner.LongAddress(), chain.HMCToUnits(6), time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	f.a.queueOrdersPoolRefund(ctx, camp, chain.HMCToUnits(2), "long hub debit")
	f.a.ordersPoolRefundTick(ctx)
	_, st, txHash, _ := poolRefundRow(t, f.a, camp)
	if st != "sent" || txHash == "" {
		t.Fatalf("refund st=%s tx=%q", st, txHash)
	}
	row, found, err := f.a.chain.TransferTxByHash(ctx, txHash)
	if err != nil || !found {
		t.Fatalf("refund tx: found=%v err=%v", found, err)
	}
	if row.From != long {
		t.Fatalf("refund from %s want hub long %s (short %s)", row.From, long, short)
	}
	if row.To != f.owner.LongAddress() {
		t.Fatalf("refund to %s want customer long", row.To)
	}
}

func TestHubRefundFallsBackToLegacyWhenLongIsShort(t *testing.T) {
	enableLongAddressesForTest(t)
	f := newPoolEscrowFixture(t)
	ctx := context.Background()
	if err := f.a.ensureOrdersPoolEscrowTable(ctx); err != nil {
		t.Fatal(err)
	}
	short := f.a.signer.Address()
	long := f.a.signer.LongAddress()
	need := chain.HMCToUnits(2) + chain.DefaultTransferMinFee
	fundHubAccount(t, f, short, need)
	fundHubAccount(t, f, long, need-1)
	camp := "campaign-pool-hub-short-refund"
	if _, err := f.a.db.Exec(`INSERT INTO orders_pool_escrow (campaign_id, funding_tx, owner, funded_units, created_at) VALUES (?,?,?,?,?)`,
		camp, poolEscrowHash(72), f.owner.Address(), chain.HMCToUnits(6), time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	f.a.queueOrdersPoolRefund(ctx, camp, chain.HMCToUnits(2), "legacy hub debit")
	f.a.ordersPoolRefundTick(ctx)
	_, _, txHash, _ := poolRefundRow(t, f.a, camp)
	row, found, err := f.a.chain.TransferTxByHash(ctx, txHash)
	if err != nil || !found {
		t.Fatalf("refund tx: found=%v err=%v", found, err)
	}
	if row.From != short {
		t.Fatalf("refund from %s want hub legacy %s", row.From, short)
	}
}

func TestHubRefundDoesNotAddLongAndLegacyBalances(t *testing.T) {
	enableLongAddressesForTest(t)
	f := newPoolEscrowFixture(t)
	ctx := context.Background()
	short := f.a.signer.Address()
	long := f.a.signer.LongAddress()
	need := chain.HMCToUnits(2) + chain.DefaultTransferMinFee
	half := need / 2
	fundHubAccount(t, f, short, half)
	fundHubAccount(t, f, long, half)
	from, _, err := f.a.selectHubRefundDebit(ctx, need)
	if err == nil {
		t.Fatalf("merged hub debit succeeded from %s", from)
	}
}

func TestHubRefundMemoScanSeesLongDebit(t *testing.T) {
	enableLongAddressesForTest(t)
	f := newPoolEscrowFixture(t)
	ctx := context.Background()
	if err := f.a.ensureOrdersPoolEscrowTable(ctx); err != nil {
		t.Fatal(err)
	}
	long := f.a.signer.LongAddress()
	need := chain.HMCToUnits(1) + chain.DefaultTransferMinFee
	fundHubAccount(t, f, f.a.signer.Address(), 0)
	fundHubAccount(t, f, long, need+chain.HMCToUnits(1))
	camp := "campaign-pool-hub-long-memo"
	if _, err := f.a.db.Exec(`INSERT INTO orders_pool_escrow (campaign_id, funding_tx, owner, funded_units, created_at) VALUES (?,?,?,?,?)`,
		camp, poolEscrowHash(73), f.owner.Address(), chain.HMCToUnits(4), time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	f.a.queueOrdersPoolRefund(ctx, camp, chain.HMCToUnits(1), "memo scan")
	f.a.ordersPoolRefundTick(ctx)
	_, _, txHash, memo := poolRefundRow(t, f.a, camp)
	if txHash == "" || memo == "" {
		t.Fatal("expected a submitted refund")
	}
	got, ok := f.a.findHubRefundByMemo(ctx, memo)
	if !ok || got != txHash {
		t.Fatalf("memo scan hash=%s ok=%v want %s", got, ok, txHash)
	}
}
