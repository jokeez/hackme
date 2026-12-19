package chain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"hackme/api/escrowv2"
)

func projectAcceptedSetup(t *testing.T, name, owner string, prepaid bool) (*Service, *sql.DB, escrowv2.Body) {
	t.Helper()
	genesis := owner
	if prepaid {
		genesis = DevFeeAddress
	}
	svc, db := openChainDB(t, name, genesis)
	setAccountUnits(t, db, genesis, 40*UnitsPerHMC)
	ctx := context.Background()
	work := testEscrowPendingWork(name)
	var b escrowv2.Body
	if prepaid {
		if _, err := db.Exec(`INSERT INTO orders_prepaid(address,balance_units,updated_at) VALUES(?,?,1)`, owner, 15*UnitsPerHMC); err != nil {
			t.Fatal(err)
		}
		legacy := reservationTestBody(name+"-camp", DevFeeAddress)
		legacy.PayerAddress, legacy.DebitWallet = owner, false
		b = escrowv2.Body{OperationID: name + "-op", Open: escrowV2TermsFromLegacy(legacy)}
		if _, err := svc.admitEscrowPendingV2(ctx, owner, b, work); err != nil {
			t.Fatal(err)
		}
	} else {
		b = admitDeliveryTestBody(t, svc, owner, name+"-op", name+"-camp")
	}
	if _, err := svc.queueEscrowPendingV2(ctx, owner, b.OperationID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.selectEscrowPendingV2(ctx, b.OperationID, "block-1"); err != nil {
		t.Fatal(err)
	}
	if got := runEscrowV2Kernel(t, svc, 5, b); got.Outcome != "accepted" {
		t.Fatalf("include: %+v", got)
	}
	if state, err := svc.reconcileEscrowPendingV2(ctx, b.OperationID); err != nil || state != "accepted_pending_projection" {
		t.Fatalf("reconcile: %s %v", state, err)
	}
	return svc, db, b
}

func TestEscrowProjectAdoptsAuditLabelOntoPendingOwner(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db, b := projectAcceptedSetup(t, "proj-audit-owner", owner, false)
	ctx := context.Background()
	if _, err := db.Exec(`INSERT INTO fuzz_campaigns(id,campaign_type,status,title,owner_ref,created_at) VALUES(?,?,?,?,?,1)`,
		b.Open.CampaignID, "property", "pending_escrow", "audit", "audit:"+b.Open.CampaignID); err != nil {
		t.Fatal(err)
	}
	state, err := svc.projectEscrowAcceptedV2(ctx, b.OperationID)
	if err != nil || state != "projected" {
		t.Fatalf("project: %s %v", state, err)
	}
	var gotOwner, status string
	if err := db.QueryRow(`SELECT owner_ref,status FROM fuzz_campaigns WHERE id=?`, b.Open.CampaignID).Scan(&gotOwner, &status); err != nil {
		t.Fatal(err)
	}
	if gotOwner != owner || status != escrowCampaignAwaitingLaunch {
		t.Fatalf("owner=%q status=%q", gotOwner, status)
	}
}

func TestEscrowProjectKeepsChainFundedCustomerOwner(t *testing.T) {
	const wallet = "HMC-1111111111111111"
	const customer = "HMC-2222222222222222"
	svc, db, b := projectAcceptedSetup(t, "proj-customer-owner", wallet, false)
	ctx := context.Background()
	if _, err := db.Exec(`INSERT INTO fuzz_campaigns(id,campaign_type,status,title,owner_ref,created_at) VALUES(?,?,?,?,?,1)`,
		b.Open.CampaignID, "property", "pending_escrow", "pool-escrow", customer); err != nil {
		t.Fatal(err)
	}
	state, err := svc.projectEscrowAcceptedV2(ctx, b.OperationID)
	if err != nil || state != "projected" {
		t.Fatalf("project: %s %v", state, err)
	}
	var gotOwner, status string
	if err := db.QueryRow(`SELECT owner_ref,status FROM fuzz_campaigns WHERE id=?`, b.Open.CampaignID).Scan(&gotOwner, &status); err != nil {
		t.Fatal(err)
	}
	if gotOwner != customer || status != escrowCampaignAwaitingLaunch {
		t.Fatalf("owner=%q status=%q", gotOwner, status)
	}
}

func TestEscrowAdmitRefusesCrossCustomerCampaignOwner(t *testing.T) {
	const hub = "HMC-1111111111111111"
	const victim = "HMC-2222222222222222"
	const attacker = "HMC-5555555555555555"
	svc, db := openChainDB(t, "admit-cross-owner.db", hub)
	setAccountUnits(t, db, attacker, 20*UnitsPerHMC)
	ctx := context.Background()
	if _, err := db.Exec(`INSERT INTO fuzz_campaigns(id,campaign_type,status,title,owner_ref,created_at) VALUES(?,?,?,?,?,1)`,
		"cross-camp", "property", "planned", "victim", victim); err != nil {
		t.Fatal(err)
	}
	body := escrowv2.Body{OperationID: "cross-op", Open: escrowV2TermsFromLegacy(reservationTestBody("cross-camp", attacker))}
	if _, err := svc.admitEscrowPendingV2(ctx, attacker, body, testEscrowPendingWork("cross")); !errors.Is(err, errEscrowIntentConflict) {
		t.Fatalf("cross-customer admit: %v", err)
	}
	var owner, status, title string
	if err := db.QueryRow(`SELECT owner_ref,status,title FROM fuzz_campaigns WHERE id='cross-camp'`).Scan(&owner, &status, &title); err != nil {
		t.Fatal(err)
	}
	if owner != victim || status != "planned" || title != "victim" {
		t.Fatalf("cross-customer admit mutated campaign %s %s %s", owner, status, title)
	}
	var pending int
	if err := db.QueryRow(`SELECT COUNT(*) FROM local_fuzz_escrow_pending_owners WHERE campaign_id='cross-camp'`).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("cross-customer pending rows %d %v", pending, err)
	}
}

func TestEscrowProjectRefusesPrepaidOwnerMismatch(t *testing.T) {
	const tenant = "HMC-3333333333333333"
	const other = "HMC-4444444444444444"
	svc, db, b := projectAcceptedSetup(t, "proj-prepaid-mismatch", tenant, true)
	ctx := context.Background()
	if _, err := db.Exec(`INSERT INTO fuzz_campaigns(id,campaign_type,status,title,owner_ref,created_at) VALUES(?,?,?,?,?,1)`,
		b.Open.CampaignID, "property", "pending_escrow", "prepaid", other); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.projectEscrowAcceptedV2(ctx, b.OperationID); !errors.Is(err, errEscrowIntentConflict) {
		t.Fatalf("prepaid mismatch: %v", err)
	}
	var status, owner string
	if err := db.QueryRow(`SELECT status, owner_ref FROM fuzz_campaigns WHERE id=?`, b.Open.CampaignID).Scan(&status, &owner); err != nil {
		t.Fatal(err)
	}
	if status != "pending_escrow" || owner != other {
		t.Fatalf("prepaid mismatch mutated campaign %s %s", status, owner)
	}
}

func TestEscrowProjectAcceptedWalletLocksCampaign(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db, b := projectAcceptedSetup(t, "proj-wallet", owner, false)
	ctx := context.Background()
	before := escrowV2CanonicalSnapshot(t, svc)
	prepaidBefore := accountUnits(t, db, owner) // sanity: wallet path has no prepaid row required

	state, err := svc.projectEscrowAcceptedV2(ctx, b.OperationID)
	if err != nil || state != "projected" {
		t.Fatalf("project: %s %v", state, err)
	}
	if reservationCount(t, db, b.Open.CampaignID) != 0 {
		t.Fatal("reservations retained after projection")
	}
	if _, _, ok := deliveryRow(t, db, b.OperationID); ok {
		t.Fatal("selection retained after projection")
	}
	var status, cfg string
	if err := db.QueryRow(`SELECT status,config_json FROM fuzz_campaigns WHERE id=?`, b.Open.CampaignID).Scan(&status, &cfg); err != nil {
		t.Fatal(err)
	}
	if status != escrowCampaignAwaitingLaunch {
		t.Fatalf("status=%q", status)
	}
	var inner map[string]any
	if err := json.Unmarshal([]byte(cfg), &inner); err != nil || inner["harness"] != "unit" {
		t.Fatalf("campaign config lost: %v %q", err, cfg)
	}
	if escrowV2CanonicalSnapshot(t, svc) != before {
		t.Fatal("projection changed canonical state")
	}
	_ = prepaidBefore
	if again, err := New(db).projectEscrowAcceptedV2(ctx, b.OperationID); err != nil || again != "projected" {
		t.Fatalf("idempotent project: %s %v", again, err)
	}
	retry, err := svc.admitEscrowPendingV2(ctx, owner, b, testEscrowPendingWork(b.Open.CampaignID))
	if err != nil || retry.State != "projected" {
		t.Fatalf("admit status %+v %v", retry, err)
	}
	if _, err := svc.queueEscrowPendingV2(ctx, owner, b.OperationID); err == nil {
		t.Fatal("requeued projected operation")
	}
}

func TestEscrowProjectAcceptedPrepaidDebitsOnce(t *testing.T) {
	const tenant = "HMC-3333333333333333"
	svc, db, b := projectAcceptedSetup(t, "proj-prepaid", tenant, true)
	ctx := context.Background()
	var before uint64
	if err := db.QueryRow(`SELECT balance_units FROM orders_prepaid WHERE address=?`, tenant).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if before != 15*UnitsPerHMC {
		t.Fatalf("prepaid before=%d", before)
	}
	canon := escrowV2CanonicalSnapshot(t, svc)
	if state, err := svc.projectEscrowAcceptedV2(ctx, b.OperationID); err != nil || state != "projected" {
		t.Fatalf("project: %s %v", state, err)
	}
	var after uint64
	if err := db.QueryRow(`SELECT balance_units FROM orders_prepaid WHERE address=?`, tenant).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != 5*UnitsPerHMC {
		t.Fatalf("prepaid after=%d want %d", after, 5*UnitsPerHMC)
	}
	var prepaidFlag int
	if err := db.QueryRow(`SELECT prepaid_debited FROM local_fuzz_escrow_projections WHERE operation_id=?`, b.OperationID).Scan(&prepaidFlag); err != nil || prepaidFlag != 1 {
		t.Fatalf("prepaid flag=%d %v", prepaidFlag, err)
	}
	if escrowV2CanonicalSnapshot(t, svc) != canon {
		t.Fatal("projection changed canonical state")
	}
	if _, err := New(db).projectEscrowAcceptedV2(ctx, b.OperationID); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT balance_units FROM orders_prepaid WHERE address=?`, tenant).Scan(&after); err != nil || after != 5*UnitsPerHMC {
		t.Fatalf("second projection charged again: %d %v", after, err)
	}
}

func TestEscrowProjectRefusesShortPrepaidClaim(t *testing.T) {
	const tenant = "HMC-3333333333333333"
	svc, db, b := projectAcceptedSetup(t, "proj-short", tenant, true)
	ctx := context.Background()
	if _, err := db.Exec(`UPDATE orders_prepaid SET balance_units=? WHERE address=?`, 5*UnitsPerHMC, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.projectEscrowAcceptedV2(ctx, b.OperationID); !errors.Is(err, ErrFuzzInsufficientBalance) {
		t.Fatalf("short claim: %v", err)
	}
	if reservationCount(t, db, b.Open.CampaignID) == 0 {
		t.Fatal("failed projection released reservations")
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM local_fuzz_escrow_projections`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("marker written on failure: %d %v", n, err)
	}
	var camps int
	if err := db.QueryRow(`SELECT COUNT(*) FROM fuzz_campaigns`).Scan(&camps); err != nil || camps != 0 {
		t.Fatalf("campaign written on failure: %d %v", camps, err)
	}
}

func TestEscrowProjectRequiresAcceptedJournal(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "proj-early.db", owner)
	setAccountUnits(t, db, owner, 20*UnitsPerHMC)
	ctx := context.Background()
	b := admitDeliveryTestBody(t, svc, owner, "early-op", "early-camp")
	if _, err := svc.projectEscrowAcceptedV2(ctx, b.OperationID); err == nil {
		t.Fatal("projected before receipt")
	}
	if _, err := svc.queueEscrowPendingV2(ctx, owner, b.OperationID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.selectEscrowPendingV2(ctx, b.OperationID, "block-1"); err != nil {
		t.Fatal(err)
	}
	if got := runEscrowV2Kernel(t, svc, 5, b); got.Outcome != "accepted" {
		t.Fatalf("%+v", got)
	}
	if _, err := svc.projectEscrowAcceptedV2(ctx, b.OperationID); err == nil {
		t.Fatal("projected before reconcile")
	}
	if reservationCount(t, db, b.Open.CampaignID) != 1 {
		t.Fatal("premature release")
	}
}

func TestEscrowProjectFailureRollsBack(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db, b := projectAcceptedSetup(t, "proj-fault", owner, false)
	ctx := context.Background()
	if _, err := db.Exec(`CREATE TRIGGER fail_projection BEFORE INSERT ON local_fuzz_escrow_projections BEGIN SELECT RAISE(ABORT,'projection failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.projectEscrowAcceptedV2(ctx, b.OperationID); err == nil {
		t.Fatal("fault hidden")
	}
	if reservationCount(t, db, b.Open.CampaignID) == 0 {
		t.Fatal("resources lost")
	}
	if _, _, ok := deliveryRow(t, db, b.OperationID); !ok {
		t.Fatal("selection lost")
	}
	var camps int
	if err := db.QueryRow(`SELECT COUNT(*) FROM fuzz_campaigns`).Scan(&camps); err != nil || camps != 0 {
		t.Fatalf("campaign leaked: %d %v", camps, err)
	}
	if _, err := db.Exec(`DROP TRIGGER fail_projection`); err != nil {
		t.Fatal(err)
	}
	if state, err := svc.projectEscrowAcceptedV2(ctx, b.OperationID); err != nil || state != "projected" {
		t.Fatalf("recover: %s %v", state, err)
	}
}

func TestEscrowPendingConfigMismatchFailsClosed(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "proj-cfg.db", owner)
	setAccountUnits(t, db, owner, 20*UnitsPerHMC)
	ctx := context.Background()
	b := admitDeliveryTestBody(t, svc, owner, "cfg-op", "cfg-camp")
	other := testEscrowPendingWork("other-title")
	if _, err := svc.admitEscrowPendingV2(ctx, owner, b, other); !errors.Is(err, errEscrowIntentConflict) {
		t.Fatalf("config amendment: %v", err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM local_fuzz_escrow_pending_configs WHERE operation_id=?`, b.OperationID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("config rows=%d %v", n, err)
	}
}

func TestEscrowProjectRestoresHuntCorpusOmittedFromSeal(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "proj-hunt-corpus.db", owner)
	setAccountUnits(t, db, owner, 20*UnitsPerHMC)
	ctx := context.Background()
	campaign := "hunt-corpus-camp"
	corpus := `["` + strings.Repeat("ab", 40000) + `"]`
	cfg := `{"harness":"unit","seed_byte_corpus":` + corpus + `}`
	if len(cfg) <= escrowPendingConfigMaxBytes {
		t.Fatalf("fixture corpus is only %d bytes", len(cfg))
	}
	if _, err := db.Exec(`INSERT INTO fuzz_campaigns(id,campaign_type,status,title,owner_ref,config_json,created_at) VALUES(?,?,?,?,?,?,1)`,
		campaign, "hunt", escrowCampaignPendingEscrow, "hunt-corpus", owner, cfg); err != nil {
		t.Fatal(err)
	}
	work := escrowPendingWorkV2{
		CampaignType: "hunt",
		Title:        "hunt-corpus",
		TargetRef:    "jsmn",
		Config:       json.RawMessage(cfg),
	}
	b := escrowv2.Body{OperationID: "hunt-corpus-op", Open: escrowV2TermsFromLegacy(reservationTestBody(campaign, owner))}
	if _, err := svc.admitEscrowPendingV2(ctx, owner, b, work); err != nil {
		t.Fatalf("admit oversized hunt corpus: %v", err)
	}
	var sealed string
	if err := db.QueryRow(`SELECT config_json FROM local_fuzz_escrow_pending_configs WHERE operation_id=?`, b.OperationID).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sealed, "seed_byte_corpus") {
		t.Fatal("sealed pending config still contains seed_byte_corpus")
	}
	if _, err := svc.queueEscrowPendingV2(ctx, owner, b.OperationID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.selectEscrowPendingV2(ctx, b.OperationID, "block-1"); err != nil {
		t.Fatal(err)
	}
	if got := runEscrowV2Kernel(t, svc, 5, b); got.Outcome != "accepted" {
		t.Fatalf("include: %+v", got)
	}
	if state, err := svc.reconcileEscrowPendingV2(ctx, b.OperationID); err != nil || state != "accepted_pending_projection" {
		t.Fatalf("reconcile: %s %v", state, err)
	}
	if state, err := svc.projectEscrowAcceptedV2(ctx, b.OperationID); err != nil || state != "projected" {
		t.Fatalf("project: %s %v", state, err)
	}
	var projected string
	if err := db.QueryRow(`SELECT config_json FROM fuzz_campaigns WHERE id=?`, campaign).Scan(&projected); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(projected, "seed_byte_corpus") || !strings.Contains(projected, strings.Repeat("ab", 16)) {
		t.Fatalf("projection dropped hunt corpus: %s", projected[:min(len(projected), 180)])
	}
	if again, err := svc.projectEscrowAcceptedV2(ctx, b.OperationID); err != nil || again != "projected" {
		t.Fatalf("idempotent project: %s %v", again, err)
	}
}
