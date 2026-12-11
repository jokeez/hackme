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

func TestFuzzEscrowOpenReplaysOnAWitness(t *testing.T) {
	t.Setenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_TXSET_ACTIVATION_HEIGHT", "1")
	ResetEconomyInBlockActivationHeightForTest()
	ResetTxSetActivationHeightForTest()
	defer ResetEconomyInBlockActivationHeightForTest()
	defer ResetTxSetActivationHeightForTest()

	ctx := context.Background()
	openDB := func(name string) (*Service, *sql.DB) {
		t.Helper()
		db, err := store.Open(filepath.Join(t.TempDir(), name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		svc := New(db)
		payer := "HMC-1111111111111111"
		if _, _, err := svc.InitGenesis(ctx, payer); err != nil {
			t.Fatal(err)
		}
		preFundEscrow(t, ctx, db, payer, 50)
		return svc, db
	}
	hub, hubDB := openDB("hub.db")
	wit, witDB := openDB("wit.db")

	if _, err := hub.OpenFuzzEscrow(ctx, "open-camp", 10.0, 100); err != nil {
		t.Fatal(err)
	}
	var bodyJSON string
	if err := hubDB.QueryRowContext(ctx, `SELECT body_json FROM economy_pool WHERE kind=? AND status='pending'`, BlockTxFuzzEscrowOpen).Scan(&bodyJSON); err != nil {
		t.Fatal(err)
	}
	bt := BlockTx{Kind: BlockTxFuzzEscrowOpen, Body: json.RawMessage(bodyJSON)}
	encoded, err := encodeCommittedSet([]BlockTx{bt})
	if err != nil {
		t.Fatal(err)
	}
	root, err := committedSetRoot([]BlockTx{bt})
	if err != nil {
		t.Fatal(err)
	}
	b := &block.Block{Index: 5, Hash: "hash-open", Timestamp: 1_700_000_000, TxSet: encoded, TxSetRoot: root}

	// Hub already booked the open. Replaying the block must not debit twice.
	var balBefore uint64
	if err := hubDB.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address=?`, "HMC-1111111111111111").Scan(&balBefore); err != nil {
		t.Fatal(err)
	}
	dbtx, err := hubDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.applyCommittedBlockTxs(ctx, dbtx, b); err != nil {
		_ = dbtx.Rollback()
		t.Fatal(err)
	}
	if err := dbtx.Commit(); err != nil {
		t.Fatal(err)
	}
	var balAfter uint64
	if err := hubDB.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address=?`, "HMC-1111111111111111").Scan(&balAfter); err != nil {
		t.Fatal(err)
	}
	if balAfter != balBefore {
		t.Fatalf("hub replay changed the balance %d -> %d", balBefore, balAfter)
	}

	// Witness has the same starting funds and only the block.
	wtx, err := witDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := wit.applyCommittedBlockTxs(ctx, wtx, b); err != nil {
		_ = wtx.Rollback()
		t.Fatal(err)
	}
	if err := wtx.Commit(); err != nil {
		t.Fatal(err)
	}
	var witBal uint64
	if err := witDB.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address=?`, "HMC-1111111111111111").Scan(&witBal); err != nil {
		t.Fatal(err)
	}
	if witBal != balAfter {
		t.Fatalf("witness balance %d, hub %d", witBal, balAfter)
	}
	hRow, err := hub.GetFuzzEscrow(ctx, "open-camp")
	if err != nil {
		t.Fatal(err)
	}
	wRow, err := wit.GetFuzzEscrow(ctx, "open-camp")
	if err != nil {
		t.Fatal(err)
	}
	if hRow.RunsPoolHMC != wRow.RunsPoolHMC || hRow.BountyPoolHMC != wRow.BountyPoolHMC || hRow.Status != wRow.Status {
		t.Fatalf("escrow diverged hub=%+v witness=%+v", hRow, wRow)
	}
}

// TestApplyFuzzEscrowOpenV1RejectsUnfundedBudget is the amount contract: a committed
// body whose escrow is larger than the debit must be a soft reject. The block stays
// valid, and no escrow row is booked.
func TestApplyFuzzEscrowOpenV1RejectsUnfundedBudget(t *testing.T) {
	t.Setenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_TXSET_ACTIVATION_HEIGHT", "1")
	ResetEconomyInBlockActivationHeightForTest()
	ResetTxSetActivationHeightForTest()
	defer ResetEconomyInBlockActivationHeightForTest()
	defer ResetTxSetActivationHeightForTest()

	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "open.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	svc := New(db)
	payer := "HMC-1111111111111111"
	if _, _, err := svc.InitGenesis(ctx, payer); err != nil {
		t.Fatal(err)
	}
	preFundEscrow(t, ctx, db, payer, 50)
	if _, err := svc.OpenFuzzEscrow(ctx, "priced", 10.0, 100); err != nil {
		t.Fatal(err)
	}
	var bodyJSON string
	if err := db.QueryRowContext(ctx, `SELECT body_json FROM economy_pool WHERE kind=?`, BlockTxFuzzEscrowOpen).Scan(&bodyJSON); err != nil {
		t.Fatal(err)
	}
	var body FuzzEscrowOpenBody
	if err := json.Unmarshal([]byte(bodyJSON), &body); err != nil {
		t.Fatal(err)
	}
	// A second node sees only the body. Inflate the booked escrow without paying more.
	body.CampaignID = "unfunded"
	body.BudgetUnits += HMCToUnits(100)
	body.BountyPoolUnits += HMCToUnits(100)
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	var balBefore uint64
	if err := db.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address=?`, payer).Scan(&balBefore); err != nil {
		t.Fatal(err)
	}
	dbtx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	applied, rej, err := svc.applyEconomyBlockTx(ctx, dbtx, 5, 1_700_000_000, BlockTx{Kind: BlockTxFuzzEscrowOpen, Body: raw})
	_ = dbtx.Rollback()
	if err != nil {
		t.Fatalf("amount mismatch must be a soft reject, got %v", err)
	}
	if applied || rej != "amount_mismatch" {
		t.Fatalf("applied=%v rej=%q, want false/amount_mismatch", applied, rej)
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_campaign_escrow WHERE campaign_id=?`, "unfunded").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("rejected open booked an escrow row")
	}
	var balAfter uint64
	if err := db.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address=?`, payer).Scan(&balAfter); err != nil {
		t.Fatal(err)
	}
	if balAfter != balBefore {
		t.Fatalf("rejected open moved the balance %d -> %d", balBefore, balAfter)
	}

	// Pools that do not add up to the budget are the same reject, even when the debit matches the budget.
	body.BudgetUnits = body.DebitUnits
	body.BountyPoolUnits = 1
	body.RunsPoolUnits = 1
	body.PerRunUnits = 1
	raw, _ = json.Marshal(body)
	dbtx, err = db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	applied, rej, err = svc.applyEconomyBlockTx(ctx, dbtx, 5, 1_700_000_000, BlockTx{Kind: BlockTxFuzzEscrowOpen, Body: raw})
	_ = dbtx.Rollback()
	if err != nil || applied || rej != "amount_mismatch" {
		t.Fatalf("pool mismatch: applied=%v rej=%q err=%v", applied, rej, err)
	}
}

func TestApplyFuzzEscrowReopenV1RejectsUnderfund(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "reopen.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	svc := New(db)
	payer := "HMC-1111111111111111"
	if _, _, err := svc.InitGenesis(ctx, payer); err != nil {
		t.Fatal(err)
	}
	preFundEscrow(t, ctx, db, payer, 50)
	if _, err := svc.OpenFuzzEscrow(ctx, "relock", 10.0, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE fuzz_campaign_escrow SET status='closed' WHERE campaign_id=?`, "relock"); err != nil {
		t.Fatal(err)
	}
	var runs, paid uint64
	if err := db.QueryRowContext(ctx, `SELECT runs_pool_units, runs_paid_units FROM fuzz_campaign_escrow WHERE campaign_id=?`, "relock").Scan(&runs, &paid); err != nil {
		t.Fatal(err)
	}
	if runs <= paid {
		t.Fatal("fixture has nothing unpaid to relock")
	}
	dbtx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	applied, rej, err := svc.applyFuzzEscrowReopenV1(ctx, dbtx, FuzzEscrowReopenBody{
		CampaignID: "relock", DebitAddress: payer, DebitUnits: 1,
	})
	_ = dbtx.Rollback()
	if err != nil || applied || rej != "amount_mismatch" {
		t.Fatalf("underfunded reopen: applied=%v rej=%q err=%v", applied, rej, err)
	}
	var status string
	if err := db.QueryRowContext(ctx, `SELECT status FROM fuzz_campaign_escrow WHERE campaign_id=?`, "relock").Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "closed" {
		t.Fatalf("status=%s, want closed", status)
	}
	// The queued amount may be larger than what a later settle left unpaid.
	// That reopen still pays exactly the remainder and opens the row.
	dbtx, err = db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	applied, rej, err = svc.applyFuzzEscrowReopenV1(ctx, dbtx, FuzzEscrowReopenBody{
		CampaignID: "relock", DebitAddress: payer, DebitUnits: runs - paid + 50,
	})
	if err != nil || !applied || rej != "" {
		_ = dbtx.Rollback()
		t.Fatalf("overstated reopen: applied=%v rej=%q err=%v", applied, rej, err)
	}
	if err := dbtx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT status FROM fuzz_campaign_escrow WHERE campaign_id=?`, "relock").Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "open" {
		t.Fatalf("status=%s, want open", status)
	}
}
