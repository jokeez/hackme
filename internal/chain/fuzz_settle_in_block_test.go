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

func TestApplyFuzzSettleV1InvalidSeverityIsSoft(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "sev.db"))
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
	if _, err := svc.OpenFuzzEscrow(ctx, "sev", 10.0, 100); err != nil {
		t.Fatal(err)
	}
	var walletBefore uint64
	if err := db.QueryRowContext(ctx, `SELECT balance_units FROM wallet WHERE id=1`).Scan(&walletBefore); err != nil {
		t.Fatal(err)
	}
	dbtx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	applied, rej, err := svc.applyFuzzSettleV1(ctx, dbtx, 5, FuzzSettleBody{
		EventID: "evt-bad-sev", SettleKind: "bounty", CampaignID: "sev", MinerAddress: miner, Severity: "catastrophic",
	})
	_ = dbtx.Rollback()
	if err != nil {
		t.Fatalf("invalid severity must be a soft reject, got %v", err)
	}
	if applied || rej != "invalid_severity" {
		t.Fatalf("applied=%v rej=%q, want false/invalid_severity", applied, rej)
	}
	var status string
	if err := db.QueryRowContext(ctx, `SELECT status FROM fuzz_campaign_escrow WHERE campaign_id=?`, "sev").Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "open" {
		t.Fatalf("status=%s, want open", status)
	}

	// Dig high still pays the bounty slice. Severity does not scale this split.
	dbtx, err = db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	applied, rej, err = svc.applyFuzzSettleV1(ctx, dbtx, 5, FuzzSettleBody{
		EventID: "evt-dig-high", SettleKind: "bounty", CampaignID: "sev", MinerAddress: miner, Severity: "high",
	})
	if err != nil || !applied || rej != "" {
		_ = dbtx.Rollback()
		t.Fatalf("honest dig bounty: applied=%v rej=%q err=%v", applied, rej, err)
	}
	if err := dbtx.Commit(); err != nil {
		t.Fatal(err)
	}
	var minerBal uint64
	if err := db.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address=?`, miner).Scan(&minerBal); err != nil {
		t.Fatal(err)
	}
	if minerBal == 0 {
		t.Fatal("honest dig bounty paid nothing")
	}
}

func TestApplyFuzzSettleV1HuntMediumIsSoftAndCriticalPays(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "hunt-sev.db"))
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
	preFundEscrow(t, ctx, db, payer, 40)
	if _, err := svc.OpenHuntEscrow(ctx, "hunt-sev", 20.0, 1000); err != nil {
		t.Fatal(err)
	}
	dbtx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	applied, rej, err := svc.applyFuzzSettleV1(ctx, dbtx, 5, FuzzSettleBody{
		EventID: "evt-med", SettleKind: "finding", CampaignID: "hunt-sev", MinerAddress: miner, Severity: "medium",
	})
	_ = dbtx.Rollback()
	if err != nil {
		t.Fatalf("hunt medium must be a soft reject, got %v", err)
	}
	if applied || rej != "invalid_severity" {
		t.Fatalf("applied=%v rej=%q, want false/invalid_severity", applied, rej)
	}
	var minerBal uint64
	_ = db.QueryRowContext(ctx, `SELECT COALESCE(balance_units,0) FROM accounts WHERE address=?`, miner).Scan(&minerBal)
	if minerBal != 0 {
		t.Fatalf("hunt medium credited %d", minerBal)
	}

	dbtx, err = db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	applied, rej, err = svc.applyFuzzSettleV1(ctx, dbtx, 5, FuzzSettleBody{
		EventID: "evt-crit", SettleKind: "bounty", CampaignID: "hunt-sev", MinerAddress: miner, Severity: "critical",
	})
	if err != nil || !applied || rej != "" {
		_ = dbtx.Rollback()
		t.Fatalf("honest hunt critical: applied=%v rej=%q err=%v", applied, rej, err)
	}
	if err := dbtx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address=?`, miner).Scan(&minerBal); err != nil {
		t.Fatal(err)
	}
	if minerBal == 0 {
		t.Fatal("honest hunt critical paid nothing")
	}
	var status string
	if err := db.QueryRowContext(ctx, `SELECT status FROM fuzz_campaign_escrow WHERE campaign_id=?`, "hunt-sev").Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "bounty_paid" {
		t.Fatalf("status=%s, want bounty_paid", status)
	}
}

func TestApplyFuzzSettleFinalizeRefundsStoredPayer(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "fin.db"))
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
	if _, err := svc.OpenFuzzEscrow(ctx, "fin", 10.0, 100); err != nil {
		t.Fatal(err)
	}
	var before uint64
	if err := db.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address=?`, payer).Scan(&before); err != nil {
		t.Fatal(err)
	}
	dbtx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	applied, rej, err := svc.applyFuzzSettleV1(ctx, dbtx, 5, FuzzSettleBody{
		EventID: "evt-fin", SettleKind: "finalize", CampaignID: "fin", MinerAddress: stranger,
	})
	if err != nil || !applied || rej != "" {
		_ = dbtx.Rollback()
		t.Fatalf("finalize: applied=%v rej=%q err=%v", applied, rej, err)
	}
	if err := dbtx.Commit(); err != nil {
		t.Fatal(err)
	}
	var after uint64
	if err := db.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address=?`, payer).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after <= before {
		t.Fatalf("stored payer was not refunded: before=%d after=%d", before, after)
	}
	var strangerBal uint64
	_ = db.QueryRowContext(ctx, `SELECT COALESCE(balance_units,0) FROM accounts WHERE address=?`, stranger).Scan(&strangerBal)
	if strangerBal != 0 {
		t.Fatalf("finalize miner_address was credited %d", strangerBal)
	}
}
