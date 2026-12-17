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

func testEscrowPendingWork(title string) escrowPendingWorkV2 {
	return escrowPendingWorkV2{
		CampaignType: "property",
		Title:        title,
		TargetRef:    "target/unit",
		Config:       json.RawMessage(`{"auto_runner":"0","harness":"unit"}`),
	}
}

func admitDeliveryTestBody(t *testing.T, svc *Service, owner, op, campaign string) escrowv2.Body {
	t.Helper()
	b := escrowv2.Body{OperationID: op, Open: escrowV2TermsFromLegacy(reservationTestBody(campaign, owner))}
	if _, err := svc.admitEscrowPendingV2(context.Background(), owner, b, testEscrowPendingWork(campaign)); err != nil {
		t.Fatal(err)
	}
	return b
}

func deliveryRow(t *testing.T, db *sql.DB, op string) (state, key string, ok bool) {
	t.Helper()
	err := db.QueryRow(`SELECT state,selection_key FROM local_fuzz_escrow_pending_delivery WHERE operation_id=?`, op).Scan(&state, &key)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return state, key, true
}

func reservationCount(t *testing.T, db *sql.DB, campaign string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM local_fuzz_escrow_reservations WHERE campaign_id=?`, campaign).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func economyPoolCount(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM economy_pool`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestEscrowDeliveryQueueThenCancelReleasesOnlyReservation(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "delivery-cancel.db", owner)
	setAccountUnits(t, db, owner, 10*UnitsPerHMC)
	ctx := context.Background()
	b := admitDeliveryTestBody(t, svc, owner, "queue-op", "queue-campaign")
	before := escrowV2CanonicalSnapshot(t, svc)

	if _, err := svc.queueEscrowPendingV2(ctx, "HMC-2222222222222222", b.OperationID); !errors.Is(err, errEscrowPendingOwner) {
		t.Fatalf("foreign queue: %v", err)
	}
	st, err := svc.queueEscrowPendingV2(ctx, owner, b.OperationID)
	if err != nil || st.State != "queued" {
		t.Fatalf("queue: %+v %v", st, err)
	}
	if again, err := svc.queueEscrowPendingV2(ctx, owner, b.OperationID); err != nil || again != st {
		t.Fatalf("queue retry: %+v %v", again, err)
	}
	if retry, err := svc.admitEscrowPendingV2(ctx, owner, b, testEscrowPendingWork(b.Open.CampaignID)); err != nil || retry.State != "queued" {
		t.Fatalf("admit retry must report queued: %+v %v", retry, err)
	}
	if economyPoolCount(t, db) != 0 {
		t.Fatal("queueing offered the body to the live pool")
	}

	if err := svc.cancelUnqueuedEscrowPendingV2(ctx, owner, b.OperationID); !errors.Is(err, errEscrowIntentTerminal) {
		t.Fatalf("unqueued-only cancel took a queued body: %v", err)
	}
	if reservationCount(t, db, b.Open.CampaignID) != 1 {
		t.Fatal("refused cancel released resources")
	}
	if err := svc.cancelQueuedEscrowPendingV2(ctx, "HMC-2222222222222222", b.OperationID); !errors.Is(err, errEscrowPendingOwner) {
		t.Fatalf("foreign cancel: %v", err)
	}
	if err := svc.cancelQueuedEscrowPendingV2(ctx, owner, b.OperationID); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := deliveryRow(t, db, b.OperationID); ok {
		t.Fatal("cancelled body still queued for the producer")
	}
	if reservationCount(t, db, b.Open.CampaignID) != 0 {
		t.Fatal("cancel kept resources")
	}
	if escrowV2CanonicalSnapshot(t, svc) != before {
		t.Fatal("cancel credited or debited canonical state")
	}
	if _, err := svc.selectEscrowPendingV2(ctx, b.OperationID, "block-1"); !errors.Is(err, errEscrowIntentTerminal) {
		t.Fatalf("selected a cancelled body: %v", err)
	}
	if _, err := svc.queueEscrowPendingV2(ctx, owner, b.OperationID); !errors.Is(err, errEscrowIntentTerminal) {
		t.Fatalf("requeued a cancelled body: %v", err)
	}
	if err := svc.cancelQueuedEscrowPendingV2(ctx, owner, b.OperationID); err != nil {
		t.Fatalf("repeat cancel: %v", err)
	}
}

func TestEscrowDeliverySelectionIsDurableAndBlocksCancel(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "delivery-select.db", owner)
	setAccountUnits(t, db, owner, 10*UnitsPerHMC)
	ctx := context.Background()
	b := admitDeliveryTestBody(t, svc, owner, "select-op", "select-campaign")
	want, err := b.CanonicalJSON()
	if err != nil {
		t.Fatal(err)
	}

	if _, err := svc.selectEscrowPendingV2(ctx, b.OperationID, "block-1"); !errors.Is(err, errEscrowIntentTerminal) {
		t.Fatalf("selected without queueing: %v", err)
	}
	for _, key := range []string{"", strings.Repeat("k", 129)} {
		if _, err := svc.selectEscrowPendingV2(ctx, b.OperationID, key); !errors.Is(err, errEscrowIntentConflict) {
			t.Fatalf("selection key %d bytes: %v", len(key), err)
		}
	}
	if _, err := svc.queueEscrowPendingV2(ctx, owner, b.OperationID); err != nil {
		t.Fatal(err)
	}
	got, err := svc.selectEscrowPendingV2(ctx, b.OperationID, "block-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != escrowv2.Kind || string(got.Body) != string(want) {
		t.Fatalf("selected bytes differ from the admitted body: %s %s", got.Kind, got.Body)
	}
	if state, key, ok := deliveryRow(t, db, b.OperationID); !ok || state != "selected" || key != "block-1" {
		t.Fatalf("selection not persisted: %q %q %v", state, key, ok)
	}
	if economyPoolCount(t, db) != 0 {
		t.Fatal("selection offered the body to the live pool")
	}

	// A fresh service on the same store models a restart: nothing resets selection.
	restarted := New(db)
	if err := restarted.cancelQueuedEscrowPendingV2(ctx, owner, b.OperationID); !errors.Is(err, errEscrowPendingSelected) {
		t.Fatalf("cancel after selection: %v", err)
	}
	if err := restarted.cancelUnqueuedEscrowPendingV2(ctx, owner, b.OperationID); !errors.Is(err, errEscrowPendingSelected) {
		t.Fatalf("unqueued cancel after selection: %v", err)
	}
	if reservationCount(t, db, b.Open.CampaignID) != 1 {
		t.Fatal("selected body lost its reservation")
	}
	if _, err := restarted.selectEscrowPendingV2(ctx, b.OperationID, "block-2"); !errors.Is(err, errEscrowPendingSelected) {
		t.Fatalf("selection key changed: %v", err)
	}
	again, err := restarted.selectEscrowPendingV2(ctx, b.OperationID, "block-1")
	if err != nil || string(again.Body) != string(want) {
		t.Fatalf("same-key reselection: %v", err)
	}
	if st, err := restarted.queueEscrowPendingV2(ctx, owner, b.OperationID); err != nil || st.State != "selected" {
		t.Fatalf("queue on selected must not downgrade: %+v %v", st, err)
	}
	if retry, err := restarted.admitEscrowPendingV2(ctx, owner, b, testEscrowPendingWork(b.Open.CampaignID)); err != nil || retry.State != "selected" {
		t.Fatalf("admit retry must report selected: %+v %v", retry, err)
	}
}

func TestEscrowDeliveryRefusesIncludedOperation(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "delivery-included.db", owner)
	setAccountUnits(t, db, owner, 60*UnitsPerHMC)
	ctx := context.Background()
	b := admitDeliveryTestBody(t, svc, owner, "included-op", "included-campaign")
	if _, err := svc.queueEscrowPendingV2(ctx, owner, b.OperationID); err != nil {
		t.Fatal(err)
	}
	if got := runEscrowV2Kernel(t, svc, 5, b); got.Outcome != "accepted" {
		t.Fatalf("include: %+v", got)
	}
	if _, err := svc.selectEscrowPendingV2(ctx, b.OperationID, "block-1"); !errors.Is(err, errEscrowIntentTerminal) {
		t.Fatalf("offered an included body: %v", err)
	}
	if err := svc.cancelQueuedEscrowPendingV2(ctx, owner, b.OperationID); !errors.Is(err, errEscrowIntentTerminal) {
		t.Fatalf("cancelled an included body: %v", err)
	}
	if reservationCount(t, db, b.Open.CampaignID) != 1 {
		t.Fatal("included reservation released")
	}

	late := admitDeliveryTestBody(t, svc, owner, "late-op", "late-campaign")
	if got := runEscrowV2Kernel(t, svc, 6, late); got.Outcome != "accepted" {
		t.Fatalf("include late: %+v", got)
	}
	if _, err := svc.queueEscrowPendingV2(ctx, owner, late.OperationID); !errors.Is(err, errEscrowIntentTerminal) {
		t.Fatalf("queued an included body: %v", err)
	}
	if _, _, ok := deliveryRow(t, db, late.OperationID); ok {
		t.Fatal("refused queue left a delivery row")
	}
}

func TestEscrowDeliveryFailuresRollBack(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "delivery-rollback.db", owner)
	setAccountUnits(t, db, owner, 10*UnitsPerHMC)
	ctx := context.Background()
	b := admitDeliveryTestBody(t, svc, owner, "rollback-op", "rollback-campaign")
	if _, err := svc.queueEscrowPendingV2(ctx, owner, b.OperationID); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(`CREATE TRIGGER fail_select BEFORE UPDATE ON local_fuzz_escrow_pending_delivery BEGIN SELECT RAISE(ABORT,'injected select failure'); END`); err != nil {
		t.Fatal(err)
	}
	if got, err := svc.selectEscrowPendingV2(ctx, b.OperationID, "block-1"); err == nil || len(got.Body) != 0 {
		t.Fatalf("bytes returned without a persisted selection: %v", err)
	}
	if state, _, ok := deliveryRow(t, db, b.OperationID); !ok || state != "queued" {
		t.Fatalf("failed select changed state: %q %v", state, ok)
	}
	if _, err := db.Exec(`DROP TRIGGER fail_select`); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(`CREATE TRIGGER fail_release BEFORE DELETE ON local_fuzz_escrow_reservations BEGIN SELECT RAISE(ABORT,'injected release failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := svc.cancelQueuedEscrowPendingV2(ctx, owner, b.OperationID); err == nil {
		t.Fatal("release failure hidden")
	}
	if state, _, ok := deliveryRow(t, db, b.OperationID); !ok || state != "queued" {
		t.Fatalf("failed cancel dropped the queue row: %q %v", state, ok)
	}
	var admission string
	if err := db.QueryRow(`SELECT state FROM local_fuzz_escrow_pending_owners WHERE operation_id=?`, b.OperationID).Scan(&admission); err != nil || admission != "unqueued" {
		t.Fatalf("failed cancel wrote a tombstone: %q %v", admission, err)
	}
	if reservationCount(t, db, b.Open.CampaignID) != 1 {
		t.Fatal("failed cancel changed resources")
	}
	if _, err := db.Exec(`DROP TRIGGER fail_release`); err != nil {
		t.Fatal(err)
	}
	if err := svc.cancelQueuedEscrowPendingV2(ctx, owner, b.OperationID); err != nil {
		t.Fatal(err)
	}
}
