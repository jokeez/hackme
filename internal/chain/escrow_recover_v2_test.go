package chain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"hackme/internal/store"
)

func insertCommittedOmitBlock(t *testing.T, db *sql.DB, height uint64) {
	t.Helper()
	raw := fmt.Sprintf(`{"index":%d}`, height)
	if _, err := db.Exec(`INSERT INTO blocks(block_index, hash, prev_hash, json) VALUES (?, ?, ?, ?)`,
		height, fmt.Sprintf("omit-%d", height), "prev", raw); err != nil {
		t.Fatal(err)
	}
}

func TestEscrowRecoverLocalAfterSnapshotRestore(t *testing.T) {
	const owner = "HMC-1111111111111111"
	hub, hubDB := openChainDB(t, "recover-hub.db", owner)
	setAccountUnits(t, hubDB, owner, 40*UnitsPerHMC)
	ctx := context.Background()

	accepted := admitDeliveryTestBody(t, hub, owner, "recover-accept-op", "recover-accept-camp")
	if _, err := hub.queueEscrowPendingV2(ctx, owner, accepted.OperationID); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.selectEscrowPendingV2(ctx, accepted.OperationID, "sel-accept"); err != nil {
		t.Fatal(err)
	}
	if got := runEscrowV2Kernel(t, hub, 5, accepted); got.Outcome != "accepted" {
		t.Fatalf("include %+v", got)
	}

	omitted := admitDeliveryTestBody(t, hub, owner, "recover-omit-op", "recover-omit-camp")
	if _, err := hub.queueEscrowPendingV2(ctx, owner, omitted.OperationID); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.selectEscrowPendingV2(ctx, omitted.OperationID, "sel-omit"); err != nil {
		t.Fatal(err)
	}

	snapshot := filepath.Join(t.TempDir(), "recover-snapshot.db")
	if _, err := hubDB.ExecContext(ctx, `VACUUM INTO ?`, snapshot); err != nil {
		t.Fatal(err)
	}
	beforeCanon := escrowV2CanonicalSnapshot(t, hub)

	advanced, err := hub.recoverEscrowLocalV2(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if advanced[accepted.OperationID] != "dispatch_pending" {
		t.Fatalf("hub recover accepted: %+v", advanced)
	}
	if advanced[omitted.OperationID] != "selected" {
		t.Fatalf("hub must retain selected omission candidate: %+v", advanced)
	}
	if state, err := hub.ackEscrowDispatchV2(ctx, accepted.OperationID, "hub-ack"); err != nil || state != "dispatched" {
		t.Fatalf("hub ack: %s %v", state, err)
	}
	if escrowV2CanonicalSnapshot(t, hub) != beforeCanon {
		t.Fatal("local recovery mutated canonical escrow/receipt/SUP")
	}

	restoredDB, err := store.Open(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	defer restoredDB.Close()
	restored := New(restoredDB)
	var integrity string
	if err := restoredDB.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("integrity %q %v", integrity, err)
	}
	if escrowV2CanonicalSnapshot(t, restored) != beforeCanon {
		t.Fatal("snapshot canonical drifted")
	}
	if state, key, ok := deliveryRow(t, restoredDB, accepted.OperationID); !ok || state != "selected" || key != "sel-accept" {
		t.Fatalf("snapshot lost selection: %s %s %v", state, key, ok)
	}
	if n := economyPoolCount(t, restoredDB); n != 0 {
		t.Fatalf("snapshot invented pool rows: %d", n)
	}

	got, err := restored.recoverEscrowLocalV2(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got[accepted.OperationID] != "dispatch_pending" {
		t.Fatalf("restored recover: %+v", got)
	}
	if got[omitted.OperationID] != "selected" {
		t.Fatalf("restored must not invent omission: %+v", got)
	}
	if reservationCount(t, restoredDB, omitted.Open.CampaignID) == 0 {
		t.Fatal("recover released selected omission candidate")
	}
	if st, err := restored.queueEscrowPendingV2(ctx, owner, omitted.OperationID); err != nil || st.State != "selected" {
		t.Fatalf("queue must not downgrade selected after recover: %+v %v", st, err)
	}
	if err := restored.cancelQueuedEscrowPendingV2(ctx, owner, omitted.OperationID); !errors.Is(err, errEscrowPendingSelected) {
		t.Fatalf("selected cancel after recover: %v", err)
	}
	// Recovery never ACKs; campaign stays launch-locked until an external token.
	if state, err := restored.ackEscrowDispatchV2(ctx, accepted.OperationID, "restored-ack"); err != nil || state != "dispatched" {
		t.Fatalf("manual ack after recover: %s %v", state, err)
	}
	if escrowV2CanonicalSnapshot(t, restored) != beforeCanon {
		t.Fatal("restored recovery mutated canonical state")
	}
}

func TestEscrowRecoverDoesNotRefundOrRequeueBlindly(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "recover-no-refund.db", owner)
	setAccountUnits(t, db, owner, 20*UnitsPerHMC)
	ctx := context.Background()
	b := admitDeliveryTestBody(t, svc, owner, "norefund-op", "norefund-camp")
	if _, err := svc.queueEscrowPendingV2(ctx, owner, b.OperationID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.selectEscrowPendingV2(ctx, b.OperationID, "sel"); err != nil {
		t.Fatal(err)
	}
	before := escrowV2CanonicalSnapshot(t, svc)
	beforeBal := accountUnits(t, db, owner)
	got, err := svc.recoverEscrowLocalV2(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got[b.OperationID] != "selected" {
		t.Fatalf("recover without receipt: %+v", got)
	}
	if accountUnits(t, db, owner) != beforeBal {
		t.Fatal("recover refunded canonical balance without a receipt")
	}
	if reservationCount(t, db, b.Open.CampaignID) == 0 {
		t.Fatal("recover released reservation without receipt")
	}
	if escrowV2CanonicalSnapshot(t, svc) != before {
		t.Fatal("recover mutated canonical state")
	}
}

func TestEscrowSelectedOmissionRelease(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "omission-release.db", owner)
	setAccountUnits(t, db, owner, 20*UnitsPerHMC)
	ctx := context.Background()
	b := admitDeliveryTestBody(t, svc, owner, "omit-op", "omit-camp")
	if _, err := svc.queueEscrowPendingV2(ctx, owner, b.OperationID); err != nil {
		t.Fatal(err)
	}
	key := escrowOpenV2SelectionKey(9)
	if _, err := svc.selectEscrowPendingV2(ctx, b.OperationID, key); err != nil {
		t.Fatal(err)
	}
	before := escrowV2CanonicalSnapshot(t, svc)

	if _, err := svc.releaseEscrowSelectedOmissionV2(ctx, b.OperationID, "wrong", 9); !errors.Is(err, errEscrowPendingSelected) {
		t.Fatalf("wrong key: %v", err)
	}
	if _, err := svc.releaseEscrowSelectedOmissionV2(ctx, b.OperationID, key, 0); err == nil {
		t.Fatal("height 0 accepted")
	}
	if _, err := svc.releaseEscrowSelectedOmissionV2(ctx, b.OperationID, key, 9); err == nil {
		t.Fatal("omission released before the selected height was committed")
	}
	if reservationCount(t, db, b.Open.CampaignID) == 0 {
		t.Fatal("uncommitted omission cleared reservations")
	}
	insertCommittedOmitBlock(t, db, 9)
	if state, err := svc.releaseEscrowSelectedOmissionV2(ctx, b.OperationID, key, 9); err != nil || state != "omitted" {
		t.Fatalf("omit: %s %v", state, err)
	}
	if reservationCount(t, db, b.Open.CampaignID) != 0 {
		t.Fatal("omission left reservations")
	}
	if _, _, ok := deliveryRow(t, db, b.OperationID); ok {
		t.Fatal("omission left delivery row")
	}
	if again, err := New(db).releaseEscrowSelectedOmissionV2(ctx, b.OperationID, key, 9); err != nil || again != "omitted" {
		t.Fatalf("omit replay: %s %v", again, err)
	}
	if _, err := svc.releaseEscrowSelectedOmissionV2(ctx, b.OperationID, key, 10); err == nil {
		t.Fatal("height rewrite accepted")
	}
	if escrowV2CanonicalSnapshot(t, svc) != before {
		t.Fatal("omission mutated canonical state")
	}

	// Status reporting must expose omitted without inventing a receipt join.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := lockEscrowIntentStore(ctx, tx); err != nil {
		t.Fatal(err)
	}
	state, err := escrowPendingDeliveryState(ctx, tx, b.OperationID, "unqueued")
	if err != nil || state != "omitted" {
		t.Fatalf("delivery state: %s %v", state, err)
	}
}

func TestEscrowSelectedOmissionRefusesCustomKey(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "omission-custom-key.db", owner)
	setAccountUnits(t, db, owner, 20*UnitsPerHMC)
	ctx := context.Background()
	b := admitDeliveryTestBody(t, svc, owner, "omit-custom-op", "omit-custom-camp")
	if _, err := svc.queueEscrowPendingV2(ctx, owner, b.OperationID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.selectEscrowPendingV2(ctx, b.OperationID, "candidate"); err != nil {
		t.Fatal(err)
	}
	insertCommittedOmitBlock(t, db, 9)
	if _, err := svc.releaseEscrowSelectedOmissionV2(ctx, b.OperationID, "candidate", 9); err == nil {
		t.Fatal("custom selection key released a hold")
	}
	if reservationCount(t, db, b.Open.CampaignID) == 0 {
		t.Fatal("custom key omission cleared reservations")
	}
}

func TestEscrowSelectedOmissionRefusesReceiptedBody(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "omission-receipted.db", owner)
	setAccountUnits(t, db, owner, 20*UnitsPerHMC)
	ctx := context.Background()
	b := admitDeliveryTestBody(t, svc, owner, "omit-receipt-op", "omit-receipt-camp")
	if _, err := svc.queueEscrowPendingV2(ctx, owner, b.OperationID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.selectEscrowPendingV2(ctx, b.OperationID, "candidate"); err != nil {
		t.Fatal(err)
	}
	if got := runEscrowV2Kernel(t, svc, 5, b); got.Outcome != "accepted" {
		t.Fatalf("include %+v", got)
	}
	if _, err := svc.releaseEscrowSelectedOmissionV2(ctx, b.OperationID, "candidate", 5); err == nil {
		t.Fatal("omission released a receipted body")
	}
	if reservationCount(t, db, b.Open.CampaignID) == 0 {
		t.Fatal("failed omission cleared reservations")
	}
}
