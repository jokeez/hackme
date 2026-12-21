package chain

import (
	"context"
	"testing"

	"hackme/api/escrowreopenv2"
	"hackme/api/escrowv2"
)

func runEscrowReopenV2(t *testing.T, s *Service, height uint64, body escrowreopenv2.Body) escrowCloseV2Result {
	t.Helper()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	result, err := s.applyFuzzEscrowReopenV2Kernel(context.Background(), tx, height, 1_700_000_000+int64(height), body)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestEscrowReopenV2RelocksRunsWithoutMixingPrepaidAccounts(t *testing.T) {
	const tenant = "HMC-3333333333333333"
	svc, db, open := projectAcceptedSetup(t, "reopen-v2-prepaid", tenant, true)
	ctx := context.Background()
	if _, err := svc.projectEscrowAcceptedV2(ctx, open.OperationID); err != nil {
		t.Fatal(err)
	}
	closeBody := closeBodyLive(t, svc, open, "reopen-v2-close")
	if got := runEscrowCloseV2(t, svc, 6, closeBody); got.Outcome != "accepted" {
		t.Fatalf("close %+v", got)
	}
	if err := svc.projectEscrowCloseAcceptedV2(ctx); err != nil {
		t.Fatal(err)
	}
	var prepaidAfterClose uint64
	if err := db.QueryRow(`SELECT balance_units FROM orders_prepaid WHERE address=?`, tenant).Scan(&prepaidAfterClose); err != nil {
		t.Fatal(err)
	}
	devAfterClose := accountUnits(t, db, DevFeeAddress)
	need := closeBody.RunsRefundUnits
	reopen := escrowreopenv2.Body{
		OperationID: "reopen-v2-op", CampaignID: open.Open.CampaignID, DebitUnits: need,
		DebitAddress: open.Open.DebitAddress, PayerAddress: open.Open.PayerAddress,
	}
	if got := runEscrowReopenV2(t, svc, 7, reopen); got.Outcome != "accepted" {
		t.Fatalf("reopen %+v", got)
	}
	var prepaidAfterKernel uint64
	if err := db.QueryRow(`SELECT balance_units FROM orders_prepaid WHERE address=?`, tenant).Scan(&prepaidAfterKernel); err != nil || prepaidAfterKernel != prepaidAfterClose {
		t.Fatalf("kernel touched prepaid %d %v", prepaidAfterKernel, err)
	}
	if accountUnits(t, db, DevFeeAddress) != devAfterClose-need {
		t.Fatal("reopen did not debit the stored debit account")
	}
	var status string
	if err := db.QueryRow(`SELECT status FROM fuzz_campaign_escrow WHERE campaign_id=?`, open.Open.CampaignID).Scan(&status); err != nil || status != "open" {
		t.Fatalf("status %s %v", status, err)
	}
	if err := svc.projectEscrowReopenAcceptedV2(ctx); err != nil {
		t.Fatal(err)
	}
	var prepaidAfter uint64
	if err := db.QueryRow(`SELECT balance_units FROM orders_prepaid WHERE address=?`, tenant).Scan(&prepaidAfter); err != nil || prepaidAfter != prepaidAfterClose-need {
		t.Fatalf("prepaid relock %d want %d %v", prepaidAfter, prepaidAfterClose-need, err)
	}
	if err := svc.projectEscrowReopenAcceptedV2(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT balance_units FROM orders_prepaid WHERE address=?`, tenant).Scan(&prepaidAfter); err != nil || prepaidAfter != prepaidAfterClose-need {
		t.Fatalf("second projection debited again %d %v", prepaidAfter, err)
	}
	secondClose := closeBodyLive(t, svc, open, "reopen-v2-close-2")
	if secondClose.BountyRefundUnits != 0 {
		t.Fatalf("bounty reopened %d", secondClose.BountyRefundUnits)
	}
	if got := runEscrowCloseV2(t, svc, 8, secondClose); got.Outcome != "accepted" {
		t.Fatalf("second close %+v", got)
	}
}

func TestEscrowReopenV2KeepsLongDebitDistinct(t *testing.T) {
	short := "HMC-1111111111111111"
	long := "HMC-1111111111111111aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	svc, db := openChainDB(t, "reopen-v2-long.db", short)
	setAccountUnits(t, db, long, 20*UnitsPerHMC)
	open := escrowv2.Body{OperationID: "reopen-v2-long-open", Open: escrowV2TermsFromLegacy(reservationTestBody("reopen-v2-long", long))}
	if got := runEscrowV2Kernel(t, svc, 5, open); got.Outcome != "accepted" {
		t.Fatalf("open %+v", got)
	}
	closeBody := closeBodyLive(t, svc, open, "reopen-v2-long-close")
	if got := runEscrowCloseV2(t, svc, 6, closeBody); got.Outcome != "accepted" {
		t.Fatalf("close %+v", got)
	}
	before := accountUnits(t, db, long)
	shortBefore := accountUnits(t, db, short)
	reopen := escrowreopenv2.Body{
		OperationID: "reopen-v2-long-op", CampaignID: open.Open.CampaignID,
		DebitUnits: closeBody.RunsRefundUnits, DebitAddress: long, PayerAddress: "",
	}
	truncated := reopen
	truncated.OperationID = "reopen-v2-long-short"
	truncated.DebitAddress = short
	if got := runEscrowReopenV2(t, svc, 7, truncated); got.Outcome != "address_mismatch" {
		t.Fatalf("truncated %+v", got)
	}
	if got := runEscrowReopenV2(t, svc, 8, reopen); got.Outcome != "accepted" {
		t.Fatalf("reopen %+v", got)
	}
	if accountUnits(t, db, long) != before-closeBody.RunsRefundUnits {
		t.Fatal("long debit was not relocked")
	}
	if accountUnits(t, db, short) != shortBefore {
		t.Fatal("short account moved for a long debit")
	}
}

func TestEscrowReopenV2StaysUnknownUntilActivation(t *testing.T) {
	t.Setenv("HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT", "")
	ResetEscrowCloseV2ActivationHeightForTest()
	t.Cleanup(ResetEscrowCloseV2ActivationHeightForTest)
	if EscrowCloseV2ActiveForIndex(9) {
		t.Fatal("close activation must stay off")
	}
}
