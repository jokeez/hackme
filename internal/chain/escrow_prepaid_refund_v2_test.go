package chain

import (
	"context"
	"errors"
	"testing"

	"hackme/api/escrowreopenv2"
)

func activateCloseV2ForPrepaidTest(t *testing.T) {
	t.Helper()
	activateEconomyForTest(t)
	t.Setenv("HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT", "1")
	ResetEscrowCloseV2ActivationHeightForTest()
	t.Cleanup(ResetEscrowCloseV2ActivationHeightForTest)
}

func prepaidUnits(t *testing.T, svc *Service, owner string) uint64 {
	t.Helper()
	units, err := svc.GetOrdersPrepaidUnits(context.Background(), owner)
	if err != nil {
		t.Fatal(err)
	}
	return units
}

func prepaidAvailableUnits(t *testing.T, svc *Service, owner string) uint64 {
	t.Helper()
	hmc, err := svc.GetOrdersPrepaidAvailableHMC(context.Background(), owner)
	if err != nil {
		t.Fatal(err)
	}
	return HMCToUnits(hmc)
}

func TestEscrowCloseV2RefundStaysSpendable(t *testing.T) {
	activateCloseV2ForPrepaidTest(t)
	const tenant = "HMC-3333333333333333"
	svc, db, open := projectAcceptedSetup(t, "close-v2-spendable", tenant, true)
	ctx := context.Background()
	if _, err := svc.projectEscrowAcceptedV2(ctx, open.OperationID); err != nil {
		t.Fatal(err)
	}
	closeBody := closeBodyLive(t, svc, open, "close-v2-spendable-close")
	if closeBody.RunsRefundUnits == 0 || closeBody.BountyRefundUnits == 0 {
		t.Fatalf("fixture refund runs=%d bounty=%d", closeBody.RunsRefundUnits, closeBody.BountyRefundUnits)
	}
	if got := runEscrowCloseV2(t, svc, 6, closeBody); got.Outcome != "accepted" {
		t.Fatalf("close %+v", got)
	}
	if err := svc.projectEscrowCloseAcceptedV2(ctx); err != nil {
		t.Fatal(err)
	}
	balance := prepaidUnits(t, svc, tenant)
	if balance == 0 {
		t.Fatal("close did not restore prepaid")
	}
	if got := prepaidAvailableUnits(t, svc, tenant); got != balance {
		t.Fatalf("available %d want full balance %d", got, balance)
	}
	var holds int
	if err := db.QueryRow(`SELECT COUNT(*) FROM local_fuzz_escrow_reservations WHERE campaign_id=? AND resource_kind='prepaid'`, open.Open.CampaignID).Scan(&holds); err != nil || holds != 0 {
		t.Fatalf("close left prepaid hold %d %v", holds, err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.debitOrdersPrepaidAvailableTx(ctx, tx, tenant, balance); err != nil {
		_ = tx.Rollback()
		t.Fatalf("refunded prepaid stayed unspendable: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
}

func TestEscrowCloseV2ReleasesLegacyPrepaidHold(t *testing.T) {
	activateCloseV2ForPrepaidTest(t)
	const tenant = "HMC-3333333333333333"
	svc, db, open := projectAcceptedSetup(t, "close-v2-legacy-hold", tenant, true)
	ctx := context.Background()
	if _, err := svc.projectEscrowAcceptedV2(ctx, open.OperationID); err != nil {
		t.Fatal(err)
	}
	closeBody := closeBodyLive(t, svc, open, "close-v2-legacy-hold-close")
	if got := runEscrowCloseV2(t, svc, 6, closeBody); got.Outcome != "accepted" {
		t.Fatalf("close %+v", got)
	}
	if err := svc.projectEscrowCloseAcceptedV2(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO local_fuzz_escrow_reservations(campaign_id,resource_kind,address,units) VALUES(?,?,?,?)`,
		open.Open.CampaignID, "prepaid", tenant, closeBody.RunsRefundUnits); err != nil {
		t.Fatal(err)
	}
	if prepaidAvailableUnits(t, svc, tenant) >= prepaidUnits(t, svc, tenant) {
		t.Fatal("legacy hold did not reduce available prepaid")
	}
	if err := svc.releaseClosedPrepaidHolds(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := prepaidAvailableUnits(t, svc, tenant), prepaidUnits(t, svc, tenant); got != want {
		t.Fatalf("legacy hold still reserved: available %d balance %d", got, want)
	}
}

func TestEscrowReopenV2QueueUsesAvailablePrepaid(t *testing.T) {
	activateCloseV2ForPrepaidTest(t)
	const tenant = "HMC-3333333333333333"
	svc, db, open := projectAcceptedSetup(t, "reopen-v2-available", tenant, true)
	ctx := context.Background()
	if _, err := svc.projectEscrowAcceptedV2(ctx, open.OperationID); err != nil {
		t.Fatal(err)
	}
	closeBody := closeBodyLive(t, svc, open, "reopen-v2-available-close")
	if got := runEscrowCloseV2(t, svc, 6, closeBody); got.Outcome != "accepted" {
		t.Fatalf("close %+v", got)
	}
	if err := svc.projectEscrowCloseAcceptedV2(ctx); err != nil {
		t.Fatal(err)
	}
	balance := prepaidUnits(t, svc, tenant)
	if _, err := db.Exec(`INSERT INTO local_fuzz_escrow_intents(campaign_id,body_hash,body_json,state) VALUES('other-hold','hash','{}','pending')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO local_fuzz_escrow_reservations(campaign_id,resource_kind,address,units) VALUES('other-hold','prepaid',?,?)`, tenant, balance); err != nil {
		t.Fatal(err)
	}
	if prepaidAvailableUnits(t, svc, tenant) != 0 {
		t.Fatal("other campaign hold did not consume available prepaid")
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	err = svc.queueFuzzEscrowReopenTx(ctx, tx, open.Open.CampaignID, closeBody.RunsRefundUnits)
	_ = tx.Rollback()
	if !errors.Is(err, ErrFuzzInsufficientBalance) {
		t.Fatalf("queued reopen with no available prepaid: %v", err)
	}
	var v1, v2 int
	if err := db.QueryRow(`SELECT COUNT(*) FROM economy_pool WHERE kind=?`, BlockTxFuzzEscrowReopen).Scan(&v1); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM economy_pool WHERE kind=?`, escrowReopenV2Kind).Scan(&v2); err != nil {
		t.Fatal(err)
	}
	if v1 != 0 || v2 != 0 {
		t.Fatalf("underfunded reopen queued v1=%d v2=%d", v1, v2)
	}
}

func TestEscrowReopenV2UnderfundedDoesNotQueueV1(t *testing.T) {
	activateCloseV2ForPrepaidTest(t)
	const tenant = "HMC-3333333333333333"
	svc, db, open := projectAcceptedSetup(t, "reopen-v2-underfunded", tenant, true)
	ctx := context.Background()
	if _, err := svc.projectEscrowAcceptedV2(ctx, open.OperationID); err != nil {
		t.Fatal(err)
	}
	closeBody := closeBodyLive(t, svc, open, "reopen-v2-underfunded-close")
	if got := runEscrowCloseV2(t, svc, 6, closeBody); got.Outcome != "accepted" {
		t.Fatalf("close %+v", got)
	}
	if err := svc.projectEscrowCloseAcceptedV2(ctx); err != nil {
		t.Fatal(err)
	}
	if closeBody.RunsRefundUnits == 0 {
		t.Fatal("fixture has no runs refund")
	}
	if _, err := db.Exec(`UPDATE orders_prepaid SET balance_units=? WHERE address=?`, closeBody.RunsRefundUnits-1, tenant); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	err = svc.queueFuzzEscrowReopenTx(ctx, tx, open.Open.CampaignID, closeBody.RunsRefundUnits)
	_ = tx.Rollback()
	if !errors.Is(err, ErrFuzzInsufficientBalance) {
		t.Fatalf("underfunded reopen: %v", err)
	}
	var v1 int
	if err := db.QueryRow(`SELECT COUNT(*) FROM economy_pool WHERE kind=?`, BlockTxFuzzEscrowReopen).Scan(&v1); err != nil || v1 != 0 {
		t.Fatalf("underfunded v2 reopen queued v1=%d %v", v1, err)
	}
}

func TestEscrowCloseV2ProjectionCreditsWhenPendingReopenBodyIsUnreadable(t *testing.T) {
	activateCloseV2ForPrepaidTest(t)
	const tenant = "HMC-3333333333333333"
	svc, db, open := projectAcceptedSetup(t, "close-v2-bad-pending", tenant, true)
	ctx := context.Background()
	if _, err := svc.projectEscrowAcceptedV2(ctx, open.OperationID); err != nil {
		t.Fatal(err)
	}
	closeBody := closeBodyLive(t, svc, open, "close-v2-bad-pending-close")
	before := prepaidUnits(t, svc, tenant)
	if got := runEscrowCloseV2(t, svc, 6, closeBody); got.Outcome != "accepted" {
		t.Fatalf("close %+v", got)
	}
	if _, err := db.Exec(`INSERT INTO economy_pool(tx_hash,kind,body_json,from_address,received_at,status,reject_code) VALUES('bad-reopen',?,'{','',1,'pending','')`, escrowReopenV2Kind); err != nil {
		t.Fatal(err)
	}
	if err := svc.projectEscrowCloseAcceptedV2(ctx); err != nil {
		t.Fatal(err)
	}
	if got := prepaidUnits(t, svc, tenant); got != before+closeBody.RefundUnits {
		t.Fatalf("refund blocked by unreadable pending reopen: %d want %d", got, before+closeBody.RefundUnits)
	}
}

func TestEscrowCloseV2ProjectionKeepsQueuedReopenHold(t *testing.T) {
	activateCloseV2ForPrepaidTest(t)
	const tenant = "HMC-3333333333333333"
	svc, db, open := projectAcceptedSetup(t, "close-v2-keep-hold", tenant, true)
	ctx := context.Background()
	if _, err := svc.projectEscrowAcceptedV2(ctx, open.OperationID); err != nil {
		t.Fatal(err)
	}
	closeBody := closeBodyLive(t, svc, open, "close-v2-keep-hold-close")
	if got := runEscrowCloseV2(t, svc, 6, closeBody); got.Outcome != "accepted" {
		t.Fatalf("close %+v", got)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.queueFuzzEscrowReopenTx(ctx, tx, open.Open.CampaignID, closeBody.RunsRefundUnits); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := svc.projectEscrowCloseAcceptedV2(ctx); err != nil {
		t.Fatal(err)
	}
	var holds int
	if err := db.QueryRow(`SELECT COUNT(*) FROM local_fuzz_escrow_reservations WHERE campaign_id=? AND resource_kind='prepaid'`, open.Open.CampaignID).Scan(&holds); err != nil || holds != 1 {
		t.Fatalf("close projection dropped queued reopen hold %d %v", holds, err)
	}
	balance := prepaidUnits(t, svc, tenant)
	if got := prepaidAvailableUnits(t, svc, tenant); got != balance-closeBody.RunsRefundUnits {
		t.Fatalf("available %d want %d", got, balance-closeBody.RunsRefundUnits)
	}
}

func TestEscrowReopenV2QueueHoldsOnlyWhilePending(t *testing.T) {
	activateCloseV2ForPrepaidTest(t)
	const tenant = "HMC-3333333333333333"
	svc, db, open := projectAcceptedSetup(t, "reopen-v2-hold", tenant, true)
	ctx := context.Background()
	if _, err := svc.projectEscrowAcceptedV2(ctx, open.OperationID); err != nil {
		t.Fatal(err)
	}
	closeBody := closeBodyLive(t, svc, open, "reopen-v2-hold-close")
	if got := runEscrowCloseV2(t, svc, 6, closeBody); got.Outcome != "accepted" {
		t.Fatalf("close %+v", got)
	}
	if err := svc.projectEscrowCloseAcceptedV2(ctx); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.queueFuzzEscrowReopenTx(ctx, tx, open.Open.CampaignID, closeBody.RunsRefundUnits); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var kind string
	if err := db.QueryRow(`SELECT kind FROM economy_pool WHERE status='pending'`).Scan(&kind); err != nil || kind != escrowReopenV2Kind {
		t.Fatalf("queued %s %v", kind, err)
	}
	balance := prepaidUnits(t, svc, tenant)
	if got := prepaidAvailableUnits(t, svc, tenant); got != balance-closeBody.RunsRefundUnits {
		t.Fatalf("pending reopen available %d want %d", got, balance-closeBody.RunsRefundUnits)
	}
	if err := svc.releaseClosedPrepaidHolds(ctx); err != nil {
		t.Fatal(err)
	}
	var holds int
	if err := db.QueryRow(`SELECT COUNT(*) FROM local_fuzz_escrow_reservations WHERE campaign_id=? AND resource_kind='prepaid'`, open.Open.CampaignID).Scan(&holds); err != nil || holds != 1 {
		t.Fatalf("pending reopen lost hold %d %v", holds, err)
	}
}

func TestEscrowReopenV2ProjectionDoesNotSpendOtherHolds(t *testing.T) {
	activateCloseV2ForPrepaidTest(t)
	const tenant = "HMC-3333333333333333"
	svc, db, open := projectAcceptedSetup(t, "reopen-v2-other-hold", tenant, true)
	ctx := context.Background()
	if _, err := svc.projectEscrowAcceptedV2(ctx, open.OperationID); err != nil {
		t.Fatal(err)
	}
	closeBody := closeBodyLive(t, svc, open, "reopen-v2-other-hold-close")
	if got := runEscrowCloseV2(t, svc, 6, closeBody); got.Outcome != "accepted" {
		t.Fatalf("close %+v", got)
	}
	if err := svc.projectEscrowCloseAcceptedV2(ctx); err != nil {
		t.Fatal(err)
	}
	balance := prepaidUnits(t, svc, tenant)
	if _, err := db.Exec(`INSERT INTO local_fuzz_escrow_intents(campaign_id,body_hash,body_json,state) VALUES('other-proj','hash','{}','pending')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO local_fuzz_escrow_reservations(campaign_id,resource_kind,address,units) VALUES('other-proj','prepaid',?,?)`, tenant, balance); err != nil {
		t.Fatal(err)
	}
	reopen := escrowreopenv2.Body{
		OperationID: "reopen-v2-other-hold-op", CampaignID: open.Open.CampaignID, DebitUnits: closeBody.RunsRefundUnits,
		DebitAddress: open.Open.DebitAddress, PayerAddress: open.Open.PayerAddress,
	}
	if got := runEscrowReopenV2(t, svc, 7, reopen); got.Outcome != "accepted" {
		t.Fatalf("reopen %+v", got)
	}
	if err := svc.projectEscrowReopenAcceptedV2(ctx); err == nil {
		t.Fatal("reopen projection spent prepaid held by another campaign")
	}
	if got := prepaidUnits(t, svc, tenant); got != balance {
		t.Fatalf("prepaid moved %d want %d", got, balance)
	}
}

func TestOrdersEscrowLockedUnitsIgnoresRefundedBountyAfterReopen(t *testing.T) {
	activateCloseV2ForPrepaidTest(t)
	const tenant = "HMC-3333333333333333"
	svc, db, open := projectAcceptedSetup(t, "locked-refunded-bounty", tenant, true)
	ctx := context.Background()
	if _, err := svc.projectEscrowAcceptedV2(ctx, open.OperationID); err != nil {
		t.Fatal(err)
	}
	closeBody := closeBodyLive(t, svc, open, "locked-refunded-bounty-close")
	if got := runEscrowCloseV2(t, svc, 6, closeBody); got.Outcome != "accepted" {
		t.Fatalf("close %+v", got)
	}
	lockedClosed, err := svc.OrdersEscrowLockedUnits(ctx)
	if err != nil {
		t.Fatal(err)
	}
	reopen := escrowreopenv2.Body{
		OperationID: "locked-refunded-bounty-reopen", CampaignID: open.Open.CampaignID, DebitUnits: closeBody.RunsRefundUnits,
		DebitAddress: open.Open.DebitAddress, PayerAddress: open.Open.PayerAddress,
	}
	if got := runEscrowReopenV2(t, svc, 7, reopen); got.Outcome != "accepted" {
		t.Fatalf("reopen %+v", got)
	}
	var refunded, runsLeft uint64
	if err := db.QueryRow(`SELECT refunded_bounty_units, runs_pool_units-runs_paid_units FROM fuzz_campaign_escrow WHERE campaign_id=?`, open.Open.CampaignID).Scan(&refunded, &runsLeft); err != nil {
		t.Fatal(err)
	}
	if refunded == 0 || runsLeft != closeBody.RunsRefundUnits {
		t.Fatalf("reopen ledger refunded=%d runs=%d", refunded, runsLeft)
	}
	locked, err := svc.OrdersEscrowLockedUnits(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if locked != lockedClosed+runsLeft {
		t.Fatalf("locked %d want reopened runs %d (closed locked %d, refunded bounty %d)", locked, lockedClosed+runsLeft, lockedClosed, refunded)
	}
}
