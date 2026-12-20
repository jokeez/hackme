package chain

import (
	"context"
	"testing"

	"hackme/api/escrowclosev2"
	"hackme/api/escrowsettlev2"
	"hackme/api/escrowv2"
)

func runEscrowCloseV2(t *testing.T, s *Service, height uint64, body escrowclosev2.Body) escrowCloseV2Result {
	t.Helper()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	result, err := s.applyFuzzEscrowCloseV2Kernel(context.Background(), tx, height, 1_700_000_000+int64(height), body)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return result
}

func runEscrowSettleV2(t *testing.T, s *Service, height uint64, body escrowsettlev2.Body) escrowCloseV2Result {
	t.Helper()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	result, err := s.applyFuzzEscrowSettleV2Kernel(context.Background(), tx, height, 1_700_000_000+int64(height), body)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return result
}

func openEscrowV2ForCloseTest(t *testing.T, name, owner, campaign string) (*Service, escrowv2.Body) {
	t.Helper()
	svc, db := openChainDB(t, name, owner)
	setAccountUnits(t, db, owner, 20*UnitsPerHMC)
	body := escrowv2.Body{OperationID: campaign + "-open", Open: escrowV2TermsFromLegacy(reservationTestBody(campaign, owner))}
	if got := runEscrowV2Kernel(t, svc, 5, body); got.Outcome != "accepted" {
		t.Fatalf("open %+v", got)
	}
	return svc, body
}

func TestEscrowCloseV2RejectsShrunkRefundAndPaysOnce(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, open := openEscrowV2ForCloseTest(t, "close-v2.db", owner, "close-v2-camp")
	before := accountUnits(t, svc.db, owner)
	body := closeBodyLive(t, svc, open, "close-v2-op")
	shrunk := body
	shrunk.OperationID = "close-v2-shrunk"
	shrunk.RunsRefundUnits = 0
	shrunk.RefundUnits = shrunk.BountyRefundUnits
	if got := runEscrowCloseV2(t, svc, 6, shrunk); got.Outcome != "amount_mismatch" {
		t.Fatalf("shrunk %+v", got)
	}
	if accountUnits(t, svc.db, owner) != before {
		t.Fatal("mismatched close paid")
	}
	var status string
	if err := svc.db.QueryRow(`SELECT status FROM fuzz_campaign_escrow WHERE campaign_id=?`, open.Open.CampaignID).Scan(&status); err != nil || status != "open" {
		t.Fatalf("status %s %v", status, err)
	}
	if got := runEscrowCloseV2(t, svc, 7, body); got.Outcome != "accepted" || got.Replay {
		t.Fatalf("close %+v", got)
	}
	paid := accountUnits(t, svc.db, owner)
	if paid != before+body.RefundUnits {
		t.Fatalf("refund %d before %d paid %d", body.RefundUnits, before, paid)
	}
	replay := runEscrowCloseV2(t, svc, 8, body)
	if !replay.Replay || replay.Outcome != "accepted" || replay.BlockIndex != 7 {
		t.Fatalf("replay %+v", replay)
	}
	if accountUnits(t, svc.db, owner) != paid {
		t.Fatal("duplicate close paid twice")
	}
	second := body
	second.OperationID = "close-v2-again"
	if got := runEscrowCloseV2(t, svc, 9, second); got.Outcome != "escrow_closed" {
		t.Fatalf("second close %+v", got)
	}
	if accountUnits(t, svc.db, owner) != paid {
		t.Fatal("second operation paid")
	}
}

func closeBodyLive(t *testing.T, svc *Service, open escrowv2.Body, op string) escrowclosev2.Body {
	t.Helper()
	tx, err := svc.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	row, code, err := svc.loadEscrowV2Ledger(context.Background(), tx, open.Open.CampaignID)
	if err != nil || code != "" {
		t.Fatalf("ledger %s %v", code, err)
	}
	return escrowclosev2.Body{
		OperationID: op, CampaignID: open.Open.CampaignID,
		RunsRefundUnits: row.runsLeft(), BountyRefundUnits: row.bountyLeft(),
		RefundUnits:  row.runsLeft() + row.bountyLeft(),
		DebitAddress: open.Open.DebitAddress, PayerAddress: open.Open.PayerAddress,
	}
}

func TestEscrowCloseV2KeepsLongAndShortAccountsDistinct(t *testing.T) {
	short := "HMC-1111111111111111"
	long := "HMC-1111111111111111aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	svc, db := openChainDB(t, "close-v2-long.db", short)
	setAccountUnits(t, db, long, 20*UnitsPerHMC)
	setAccountUnits(t, db, short, 3*UnitsPerHMC)
	open := escrowv2.Body{OperationID: "long-open", Open: escrowV2TermsFromLegacy(reservationTestBody("long-camp", long))}
	if got := runEscrowV2Kernel(t, svc, 5, open); got.Outcome != "accepted" {
		t.Fatalf("open %+v", got)
	}
	shortBefore := accountUnits(t, db, short)
	body := closeBodyLive(t, svc, open, "long-close")
	truncated := body
	truncated.OperationID = "long-close-short"
	truncated.DebitAddress = short
	if got := runEscrowCloseV2(t, svc, 6, truncated); got.Outcome != "address_mismatch" {
		t.Fatalf("truncated %+v", got)
	}
	if accountUnits(t, db, short) != shortBefore {
		t.Fatal("short account received the long refund")
	}
	if got := runEscrowCloseV2(t, svc, 7, body); got.Outcome != "accepted" {
		t.Fatalf("long close %+v", got)
	}
	if accountUnits(t, db, short) != shortBefore {
		t.Fatal("short balance changed")
	}
}

func TestEscrowSettleV2PaysQuotedRunThenCloseRefundsRemainder(t *testing.T) {
	const owner = "HMC-1111111111111111"
	const miner = "HMC-2222222222222222"
	svc, open := openEscrowV2ForCloseTest(t, "settle-v2.db", owner, "settle-v2-camp")
	if _, err := svc.db.Exec(`INSERT INTO orders_prepaid(address,balance_units,updated_at) VALUES(?,?,1)`, owner, 9*UnitsPerHMC); err != nil {
		t.Fatal(err)
	}
	tx, err := svc.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	row, code, err := svc.loadEscrowV2Ledger(context.Background(), tx, open.Open.CampaignID)
	tx.Rollback()
	if err != nil || code != "" {
		t.Fatalf("ledger %s %v", code, err)
	}
	settle := escrowsettlev2.Body{
		OperationID: "settle-v2-op", EventID: "settle-v2-event", SettleKind: "run",
		CampaignID: open.Open.CampaignID, MinerAddress: miner, PayUnits: row.perRunUnits,
	}
	low := settle
	low.OperationID = "settle-v2-low"
	low.EventID = "settle-v2-low-event"
	low.PayUnits = row.perRunUnits - 1
	if got := runEscrowSettleV2(t, svc, 6, low); got.Outcome != "amount_mismatch" {
		t.Fatalf("low %+v", got)
	}
	if got := runEscrowSettleV2(t, svc, 7, settle); got.Outcome != "accepted" {
		t.Fatalf("settle %+v", got)
	}
	if accountUnits(t, svc.db, miner) != row.perRunUnits {
		t.Fatal("miner was not paid the quoted run")
	}
	replay := runEscrowSettleV2(t, svc, 8, settle)
	if !replay.Replay || accountUnits(t, svc.db, miner) != row.perRunUnits {
		t.Fatalf("settle replay %+v", replay)
	}
	var prepaid uint64
	if err := svc.db.QueryRow(`SELECT balance_units FROM orders_prepaid WHERE address=?`, owner).Scan(&prepaid); err != nil || prepaid != 9*UnitsPerHMC {
		t.Fatalf("prepaid mutated %d %v", prepaid, err)
	}
	closeBody := closeBodyLive(t, svc, open, "settle-v2-close")
	if closeBody.RunsRefundUnits != row.runsLeft()-row.perRunUnits {
		t.Fatalf("remainder %d", closeBody.RunsRefundUnits)
	}
	if got := runEscrowCloseV2(t, svc, 9, closeBody); got.Outcome != "accepted" {
		t.Fatalf("close %+v", got)
	}
}

func TestEscrowCloseV2RefusesLegacyCampaign(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "close-v2-legacy.db", owner)
	setAccountUnits(t, db, owner, 20*UnitsPerHMC)
	legacy := reservationTestBody("legacy-camp", owner)
	if _, err := db.Exec(`INSERT INTO fuzz_campaign_escrow
 (campaign_id,budget_units,runs_pool_units,bounty_pool_units,runs_paid_units,bounty_paid_units,runs_done,budget_runs,per_run_units,finding_winner,status,created_at,escrow_split,fee_asset,payer_address,debit_address)
 VALUES(?,?,?,?,0,0,0,?,?,'','open',1,?,'','',?)`,
		legacy.CampaignID, legacy.BudgetUnits, legacy.RunsPoolUnits, legacy.BountyPoolUnits, legacy.BudgetRuns, legacy.PerRunUnits, legacy.EscrowSplit, owner); err != nil {
		t.Fatal(err)
	}
	body := escrowclosev2.Body{
		OperationID: "legacy-close", CampaignID: legacy.CampaignID,
		RefundUnits: legacy.BudgetUnits, RunsRefundUnits: legacy.RunsPoolUnits, BountyRefundUnits: legacy.BountyPoolUnits,
		DebitAddress: owner,
	}
	if got := runEscrowCloseV2(t, svc, 4, body); got.Outcome != "not_v2_escrow" {
		t.Fatalf("legacy %+v", got)
	}
}

func TestEscrowCloseV2DefaultDispatcherStaysUnknownKind(t *testing.T) {
	t.Setenv("HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT", "")
	ResetEscrowCloseV2ActivationHeightForTest()
	defer ResetEscrowCloseV2ActivationHeightForTest()
	activateEconomyForTest(t)
	const owner = "HMC-1111111111111111"
	svc, _ := openChainDB(t, "close-v2-off.db", owner)
	raw, err := escrowclosev2.Body{
		OperationID: "off-close", CampaignID: "off-camp", DebitAddress: owner,
	}.CanonicalJSON()
	if err != nil {
		t.Fatal(err)
	}
	tx, err := svc.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	_, _, err = svc.applyEconomyBlockTx(context.Background(), tx, 9, 1_700_000_009, BlockTx{Kind: escrowCloseV2Kind, Body: raw})
	if err == nil {
		t.Fatal("inactive close v2 must stay unknown_kind")
	}
}

func TestEscrowCloseV2ReplayHarnessSameBlockAndOmission(t *testing.T) {
	activateEscrowOpenV2ForTest(t)
	t.Setenv("HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT", "1")
	ResetEscrowCloseV2ActivationHeightForTest()
	t.Cleanup(ResetEscrowCloseV2ActivationHeightForTest)

	const owner = "HMC-1111111111111111"
	const miner = "HMC-3333333333333333"
	hub, witness := newEscrowV2ReplayPair(t, "close-replay", owner)
	setAccountUnits(t, hub.db, owner, 20*UnitsPerHMC)
	setAccountUnits(t, witness.db, owner, 20*UnitsPerHMC)
	open := escrowv2.Body{OperationID: "close-replay-open", Open: escrowV2TermsFromLegacy(reservationTestBody("close-replay-camp", owner))}

	for _, svc := range []*Service{hub, witness} {
		tx, err := svc.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if got, err := svc.applyFuzzEscrowOpenV2Kernel(context.Background(), tx, 5, 1_700_000_005, open); err != nil || got.Outcome != "accepted" {
			tx.Rollback()
			t.Fatalf("open %+v %v", got, err)
		}
		row, code, err := svc.loadEscrowV2Ledger(context.Background(), tx, open.Open.CampaignID)
		if err != nil || code != "" {
			tx.Rollback()
			t.Fatalf("ledger %s %v", code, err)
		}
		settle := escrowsettlev2.Body{
			OperationID: "close-replay-settle", EventID: "close-replay-event", SettleKind: "run",
			CampaignID: open.Open.CampaignID, MinerAddress: miner, PayUnits: row.perRunUnits,
		}
		if got, err := svc.applyFuzzEscrowSettleV2Kernel(context.Background(), tx, 5, 1_700_000_005, settle); err != nil || got.Outcome != "accepted" {
			tx.Rollback()
			t.Fatalf("settle %+v %v", got, err)
		}
		row, code, err = svc.loadEscrowV2Ledger(context.Background(), tx, open.Open.CampaignID)
		if err != nil || code != "" {
			tx.Rollback()
			t.Fatalf("ledger after settle %s %v", code, err)
		}
		closeBody := escrowclosev2.Body{
			OperationID: "close-replay-close", CampaignID: open.Open.CampaignID,
			RunsRefundUnits: row.runsLeft(), BountyRefundUnits: row.bountyLeft(),
			RefundUnits: row.runsLeft() + row.bountyLeft(), DebitAddress: owner,
		}
		if got, err := svc.applyFuzzEscrowCloseV2Kernel(context.Background(), tx, 5, 1_700_000_005, closeBody); err != nil || got.Outcome != "accepted" {
			tx.Rollback()
			t.Fatalf("close %+v %v", got, err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	if escrowCloseV2Snapshot(t, hub) != escrowCloseV2Snapshot(t, witness) {
		t.Fatal("hub/witness close snapshot diverged")
	}

	omitHub, _ := openChainDB(t, "close-omit.db", owner)
	setAccountUnits(t, omitHub.db, owner, 20*UnitsPerHMC)
	omitOpen := escrowv2.Body{OperationID: "close-omit-open", Open: escrowV2TermsFromLegacy(reservationTestBody("close-omit-camp", owner))}
	if got := runEscrowV2Kernel(t, omitHub, 6, omitOpen); got.Outcome != "accepted" {
		t.Fatalf("omit open %+v", got)
	}
	var status string
	var receipts int
	if err := omitHub.db.QueryRow(`SELECT status FROM fuzz_campaign_escrow WHERE campaign_id=?`, omitOpen.Open.CampaignID).Scan(&status); err != nil || status != "open" {
		t.Fatalf("omitted close changed status %s %v", status, err)
	}
	if err := omitHub.db.QueryRow(`SELECT COUNT(*) FROM fuzz_escrow_close_receipts`).Scan(&receipts); err != nil || receipts != 0 {
		t.Fatalf("omission wrote a close receipt %d %v", receipts, err)
	}
}

func escrowCloseV2Snapshot(t *testing.T, s *Service) string {
	t.Helper()
	var status string
	var runsPaid, refunded uint64
	if err := s.db.QueryRow(`SELECT status, runs_paid_units, refunded_bounty_units FROM fuzz_campaign_escrow WHERE campaign_id='close-replay-camp'`).Scan(&status, &runsPaid, &refunded); err != nil {
		t.Fatal(err)
	}
	var closes, settles int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM fuzz_escrow_close_receipts WHERE outcome='accepted'`).Scan(&closes); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM fuzz_escrow_settle_receipts WHERE outcome='accepted'`).Scan(&settles); err != nil {
		t.Fatal(err)
	}
	return status + ":" + itoa64(runsPaid) + ":" + itoa64(refunded) + ":" + itoa64(uint64(closes)) + ":" + itoa64(uint64(settles))
}

func itoa64(n uint64) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

func TestEscrowCloseV2ActivationDefaultOff(t *testing.T) {
	t.Setenv("HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT", "")
	ResetEscrowCloseV2ActivationHeightForTest()
	defer ResetEscrowCloseV2ActivationHeightForTest()
	if EscrowCloseV2ActiveForIndex(1_000_000) || EscrowCloseV2ActivationConfigured() {
		t.Fatal("close v2 must stay off by default")
	}
}
