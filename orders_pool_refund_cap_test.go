package main

import (
	"context"
	"testing"
	"time"

	"hackme/internal/chain"
)

func TestOrdersPoolRefundCannotExceedFunded(t *testing.T) {
	f := newPoolEscrowFixture(t)
	ctx := context.Background()
	if err := f.a.ensureOrdersPoolEscrowTable(ctx); err != nil {
		t.Fatal(err)
	}
	camp := "campaign-pool-cap"
	funded := chain.HMCToUnits(5)
	_, _ = f.a.db.Exec(`INSERT INTO orders_pool_escrow (campaign_id, funding_tx, owner, funded_units, created_at) VALUES (?,?,?,?,?)`,
		camp, poolEscrowHash(21), f.owner.Address(), funded, time.Now().Unix())
	f.a.queueOrdersPoolRefund(ctx, camp, chain.HMCToUnits(2), "overpayment")
	f.a.queueOrdersPoolRefund(ctx, camp, funded, "v2 open rejected")
	var queued uint64
	if err := f.a.db.QueryRow(`SELECT refund_units FROM orders_pool_escrow WHERE campaign_id=?`, camp).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != funded {
		t.Fatalf("queued %d want funded %d", queued, funded)
	}
}

func TestOrdersPoolRefundCountsAlreadyPaid(t *testing.T) {
	f := newPoolEscrowFixture(t)
	ctx := context.Background()
	if err := f.a.ensureOrdersPoolEscrowTable(ctx); err != nil {
		t.Fatal(err)
	}
	camp := "campaign-pool-paid"
	funded := chain.HMCToUnits(5)
	paid := chain.HMCToUnits(2)
	_, _ = f.a.db.Exec(`INSERT INTO orders_pool_escrow (campaign_id, funding_tx, owner, funded_units, refund_paid_units, created_at) VALUES (?,?,?,?,?,?)`,
		camp, poolEscrowHash(22), f.owner.Address(), funded, paid, time.Now().Unix())
	hub := f.a.signer.Address()
	f.putTransfer("refundpaid1", "included", hub, f.owner.Address(), 2, ordersPoolRefundMemoPrefix+camp+":0")
	f.a.queueOrdersPoolRefund(ctx, camp, funded, "v2 open rejected")
	var queued uint64
	if err := f.a.db.QueryRow(`SELECT refund_units FROM orders_pool_escrow WHERE campaign_id=?`, camp).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != funded-paid {
		t.Fatalf("queued %d want remainder %d", queued, funded-paid)
	}
}

func TestOrdersPoolRefundDoesNotDoubleCountIncludedInflight(t *testing.T) {
	f := newPoolEscrowFixture(t)
	ctx := context.Background()
	if err := f.a.ensureOrdersPoolEscrowTable(ctx); err != nil {
		t.Fatal(err)
	}
	camp := "campaign-pool-inflight"
	funded := chain.HMCToUnits(5)
	paid := chain.HMCToUnits(2)
	hub := f.a.signer.Address()
	_, _ = f.a.db.Exec(`INSERT INTO orders_pool_escrow (campaign_id, funding_tx, owner, funded_units, refund_units, refund_status, refund_tx, refund_sent_units, created_at) VALUES (?,?,?,?,?,?,?,?,?)`,
		camp, poolEscrowHash(23), f.owner.Address(), funded, paid, "sent", "refundinflight1", paid, time.Now().Unix())
	f.putTransfer("refundinflight1", "included", hub, f.owner.Address(), 2, ordersPoolRefundMemoPrefix+camp+":0")
	f.a.queueOrdersPoolRefund(ctx, camp, funded, "campaign closed")
	var queued uint64
	if err := f.a.db.QueryRow(`SELECT refund_units FROM orders_pool_escrow WHERE campaign_id=?`, camp).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != funded {
		t.Fatalf("queued %d want funded %d; included in-flight refund was counted twice", queued, funded)
	}
}
