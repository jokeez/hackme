package chain

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"

	"hackme/internal/block"
	"hackme/internal/store"
)

func TestRejectedEscrowReopenV1RequeuesAfterTheDebitIsFunded(t *testing.T) {
	t.Setenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_TXSET_ACTIVATION_HEIGHT", "1")
	ResetEconomyInBlockActivationHeightForTest()
	ResetTxSetActivationHeightForTest()
	defer ResetEconomyInBlockActivationHeightForTest()
	defer ResetTxSetActivationHeightForTest()

	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "reopen-retry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := New(db)
	payer := "HMC-1111111111111111"
	if _, _, err := svc.InitGenesis(ctx, payer); err != nil {
		t.Fatal(err)
	}
	preFundEscrow(t, ctx, db, payer, 50)
	const camp = "reopen-retry"
	if _, err := svc.OpenFuzzEscrow(ctx, camp, 10.0, 100); err != nil {
		t.Fatal(err)
	}
	commitPendingEconomy(t, ctx, svc, db, 5)
	if _, err := svc.FinalizeFuzzEscrow(ctx, camp); err != nil {
		t.Fatal(err)
	}
	commitPendingEconomy(t, ctx, svc, db, 6)
	var status string
	if err := db.QueryRowContext(ctx, `SELECT status FROM fuzz_campaign_escrow WHERE campaign_id=?`, camp).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "closed" {
		t.Fatalf("after close status=%s, want closed", status)
	}

	// Spend the refund so the first reopen is rejected, then restore it.
	var need uint64
	if err := db.QueryRowContext(ctx, `SELECT runs_pool_units-runs_paid_units FROM fuzz_campaign_escrow WHERE campaign_id=?`, camp).Scan(&need); err != nil {
		t.Fatal(err)
	}
	if need == 0 {
		t.Fatal("closed escrow has nothing unpaid to relock")
	}
	if _, err := db.ExecContext(ctx, `UPDATE accounts SET balance_units=0 WHERE address=?`, payer); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE wallet SET balance_units=0, balance_hmc=0 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ReopenFuzzEscrowForSettleDrain(ctx, camp); err != nil {
		t.Fatal(err)
	}
	commitPendingEconomy(t, ctx, svc, db, 7)
	var reject string
	if err := db.QueryRowContext(ctx, `SELECT reject_code FROM economy_pool WHERE kind=? AND status='rejected'`, BlockTxFuzzEscrowReopen).Scan(&reject); err != nil {
		t.Fatal(err)
	}
	if reject != "insufficient_balance" {
		t.Fatalf("reject=%s, want insufficient_balance", reject)
	}

	preFundEscrow(t, ctx, db, payer, 50)
	if _, err := svc.ReopenFuzzEscrowForSettleDrain(ctx, camp); err != nil {
		t.Fatal(err)
	}
	var pending int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM economy_pool WHERE kind=? AND status='pending'`, BlockTxFuzzEscrowReopen).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 1 {
		t.Fatalf("requeued reopen rows=%d, want 1", pending)
	}
	commitPendingEconomy(t, ctx, svc, db, 8)
	if err := db.QueryRowContext(ctx, `SELECT status FROM fuzz_campaign_escrow WHERE campaign_id=?`, camp).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "open" {
		t.Fatalf("after funded retry status=%s, want open", status)
	}
}

func TestRejectedEscrowClosedSettleRequeuesAfterReopen(t *testing.T) {
	t.Setenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_TXSET_ACTIVATION_HEIGHT", "1")
	ResetEconomyInBlockActivationHeightForTest()
	ResetTxSetActivationHeightForTest()
	defer ResetEconomyInBlockActivationHeightForTest()
	defer ResetTxSetActivationHeightForTest()

	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "settle-retry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := New(db)
	payer := "HMC-1111111111111111"
	miner := "HMC-2222222222222222"
	if _, _, err := svc.InitGenesis(ctx, payer); err != nil {
		t.Fatal(err)
	}
	preFundEscrow(t, ctx, db, payer, 50)
	const camp = "settle-retry"
	if _, err := svc.OpenFuzzEscrow(ctx, camp, 10.0, 100); err != nil {
		t.Fatal(err)
	}
	commitPendingEconomy(t, ctx, svc, db, 5)
	if _, err := db.ExecContext(ctx, `INSERT OR IGNORE INTO accounts(address, balance_units, next_nonce, updated_at) VALUES(?,0,0,0)`, miner); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.FinalizeFuzzEscrow(ctx, camp); err != nil {
		t.Fatal(err)
	}
	commitPendingEconomy(t, ctx, svc, db, 6)

	eventID := FuzzSettleEventID(camp, 11)
	disp, err := svc.QueueFuzzSettleForBlock(ctx, eventID, "run_floor", camp, miner, "")
	if err != nil || !disp.Pending {
		t.Fatalf("queue closed settle: %+v err=%v", disp, err)
	}
	commitPendingEconomy(t, ctx, svc, db, 7)
	var reject string
	if err := db.QueryRowContext(ctx, `SELECT reject_code FROM economy_pool WHERE kind=? AND status='rejected'`, BlockTxFuzzSettle).Scan(&reject); err != nil {
		t.Fatal(err)
	}
	if reject != "escrow_closed" {
		t.Fatalf("closed settle reject=%s, want escrow_closed", reject)
	}

	if _, err := svc.ReopenFuzzEscrowForSettleDrain(ctx, camp); err != nil {
		t.Fatal(err)
	}
	commitPendingEconomy(t, ctx, svc, db, 8)
	retry, err := svc.QueueFuzzSettleForBlock(ctx, eventID, "run_floor", camp, miner, "")
	if err != nil || !retry.Pending || retry.Reject != "" {
		t.Fatalf("reopen did not requeue the closed settle: %+v err=%v", retry, err)
	}
	commitPendingEconomy(t, ctx, svc, db, 9)
	ok, err := svc.HasFuzzSettleApplied(ctx, eventID)
	if err != nil || !ok {
		t.Fatalf("retried settle was not applied: ok=%v err=%v", ok, err)
	}
}

func commitPendingEconomy(t *testing.T, ctx context.Context, svc *Service, db *sql.DB, index uint64) {
	t.Helper()
	rows, err := db.QueryContext(ctx, `SELECT kind, body_json FROM economy_pool WHERE status='pending' ORDER BY kind, tx_hash`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var set []BlockTx
	for rows.Next() {
		var kind, body string
		if err := rows.Scan(&kind, &body); err != nil {
			t.Fatal(err)
		}
		set = append(set, BlockTx{Kind: kind, Body: json.RawMessage(body)})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(set) == 0 {
		t.Fatalf("block %d has no pending economy txs", index)
	}
	encoded, err := encodeCommittedSet(set)
	if err != nil {
		t.Fatal(err)
	}
	root, err := committedSetRoot(set)
	if err != nil {
		t.Fatal(err)
	}
	b := &block.Block{Index: index, Hash: "hash-retry", Timestamp: 1_700_000_000, TxSet: encoded, TxSetRoot: root}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.applyCommittedBlockTxs(ctx, tx, b); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}
