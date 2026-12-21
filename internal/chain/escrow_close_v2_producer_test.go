package chain

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"hackme/api/escrowclosev2"
	"hackme/api/escrowsettlev2"
	"hackme/api/escrowv2"
)

func TestEscrowCloseV2ProducerStaysV1WhenHeightUnset(t *testing.T) {
	t.Setenv("HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT", "")
	ResetEscrowCloseV2ActivationHeightForTest()
	t.Cleanup(ResetEscrowCloseV2ActivationHeightForTest)
	activateEconomyForTest(t)

	const owner = "HMC-1111111111111111"
	svc, open := openEscrowV2ForCloseTest(t, "close-v2-prod-off.db", owner, "prod-off-camp")
	eventID := FuzzSettleEventID(open.Open.CampaignID, 7)
	disp, err := svc.QueueFuzzSettleForBlock(context.Background(), eventID, "run", open.Open.CampaignID, "HMC-2222222222222222", "")
	if err != nil || !disp.Pending {
		t.Fatalf("queue %+v %v", disp, err)
	}
	var kind string
	if err := svc.db.QueryRow(`SELECT kind FROM economy_pool WHERE status='pending'`).Scan(&kind); err != nil || kind != BlockTxFuzzSettle {
		t.Fatalf("unset height queued %s %v", kind, err)
	}
	if _, err := svc.CancelFuzzEscrow(context.Background(), open.Open.CampaignID); err != nil {
		t.Fatal(err)
	}
	var closeKind string
	if err := svc.db.QueryRow(`SELECT kind FROM economy_pool WHERE kind IN (?, ?)`, BlockTxFuzzEscrowClose, escrowCloseV2Kind).Scan(&closeKind); err != nil || closeKind != BlockTxFuzzEscrowClose {
		t.Fatalf("unset height close %s %v", closeKind, err)
	}
}

func TestEscrowCloseV2ProducerQueuesV2OnlyForReceiptedCampaign(t *testing.T) {
	activateEconomyForTest(t)
	t.Setenv("HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT", "1")
	ResetEscrowCloseV2ActivationHeightForTest()
	t.Cleanup(ResetEscrowCloseV2ActivationHeightForTest)

	short := "HMC-1111111111111111"
	long := "HMC-1111111111111111aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	svc, db := openChainDB(t, "close-v2-prod-on.db", short)
	setAccountUnits(t, db, long, 20*UnitsPerHMC)
	open := escrowv2.Body{OperationID: "prod-on-open", Open: escrowV2TermsFromLegacy(reservationTestBody("prod-on-camp", long))}
	if got := runEscrowV2Kernel(t, svc, 5, open); got.Outcome != "accepted" {
		t.Fatalf("open %+v", got)
	}
	eventID := FuzzSettleEventID(open.Open.CampaignID, 3)
	disp, err := svc.QueueFuzzSettleForBlock(context.Background(), eventID, "run", open.Open.CampaignID, "HMC-2222222222222222", "")
	if err != nil || !disp.Pending {
		t.Fatalf("settle %+v %v", disp, err)
	}
	var settleKind, settleJSON string
	if err := svc.db.QueryRow(`SELECT kind, body_json FROM economy_pool WHERE kind=?`, escrowSettleV2Kind).Scan(&settleKind, &settleJSON); err != nil {
		t.Fatal(err)
	}
	settle, err := escrowsettlev2.DecodeCanonical([]byte(settleJSON))
	if err != nil || settle.EventID != eventID || settle.MinerAddress != "HMC-2222222222222222" {
		t.Fatalf("settle body %+v %v", settle, err)
	}

	legacy := reservationTestBody("prod-legacy-camp", short)
	if _, err := db.Exec(`INSERT INTO fuzz_campaign_escrow
 (campaign_id,budget_units,runs_pool_units,bounty_pool_units,runs_paid_units,bounty_paid_units,runs_done,budget_runs,per_run_units,finding_winner,status,created_at,escrow_split,fee_asset,payer_address,debit_address)
 VALUES(?,?,?,?,0,0,0,?,?,'','open',1,?,'','',?)`,
		legacy.CampaignID, legacy.BudgetUnits, legacy.RunsPoolUnits, legacy.BountyPoolUnits, legacy.BudgetRuns, legacy.PerRunUnits, legacy.EscrowSplit, short); err != nil {
		t.Fatal(err)
	}
	legacyDisp, err := svc.QueueFuzzSettleForBlock(context.Background(), FuzzSettleEventID(legacy.CampaignID, 1), "run", legacy.CampaignID, "HMC-2222222222222222", "")
	if err != nil || !legacyDisp.Pending {
		t.Fatalf("legacy %+v %v", legacyDisp, err)
	}
	var legacyKind string
	if err := svc.db.QueryRow(`SELECT kind FROM economy_pool WHERE kind=? AND json_extract(body_json,'$.campaign_id')=?`, BlockTxFuzzSettle, legacy.CampaignID).Scan(&legacyKind); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.CancelFuzzEscrow(context.Background(), open.Open.CampaignID); err != nil {
		t.Fatal(err)
	}
	var closeJSON string
	if err := svc.db.QueryRow(`SELECT body_json FROM economy_pool WHERE kind=?`, escrowCloseV2Kind).Scan(&closeJSON); err != nil {
		t.Fatal(err)
	}
	closeBody, err := escrowclosev2.DecodeCanonical([]byte(closeJSON))
	if err != nil || closeBody.DebitAddress != long {
		t.Fatalf("close debit %s %v", closeBody.DebitAddress, err)
	}
	queued, err := svc.FuzzEscrowCloseQueued(context.Background(), open.Open.CampaignID)
	if err != nil || !queued {
		t.Fatalf("queued close %v %v", queued, err)
	}

	tier, err := svc.economyTier(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, bt := range tier {
		if bt.Kind == escrowCloseV2Kind {
			t.Fatal("close must wait while a settle for the same campaign is pending")
		}
	}

	if got := runEscrowSettleV2(t, svc, 6, settle); got.Outcome != "accepted" {
		t.Fatalf("apply settle %+v", got)
	}
	applied, err := svc.HasFuzzSettleApplied(context.Background(), eventID)
	if err != nil || !applied {
		t.Fatalf("v2 receipt not visible as applied %v %v", applied, err)
	}
	if _, err := db.Exec(`DELETE FROM economy_pool WHERE kind=?`, escrowSettleV2Kind); err != nil {
		t.Fatal(err)
	}
	tier, err = svc.economyTier(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var refreshed escrowclosev2.Body
	found := false
	for _, bt := range tier {
		if bt.Kind != escrowCloseV2Kind {
			continue
		}
		refreshed, err = escrowclosev2.DecodeCanonical(bt.Body)
		if err != nil {
			t.Fatal(err)
		}
		found = true
	}
	if !found {
		t.Fatal("refreshed close missing")
	}
	if refreshed.RunsRefundUnits != closeBody.RunsRefundUnits-settle.PayUnits {
		t.Fatalf("close refund %d want remainder after settle", refreshed.RunsRefundUnits)
	}
	if refreshed.DebitAddress != long {
		t.Fatal("refresh truncated the long debit")
	}
}

func TestEscrowCloseV2RestoresTenantPrepaidWithoutMixingAccounts(t *testing.T) {
	const tenant = "HMC-3333333333333333"
	svc, db, open := projectAcceptedSetup(t, "close-v2-prepaid", tenant, true)
	ctx := context.Background()
	if _, err := svc.projectEscrowAcceptedV2(ctx, open.OperationID); err != nil {
		t.Fatal(err)
	}
	var prepaidBefore uint64
	if err := db.QueryRow(`SELECT balance_units FROM orders_prepaid WHERE address=?`, tenant).Scan(&prepaidBefore); err != nil {
		t.Fatal(err)
	}
	closeBody := closeBodyLive(t, svc, open, "close-v2-prepaid-close")
	devBefore := accountUnits(t, db, DevFeeAddress)
	if got := runEscrowCloseV2(t, svc, 6, closeBody); got.Outcome != "accepted" {
		t.Fatalf("close %+v", got)
	}
	var prepaidAfterKernel uint64
	if err := db.QueryRow(`SELECT balance_units FROM orders_prepaid WHERE address=?`, tenant).Scan(&prepaidAfterKernel); err != nil || prepaidAfterKernel != prepaidBefore {
		t.Fatalf("kernel touched prepaid %d %v", prepaidAfterKernel, err)
	}
	if accountUnits(t, db, DevFeeAddress) != devBefore+closeBody.RefundUnits {
		t.Fatal("close kernel did not credit the stored debit account")
	}
	if err := svc.projectEscrowCloseAcceptedV2(ctx); err != nil {
		t.Fatal(err)
	}
	var prepaidAfter uint64
	if err := db.QueryRow(`SELECT balance_units FROM orders_prepaid WHERE address=?`, tenant).Scan(&prepaidAfter); err != nil || prepaidAfter != prepaidBefore+closeBody.RefundUnits {
		t.Fatalf("prepaid restore %d want %d %v", prepaidAfter, prepaidBefore+closeBody.RefundUnits, err)
	}
	var longRows int
	if err := db.QueryRow(`SELECT COUNT(*) FROM orders_prepaid WHERE address=?`, tenant+"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa").Scan(&longRows); err != nil || longRows != 0 {
		t.Fatalf("long prepaid row %d %v", longRows, err)
	}
	var debitPrepaid int
	if err := db.QueryRow(`SELECT COUNT(*) FROM orders_prepaid WHERE address=?`, DevFeeAddress).Scan(&debitPrepaid); err != nil || debitPrepaid != 0 {
		t.Fatalf("debit account gained a prepaid row %d %v", debitPrepaid, err)
	}
	if err := svc.projectEscrowCloseAcceptedV2(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT balance_units FROM orders_prepaid WHERE address=?`, tenant).Scan(&prepaidAfter); err != nil || prepaidAfter != prepaidBefore+closeBody.RefundUnits {
		t.Fatalf("second projection credited again %d %v", prepaidAfter, err)
	}
}

func TestEscrowCloseV2DoesNotInventPrepaidWithoutLocalClaim(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, open := openEscrowV2ForCloseTest(t, "close-v2-no-claim.db", owner, "close-v2-no-claim")
	closeBody := closeBodyLive(t, svc, open, "close-v2-no-claim-close")
	if got := runEscrowCloseV2(t, svc, 6, closeBody); got.Outcome != "accepted" {
		t.Fatalf("close %+v", got)
	}
	if err := svc.projectEscrowCloseAcceptedV2(context.Background()); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := svc.db.QueryRow(`SELECT COUNT(*) FROM orders_prepaid`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("invented prepaid rows %d %v", n, err)
	}
}

func TestEscrowSettleV1AndV2ShareOneEvent(t *testing.T) {
	const owner = "HMC-1111111111111111"
	const miner = "HMC-2222222222222222"
	svc, open := openEscrowV2ForCloseTest(t, "settle-shared-event.db", owner, "settle-shared-camp")
	tx, err := svc.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	row, code, err := svc.loadEscrowV2Ledger(context.Background(), tx, open.Open.CampaignID)
	tx.Rollback()
	if err != nil || code != "" {
		t.Fatalf("ledger %s %v", code, err)
	}
	eventID := FuzzSettleEventID(open.Open.CampaignID, 4)
	settle := escrowsettlev2.Body{
		OperationID: "settle-shared-v2", EventID: eventID, SettleKind: "run",
		CampaignID: open.Open.CampaignID, MinerAddress: miner, PayUnits: row.perRunUnits,
	}
	if got := runEscrowSettleV2(t, svc, 6, settle); got.Outcome != "accepted" {
		t.Fatalf("v2 %+v", got)
	}
	paid := accountUnits(t, svc.db, miner)
	dbtx, err := svc.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	applied, reject, err := svc.applyFuzzSettleV1(context.Background(), dbtx, 7, FuzzSettleBody{
		EventID: eventID, SettleKind: "run", CampaignID: open.Open.CampaignID, MinerAddress: miner,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := dbtx.Commit(); err != nil {
		t.Fatal(err)
	}
	if applied || reject != "idempotent_replay" || accountUnits(t, svc.db, miner) != paid {
		t.Fatalf("v1 after v2 applied=%v reject=%s miner=%d", applied, reject, accountUnits(t, svc.db, miner))
	}

	svc2, open2 := openEscrowV2ForCloseTest(t, "settle-shared-event-rev.db", owner, "settle-shared-rev")
	event2 := FuzzSettleEventID(open2.Open.CampaignID, 5)
	dbtx, err = svc2.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	applied, reject, err = svc2.applyFuzzSettleV1(context.Background(), dbtx, 6, FuzzSettleBody{
		EventID: event2, SettleKind: "run", CampaignID: open2.Open.CampaignID, MinerAddress: miner,
	})
	if err != nil || !applied || reject != "" {
		t.Fatalf("v1 first applied=%v reject=%s err=%v", applied, reject, err)
	}
	if err := dbtx.Commit(); err != nil {
		t.Fatal(err)
	}
	paid = accountUnits(t, svc2.db, miner)
	tx, err = svc2.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	row, code, err = svc2.loadEscrowV2Ledger(context.Background(), tx, open2.Open.CampaignID)
	tx.Rollback()
	if err != nil || code != "" {
		t.Fatalf("ledger %s %v", code, err)
	}
	again := escrowsettlev2.Body{
		OperationID: "settle-shared-v2-rev", EventID: event2, SettleKind: "run",
		CampaignID: open2.Open.CampaignID, MinerAddress: miner, PayUnits: row.perRunUnits,
	}
	if got := runEscrowSettleV2(t, svc2, 7, again); got.Outcome != "event_conflict" || accountUnits(t, svc2.db, miner) != paid {
		t.Fatalf("v2 after v1 %+v miner=%d", got, accountUnits(t, svc2.db, miner))
	}
}

func TestEscrowSettleV2RequotesAmountMismatch(t *testing.T) {
	activateEconomyForTest(t)
	t.Setenv("HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT", "1")
	ResetEscrowCloseV2ActivationHeightForTest()
	t.Cleanup(ResetEscrowCloseV2ActivationHeightForTest)

	const owner = "HMC-1111111111111111"
	const miner = "HMC-2222222222222222"
	svc, open := openEscrowV2ForCloseTest(t, "settle-v2-requote.db", owner, "settle-requote-camp")
	tx, err := svc.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	row, code, err := svc.loadEscrowV2Ledger(context.Background(), tx, open.Open.CampaignID)
	tx.Rollback()
	if err != nil || code != "" {
		t.Fatalf("ledger %s %v", code, err)
	}
	remain := row.perRunUnits + row.perRunUnits/2
	if _, err := svc.db.Exec(`UPDATE fuzz_campaign_escrow SET runs_pool_units=?, budget_runs=2 WHERE campaign_id=?`, remain, open.Open.CampaignID); err != nil {
		t.Fatal(err)
	}
	firstID := FuzzSettleEventID(open.Open.CampaignID, 1)
	secondID := FuzzSettleEventID(open.Open.CampaignID, 2)
	if disp, err := svc.QueueFuzzSettleForBlock(context.Background(), firstID, "run", open.Open.CampaignID, miner, ""); err != nil || !disp.Pending {
		t.Fatalf("first %+v %v", disp, err)
	}
	if disp, err := svc.QueueFuzzSettleForBlock(context.Background(), secondID, "run", open.Open.CampaignID, miner, ""); err != nil || !disp.Pending {
		t.Fatalf("second %+v %v", disp, err)
	}
	var firstJSON, secondJSON string
	if err := svc.db.QueryRow(`SELECT body_json FROM economy_pool WHERE kind=? AND json_extract(body_json,'$.event_id')=?`, escrowSettleV2Kind, firstID).Scan(&firstJSON); err != nil {
		t.Fatal(err)
	}
	if err := svc.db.QueryRow(`SELECT body_json FROM economy_pool WHERE kind=? AND json_extract(body_json,'$.event_id')=?`, escrowSettleV2Kind, secondID).Scan(&secondJSON); err != nil {
		t.Fatal(err)
	}
	first, err := escrowsettlev2.DecodeCanonical([]byte(firstJSON))
	if err != nil {
		t.Fatal(err)
	}
	second, err := escrowsettlev2.DecodeCanonical([]byte(secondJSON))
	if err != nil {
		t.Fatal(err)
	}
	if got := runEscrowSettleV2(t, svc, 6, first); got.Outcome != "accepted" {
		t.Fatalf("first apply %+v", got)
	}
	if got := runEscrowSettleV2(t, svc, 7, second); got.Outcome != "amount_mismatch" {
		t.Fatalf("stale second %+v", got)
	}
	if _, err := svc.db.Exec(`UPDATE economy_pool SET status='rejected', reject_code='amount_mismatch' WHERE kind=? AND json_extract(body_json,'$.event_id')=?`, escrowSettleV2Kind, secondID); err != nil {
		t.Fatal(err)
	}
	disp, err := svc.QueueFuzzSettleForBlock(context.Background(), secondID, "run", open.Open.CampaignID, miner, "")
	if err != nil || !disp.Pending || disp.Reject != "" {
		t.Fatalf("requote %+v %v", disp, err)
	}
	var freshJSON string
	if err := svc.db.QueryRow(`SELECT body_json FROM economy_pool WHERE kind=? AND status='pending' AND json_extract(body_json,'$.event_id')=?`, escrowSettleV2Kind, secondID).Scan(&freshJSON); err != nil {
		t.Fatal(err)
	}
	fresh, err := escrowsettlev2.DecodeCanonical([]byte(freshJSON))
	if err != nil || fresh.PayUnits != row.perRunUnits/2 {
		t.Fatalf("fresh quote %+v %v", fresh, err)
	}
	if got := runEscrowSettleV2(t, svc, 8, fresh); got.Outcome != "accepted" {
		t.Fatalf("requoted apply %+v", got)
	}
	if accountUnits(t, svc.db, miner) != remain {
		t.Fatalf("miner paid %d want %d", accountUnits(t, svc.db, miner), remain)
	}
}

func TestEscrowSettleV2AcceptsLongOutboxKey(t *testing.T) {
	activateEconomyForTest(t)
	t.Setenv("HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT", "1")
	ResetEscrowCloseV2ActivationHeightForTest()
	t.Cleanup(ResetEscrowCloseV2ActivationHeightForTest)

	campaign := strings.Repeat("a", 120)
	svc, open := openEscrowV2ForCloseTest(t, "settle-v2-long-key.db", "HMC-1111111111111111", campaign)
	eventID := FuzzSettleEventID(open.Open.CampaignID, 12)
	if len(eventID) <= 128 {
		t.Fatalf("event id len %d", len(eventID))
	}
	disp, err := svc.QueueFuzzSettleForBlock(context.Background(), eventID, "run", open.Open.CampaignID, "HMC-2222222222222222", "")
	if err != nil || !disp.Pending {
		t.Fatalf("queue %+v %v", disp, err)
	}
	var raw string
	if err := svc.db.QueryRow(`SELECT body_json FROM economy_pool WHERE kind=?`, escrowSettleV2Kind).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	body, err := escrowsettlev2.DecodeCanonical([]byte(raw))
	if err != nil || body.EventID != eventID {
		t.Fatalf("long key %+v %v", body, err)
	}
}

func TestEscrowCloseV2LegacyBanStartsAtActivationHeight(t *testing.T) {
	t.Setenv("HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT", "")
	ResetEscrowCloseV2ActivationHeightForTest()
	t.Cleanup(ResetEscrowCloseV2ActivationHeightForTest)
	const owner = "HMC-1111111111111111"
	svc, open := openEscrowV2ForCloseTest(t, "close-v2-legacy-ban.db", owner, "close-v2-legacy-ban")
	closeBody := closeBodyLive(t, svc, open, "unused")
	legacy := FuzzEscrowCloseBody{
		CampaignID: open.Open.CampaignID, RefundUnits: closeBody.RefundUnits,
		RunsRefundUnits: closeBody.RunsRefundUnits, BountyRefundUnits: closeBody.BountyRefundUnits,
		DebitAddress: open.Open.DebitAddress, PayerAddress: open.Open.PayerAddress,
	}
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := svc.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	applied, reject, err := svc.applyEconomyBlockTx(context.Background(), tx, 9, 1_700_000_009, BlockTx{Kind: BlockTxFuzzEscrowClose, Body: raw})
	if err != nil || !applied || reject != "" {
		t.Fatalf("unset height v1 close applied=%v reject=%s err=%v", applied, reject, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT", "1")
	ResetEscrowCloseV2ActivationHeightForTest()
	t.Cleanup(ResetEscrowCloseV2ActivationHeightForTest)
	svc2, open2 := openEscrowV2ForCloseTest(t, "close-v2-legacy-ban-on.db", owner, "close-v2-legacy-on")
	close2 := closeBodyLive(t, svc2, open2, "unused-on")
	legacy2 := FuzzEscrowCloseBody{
		CampaignID: open2.Open.CampaignID, RefundUnits: close2.RefundUnits,
		RunsRefundUnits: close2.RunsRefundUnits, BountyRefundUnits: close2.BountyRefundUnits,
		DebitAddress: open2.Open.DebitAddress, PayerAddress: open2.Open.PayerAddress,
	}
	raw, err = json.Marshal(legacy2)
	if err != nil {
		t.Fatal(err)
	}
	tx, err = svc2.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	applied, reject, err = svc2.applyEconomyBlockTx(context.Background(), tx, 9, 1_700_000_009, BlockTx{Kind: BlockTxFuzzEscrowClose, Body: raw})
	tx.Rollback()
	if err != nil || applied || reject != "v2_escrow" {
		t.Fatalf("activated v1 close applied=%v reject=%s err=%v", applied, reject, err)
	}
	settleRaw, err := json.Marshal(FuzzSettleBody{EventID: "outbox:close-v2-legacy-on:1", SettleKind: "run", CampaignID: open2.Open.CampaignID, MinerAddress: "HMC-2222222222222222"})
	if err != nil {
		t.Fatal(err)
	}
	tx, err = svc2.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	applied, reject, err = svc2.applyEconomyBlockTx(context.Background(), tx, 9, 1_700_000_009, BlockTx{Kind: BlockTxFuzzSettle, Body: settleRaw})
	tx.Rollback()
	if err != nil || applied || reject != "v2_escrow" {
		t.Fatalf("activated v1 settle applied=%v reject=%s err=%v", applied, reject, err)
	}
}
