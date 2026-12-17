package chain

import (
	"context"
	"errors"
	"testing"

	"hackme/api/escrowv2"
)

func TestEscrowPendingOwnershipBeforeCampaign(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "pending-owner.db", owner)
	setAccountUnits(t, db, owner, 10*UnitsPerHMC)
	ctx := context.Background()
	b := escrowv2.Body{OperationID: "pending-op", Open: escrowV2TermsFromLegacy(reservationTestBody("pending-campaign", owner))}
	before := escrowV2CanonicalSnapshot(t, svc)
	if _, err := svc.admitEscrowPendingV2(ctx, "HMC-2222222222222222", b, testEscrowPendingWork(b.Open.CampaignID)); !errors.Is(err, errEscrowPendingOwner) {
		t.Fatalf("foreign admission: %v", err)
	}
	first, err := svc.admitEscrowPendingV2(ctx, owner, b, testEscrowPendingWork(b.Open.CampaignID))
	if err != nil {
		t.Fatal(err)
	}
	if first.State != "unqueued" || first.BodyHash == "" {
		t.Fatalf("status: %+v", first)
	}
	retry, err := svc.admitEscrowPendingV2(ctx, owner, b, testEscrowPendingWork(b.Open.CampaignID))
	if err != nil || retry != first {
		t.Fatalf("retry: %+v %v", retry, err)
	}
	changed := b
	changed.Open.EscrowSplit = "40_60"
	if _, err := svc.admitEscrowPendingV2(ctx, owner, changed, testEscrowPendingWork(b.Open.CampaignID)); !errors.Is(err, errEscrowIntentConflict) {
		t.Fatalf("changed retry: %v", err)
	}
	if err := svc.cancelUnqueuedEscrowPendingV2(ctx, "HMC-2222222222222222", b.OperationID); !errors.Is(err, errEscrowPendingOwner) {
		t.Fatalf("foreign cancel: %v", err)
	}
	if escrowV2CanonicalSnapshot(t, svc) != before {
		t.Fatal("pending admission changed canonical state")
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM economy_pool`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("pending queued itself: %d %v", n, err)
	}
	if err := svc.cancelUnqueuedEscrowPendingV2(ctx, owner, b.OperationID); err != nil {
		t.Fatal(err)
	}
	if err := svc.cancelUnqueuedEscrowPendingV2(ctx, owner, b.OperationID); err != nil {
		t.Fatal(err)
	}
	retry, err = svc.admitEscrowPendingV2(ctx, owner, b, testEscrowPendingWork(b.Open.CampaignID))
	if err != nil || retry.State != "cancelled" {
		t.Fatalf("cancelled retry: %+v %v", retry, err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM local_fuzz_escrow_reservations`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("cancel retained resources: %d %v", n, err)
	}
	if escrowV2CanonicalSnapshot(t, svc) != before {
		t.Fatal("cancel credited/debited canonical state")
	}
}

func TestEscrowPendingAtomicOwnerInsert(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "pending-atomic.db", owner)
	setAccountUnits(t, db, owner, 10*UnitsPerHMC)
	if _, err := db.Exec(`CREATE TRIGGER fail_owner BEFORE INSERT ON local_fuzz_escrow_pending_owners BEGIN SELECT RAISE(ABORT,'injected owner failure'); END`); err != nil {
		t.Fatal(err)
	}
	b := escrowv2.Body{OperationID: "atomic-op", Open: escrowV2TermsFromLegacy(reservationTestBody("atomic", owner))}
	if _, err := svc.admitEscrowPendingV2(context.Background(), owner, b, testEscrowPendingWork(b.Open.CampaignID)); err == nil {
		t.Fatal("injected failure hidden")
	}
	for _, table := range []string{"local_fuzz_escrow_intents", "local_fuzz_escrow_pending_owners", "local_fuzz_escrow_reservations"} {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s partial row: %d %v", table, n, err)
		}
	}
}

func TestEscrowPendingCancelCannotReleaseIncluded(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "pending-included.db", owner)
	setAccountUnits(t, db, owner, 20*UnitsPerHMC)
	b := escrowv2.Body{OperationID: "included-op", Open: escrowV2TermsFromLegacy(reservationTestBody("included", owner))}
	if _, err := svc.admitEscrowPendingV2(context.Background(), owner, b, testEscrowPendingWork(b.Open.CampaignID)); err != nil {
		t.Fatal(err)
	}
	if got := runEscrowV2Kernel(t, svc, 5, b); got.Outcome != "accepted" {
		t.Fatalf("include: %+v", got)
	}
	if err := svc.cancelUnqueuedEscrowPendingV2(context.Background(), owner, b.OperationID); !errors.Is(err, errEscrowIntentTerminal) {
		t.Fatalf("included cancellation: %v", err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM local_fuzz_escrow_reservations`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("included reservation released: %d %v", n, err)
	}
}

func TestEscrowPendingCancelFailureRollsBack(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "cancel-atomic.db", owner)
	setAccountUnits(t, db, owner, 10*UnitsPerHMC)
	ctx := context.Background()
	b := escrowv2.Body{OperationID: "cancel-atomic", Open: escrowV2TermsFromLegacy(reservationTestBody("cancel-atomic", owner))}
	if _, err := svc.admitEscrowPendingV2(ctx, owner, b, testEscrowPendingWork(b.Open.CampaignID)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER fail_release BEFORE DELETE ON local_fuzz_escrow_reservations BEGIN SELECT RAISE(ABORT,'injected release failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := svc.cancelUnqueuedEscrowPendingV2(ctx, owner, b.OperationID); err == nil {
		t.Fatal("release failure hidden")
	}
	for table, want := range map[string]string{"local_fuzz_escrow_pending_owners": "unqueued", "local_fuzz_escrow_intents": "pending"} {
		var state string
		if err := db.QueryRow(`SELECT state FROM `+table+` WHERE campaign_id=?`, b.Open.CampaignID).Scan(&state); err != nil || state != want {
			t.Fatalf("%s partial cancel: %q %v", table, state, err)
		}
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM local_fuzz_escrow_reservations`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("reservation changed: %d %v", n, err)
	}
	if _, err := db.Exec(`DROP TRIGGER fail_release`); err != nil {
		t.Fatal(err)
	}
	if err := svc.cancelUnqueuedEscrowPendingV2(ctx, owner, b.OperationID); err != nil {
		t.Fatal(err)
	}
}

func TestEscrowPendingCancelRespectsCampaignReceiptTombstone(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "cancel-tombstone.db", owner)
	setAccountUnits(t, db, owner, 20*UnitsPerHMC)
	ctx := context.Background()
	b := escrowv2.Body{OperationID: "pending-a", Open: escrowV2TermsFromLegacy(reservationTestBody("same-campaign", owner))}
	if _, err := svc.admitEscrowPendingV2(ctx, owner, b, testEscrowPendingWork(b.Open.CampaignID)); err != nil {
		t.Fatal(err)
	}
	accepted := b
	accepted.OperationID = "included-b"
	if got := runEscrowV2Kernel(t, svc, 5, accepted); got.Outcome != "accepted" {
		t.Fatalf("include: %+v", got)
	}
	// Model legacy undo/removal, which does not erase the canonical accepted receipt.
	if _, err := db.Exec(`DELETE FROM fuzz_campaign_escrow WHERE campaign_id=?`, b.Open.CampaignID); err != nil {
		t.Fatal(err)
	}
	if err := svc.cancelUnqueuedEscrowPendingV2(ctx, owner, b.OperationID); !errors.Is(err, errEscrowIntentTerminal) {
		t.Fatalf("accepted campaign tombstone ignored: %v", err)
	}
	var state string
	if err := db.QueryRow(`SELECT state FROM local_fuzz_escrow_pending_owners WHERE operation_id=?`, b.OperationID).Scan(&state); err != nil || state != "unqueued" {
		t.Fatalf("state changed: %q %v", state, err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM local_fuzz_escrow_reservations WHERE campaign_id=?`, b.Open.CampaignID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("reservation released: %d %v", n, err)
	}
}

func TestEscrowPendingFencesOwnerlessHelpers(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "ownerless-fence.db", owner)
	setAccountUnits(t, db, owner, 30*UnitsPerHMC)
	ctx := context.Background()
	legacy := reservationTestBody("owner-bound", owner)
	b := escrowv2.Body{OperationID: "owner-bound-op", Open: escrowV2TermsFromLegacy(legacy)}
	first, err := svc.admitEscrowPendingV2(ctx, owner, b, testEscrowPendingWork(b.Open.CampaignID))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.reserveFuzzEscrowIntent(ctx, legacy); !errors.Is(err, errEscrowIntentConflict) {
		t.Fatalf("ownerless reserve: %v", err)
	}
	if err := svc.cancelFuzzEscrowIntent(ctx, legacy.CampaignID); !errors.Is(err, errEscrowIntentConflict) {
		t.Fatalf("ownerless cancel: %v", err)
	}
	retry, err := svc.admitEscrowPendingV2(ctx, owner, b, testEscrowPendingWork(b.Open.CampaignID))
	if err != nil || retry != first {
		t.Fatalf("retry changed: %+v %v", retry, err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM local_fuzz_escrow_reservations`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("reservation changed: %d %v", n, err)
	}
	old := reservationTestBody("old-ownerless", owner)
	if _, err := svc.reserveFuzzEscrowIntent(ctx, old); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.admitEscrowPendingV2(ctx, owner, escrowv2.Body{OperationID: "adopt-old", Open: escrowV2TermsFromLegacy(old)}, testEscrowPendingWork(b.Open.CampaignID)); !errors.Is(err, errEscrowIntentConflict) {
		t.Fatalf("silent legacy adoption: %v", err)
	}
	if err := svc.cancelFuzzEscrowIntent(ctx, old.CampaignID); err != nil {
		t.Fatal(err)
	}
	if err := svc.cancelUnqueuedEscrowPendingV2(ctx, owner, b.OperationID); err != nil {
		t.Fatal(err)
	}
}
