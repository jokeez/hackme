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

func TestApplyFuzzSettleV1RejectsPayAbovePerRun(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "settle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	svc := New(db)
	payer := "HMC-1111111111111111"
	miner := "HMC-2222222222222222"
	if _, _, err := svc.InitGenesis(ctx, payer); err != nil {
		t.Fatal(err)
	}
	preFundEscrow(t, ctx, db, payer, 50)
	if _, err := svc.OpenFuzzEscrow(ctx, "cap", 10.0, 100); err != nil {
		t.Fatal(err)
	}
	var per, pool uint64
	if err := db.QueryRowContext(ctx, `SELECT per_run_units, runs_pool_units FROM fuzz_campaign_escrow WHERE campaign_id=?`, "cap").Scan(&per, &pool); err != nil {
		t.Fatal(err)
	}
	if per == 0 || pool <= per {
		t.Fatalf("fixture per=%d pool=%d", per, pool)
	}
	pay := pool
	dbtx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	applied, rej, err := svc.applyFuzzSettleV1(ctx, dbtx, 1, FuzzSettleBody{
		EventID: "evt-over", SettleKind: "run", CampaignID: "cap", MinerAddress: miner, PayUnits: &pay,
	})
	_ = dbtx.Rollback()
	if err != nil || applied || rej != "amount_mismatch" {
		t.Fatalf("oversize pay: applied=%v rej=%q err=%v", applied, rej, err)
	}
	var minerBal uint64
	_ = db.QueryRowContext(ctx, `SELECT COALESCE(balance_units,0) FROM accounts WHERE address=?`, miner).Scan(&minerBal)
	if minerBal != 0 {
		t.Fatalf("oversize pay credited %d", minerBal)
	}
	// A floor slice below per-run still pays.
	floor := per / 10
	if floor == 0 {
		floor = 1
	}
	dbtx, err = db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	applied, rej, err = svc.applyFuzzSettleV1(ctx, dbtx, 1, FuzzSettleBody{
		EventID: "evt-floor", SettleKind: "run_floor", CampaignID: "cap", MinerAddress: miner, PayUnits: &floor,
	})
	if err != nil || !applied || rej != "" {
		_ = dbtx.Rollback()
		t.Fatalf("floor pay: applied=%v rej=%q err=%v", applied, rej, err)
	}
	if err := dbtx.Commit(); err != nil {
		t.Fatal(err)
	}
	// A floor rate above 100% is not a stored pay. It must not drain the runs pool.
	huge := 50000
	dbtx, err = db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	applied, rej, err = svc.applyFuzzSettleV1(ctx, dbtx, 1, FuzzSettleBody{
		EventID: "evt-bps", SettleKind: "run_floor", CampaignID: "cap", MinerAddress: miner, FloorBPS: &huge,
	})
	_ = dbtx.Rollback()
	if err != nil || applied || rej != "amount_mismatch" {
		t.Fatalf("oversize floor bps: applied=%v rej=%q err=%v", applied, rej, err)
	}
}

func TestApplyFuzzEscrowCloseV1RejectsForeignAddress(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "close.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	svc := New(db)
	payer := "HMC-1111111111111111"
	stranger := "HMC-3333333333333333"
	if _, _, err := svc.InitGenesis(ctx, payer); err != nil {
		t.Fatal(err)
	}
	preFundEscrow(t, ctx, db, payer, 50)
	if _, err := svc.OpenFuzzEscrow(ctx, "close-addr", 10.0, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE fuzz_campaign_escrow SET debit_address=? WHERE campaign_id=?`, payer, "close-addr"); err != nil {
		t.Fatal(err)
	}
	dbtx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	applied, rej, err := svc.applyFuzzEscrowCloseV1(ctx, dbtx, FuzzEscrowCloseBody{
		CampaignID: "close-addr", DebitAddress: stranger, RefundUnits: 1,
	})
	_ = dbtx.Rollback()
	if err != nil || applied || rej != "amount_mismatch" {
		t.Fatalf("foreign close: applied=%v rej=%q err=%v", applied, rej, err)
	}
	var status string
	if err := db.QueryRowContext(ctx, `SELECT status FROM fuzz_campaign_escrow WHERE campaign_id=?`, "close-addr").Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status == "closed" {
		t.Fatal("foreign close flipped the row")
	}
	dbtx, err = db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	applied, rej, err = svc.applyFuzzEscrowCloseV1(ctx, dbtx, FuzzEscrowCloseBody{
		CampaignID: "close-addr", DebitAddress: payer,
	})
	if err != nil || !applied || rej != "" {
		_ = dbtx.Rollback()
		t.Fatalf("matching close: applied=%v rej=%q err=%v", applied, rej, err)
	}
	if err := dbtx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestApplyFuzzEscrowOpenV1SoftRejectsBadBodies(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "open-bad.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	svc := New(db)
	payer := "HMC-1111111111111111"
	attacker := "HMC-2222222222222222"
	if _, _, err := svc.InitGenesis(ctx, payer); err != nil {
		t.Fatal(err)
	}
	preFundEscrow(t, ctx, db, payer, 50)
	var balBefore uint64
	if err := db.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address=?`, payer).Scan(&balBefore); err != nil {
		t.Fatal(err)
	}

	apply := func(body FuzzEscrowOpenBody) (bool, string, error) {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		dbtx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer dbtx.Rollback()
		return svc.applyEconomyBlockTx(ctx, dbtx, 5, 1_700_000_000, BlockTx{Kind: BlockTxFuzzEscrowOpen, Body: raw})
	}

	applied, rej, err := apply(FuzzEscrowOpenBody{})
	if err != nil {
		t.Fatalf("incomplete open must be a soft reject, got %v", err)
	}
	if applied || rej != "malformed_body" {
		t.Fatalf("incomplete: applied=%v rej=%q, want false/malformed_body", applied, rej)
	}

	applied, rej, err = apply(FuzzEscrowOpenBody{
		CampaignID: "redirect", PayerAddress: attacker, DebitAddress: payer,
		DebitUnits: 1, BudgetUnits: 1, RunsPoolUnits: 1, BudgetRuns: 1, PerRunUnits: 1,
	})
	if err != nil {
		t.Fatalf("foreign debit must be a soft reject, got %v", err)
	}
	if applied || rej != "amount_mismatch" {
		t.Fatalf("foreign debit: applied=%v rej=%q, want false/amount_mismatch", applied, rej)
	}

	applied, rej, err = apply(FuzzEscrowOpenBody{
		CampaignID: "sup-short", DebitAddress: payer,
		DebitUnits: 1, BudgetUnits: 1, RunsPoolUnits: 1, BudgetRuns: 1, PerRunUnits: 1,
		FeeAsset: "SUP", FeeBurnUnits: 1, FeePlatformUnits: 1, FeeSUPUnits: 2,
	})
	if err != nil {
		t.Fatalf("unfunded SUP fee must be a soft reject, got %v", err)
	}
	if applied || rej != "insufficient_sup_fee" {
		t.Fatalf("unfunded SUP: applied=%v rej=%q, want false/insufficient_sup_fee", applied, rej)
	}

	var balAfter uint64
	if err := db.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address=?`, payer).Scan(&balAfter); err != nil {
		t.Fatal(err)
	}
	if balAfter != balBefore {
		t.Fatalf("rejected opens moved the payer balance %d -> %d", balBefore, balAfter)
	}
}
