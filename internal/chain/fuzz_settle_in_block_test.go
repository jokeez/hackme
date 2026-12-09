package chain

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"hackme/internal/block"
	"hackme/internal/store"
)

func TestFuzzSettleCommitsInBlockOnce(t *testing.T) {
	t.Setenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_TXSET_ACTIVATION_HEIGHT", "1")
	ResetEconomyInBlockActivationHeightForTest()
	ResetTxSetActivationHeightForTest()
	defer ResetEconomyInBlockActivationHeightForTest()
	defer ResetTxSetActivationHeightForTest()

	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "settle.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := New(db)
	payer := "HMC-1111111111111111"
	miner := "HMC-2222222222222222"
	if _, _, err := svc.InitGenesis(ctx, payer); err != nil {
		t.Fatal(err)
	}
	preFundEscrow(t, ctx, db, payer, 50)
	if _, err := svc.OpenFuzzEscrow(ctx, "blk-camp", 10.0, 100); err != nil {
		t.Fatal(err)
	}

	eventID := FuzzSettleEventID("blk-camp", 7)
	disp, err := svc.QueueFuzzSettleForBlock(ctx, eventID, "run", "blk-camp", miner, "")
	if err != nil || !disp.Pending {
		t.Fatalf("queue: %+v err=%v", disp, err)
	}
	again, err := svc.QueueFuzzSettleForBlock(ctx, eventID, "run", "blk-camp", miner, "")
	if err != nil || !again.Pending || again.Applied {
		t.Fatalf("requeue must stay pending: %+v err=%v", again, err)
	}
	var poolN int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM economy_pool WHERE status='pending' AND kind=?`, BlockTxFuzzSettle).Scan(&poolN); err != nil {
		t.Fatal(err)
	}
	if poolN != 1 {
		t.Fatalf("pending settles = %d, want 1", poolN)
	}

	var bodyJSON string
	if err := db.QueryRowContext(ctx, `SELECT body_json FROM economy_pool WHERE kind=?`, BlockTxFuzzSettle).Scan(&bodyJSON); err != nil {
		t.Fatal(err)
	}
	bt := BlockTx{Kind: BlockTxFuzzSettle, Body: json.RawMessage(bodyJSON)}
	encoded, err := encodeCommittedSet([]BlockTx{bt})
	if err != nil {
		t.Fatal(err)
	}
	root, err := committedSetRoot([]BlockTx{bt})
	if err != nil {
		t.Fatal(err)
	}
	b := &block.Block{Index: 5, Hash: "hash-settle", Timestamp: 1_700_000_000, TxSet: encoded, TxSetRoot: root}
	dbtx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.applyCommittedBlockTxs(ctx, dbtx, b); err != nil {
		_ = dbtx.Rollback()
		t.Fatal(err)
	}
	if err := dbtx.Commit(); err != nil {
		t.Fatal(err)
	}

	var bal uint64
	if err := db.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address=?`, miner).Scan(&bal); err != nil {
		t.Fatal(err)
	}
	if bal == 0 {
		t.Fatal("miner was not credited by the block")
	}
	row, err := svc.GetFuzzEscrow(ctx, "blk-camp")
	if err != nil {
		t.Fatal(err)
	}
	if row.RunsDone != 1 {
		t.Fatalf("runs_done=%d want 1", row.RunsDone)
	}
	ok, err := svc.HasFuzzSettleApplied(ctx, eventID)
	if err != nil || !ok {
		t.Fatalf("applied event missing: ok=%v err=%v", ok, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM economy_pool WHERE kind=?`, BlockTxFuzzSettle).Scan(&poolN); err != nil {
		t.Fatal(err)
	}
	if poolN != 0 {
		t.Fatalf("pool still has %d settle rows", poolN)
	}

	// A second block carrying the same event must not pay again.
	dbtx, err = db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.applyCommittedBlockTxs(ctx, dbtx, b); err != nil {
		_ = dbtx.Rollback()
		t.Fatal(err)
	}
	if err := dbtx.Commit(); err != nil {
		t.Fatal(err)
	}
	row, err = svc.GetFuzzEscrow(ctx, "blk-camp")
	if err != nil {
		t.Fatal(err)
	}
	if row.RunsDone != 1 {
		t.Fatalf("replay runs_done=%d want 1", row.RunsDone)
	}
	var bal2 uint64
	if err := db.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address=?`, miner).Scan(&bal2); err != nil {
		t.Fatal(err)
	}
	if bal2 != bal {
		t.Fatalf("replay changed the miner balance %d -> %d", bal, bal2)
	}
	done, err := svc.QueueFuzzSettleForBlock(ctx, eventID, "run", "blk-camp", miner, "")
	if err != nil || !done.Applied {
		t.Fatalf("after the block the outbox must ACK, not requeue: %+v err=%v", done, err)
	}
}
