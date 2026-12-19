package chain

import (
	"context"
	"errors"
	"testing"
)

func TestEscrowDispatchEnqueueAfterProjection(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db, b := projectAcceptedSetup(t, "disp-wallet", owner, false)
	ctx := context.Background()
	if _, err := svc.projectEscrowAcceptedV2(ctx, b.OperationID); err != nil {
		t.Fatal(err)
	}
	state, err := svc.enqueueEscrowDispatchV2(ctx, b.OperationID)
	if err != nil || state != "dispatch_pending" {
		t.Fatalf("enqueue: %s %v", state, err)
	}
	var status, key string
	if err := db.QueryRow(`SELECT status,dispatch_key FROM local_fuzz_escrow_dispatch_outbox WHERE operation_id=?`, b.OperationID).Scan(&status, &key); err != nil || status != "pending" || key == "" {
		t.Fatalf("outbox %s %q %v", status, key, err)
	}
	var campStatus string
	if err := db.QueryRow(`SELECT status FROM fuzz_campaigns WHERE id=?`, b.Open.CampaignID).Scan(&campStatus); err != nil || campStatus != escrowCampaignAwaitingLaunch {
		t.Fatalf("campaign unlocked early: %q %v", campStatus, err)
	}
	if again, err := New(db).enqueueEscrowDispatchV2(ctx, b.OperationID); err != nil || again != "dispatch_pending" {
		t.Fatalf("idempotent enqueue: %s %v", again, err)
	}
	retry, err := svc.admitEscrowPendingV2(ctx, owner, b, testEscrowPendingWork(b.Open.CampaignID))
	if err != nil || retry.State != "dispatch_pending" {
		t.Fatalf("admit %+v %v", retry, err)
	}
}

func TestEscrowDispatchAckUnlocksOnce(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db, b := projectAcceptedSetup(t, "disp-ack", owner, false)
	ctx := context.Background()
	if _, err := svc.projectEscrowAcceptedV2(ctx, b.OperationID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.enqueueEscrowDispatchV2(ctx, b.OperationID); err != nil {
		t.Fatal(err)
	}
	state, err := svc.ackEscrowDispatchV2(ctx, b.OperationID, "coord-ack-1")
	if err != nil || state != "dispatched" {
		t.Fatalf("ack: %s %v", state, err)
	}
	var campStatus string
	if err := db.QueryRow(`SELECT status FROM fuzz_campaigns WHERE id=?`, b.Open.CampaignID).Scan(&campStatus); err != nil || campStatus != "planned" {
		t.Fatalf("unlock: %q %v", campStatus, err)
	}
	if again, err := New(db).ackEscrowDispatchV2(ctx, b.OperationID, "coord-ack-1"); err != nil || again != "dispatched" {
		t.Fatalf("idempotent ack: %s %v", again, err)
	}
	if _, err := svc.ackEscrowDispatchV2(ctx, b.OperationID, "other-token"); !errors.Is(err, errEscrowDispatchAck) {
		t.Fatalf("foreign ack: %v", err)
	}
	retry, err := svc.admitEscrowPendingV2(ctx, owner, b, testEscrowPendingWork(b.Open.CampaignID))
	if err != nil || retry.State != "dispatched" {
		t.Fatalf("admit %+v %v", retry, err)
	}
	if enq, err := svc.enqueueEscrowDispatchV2(ctx, b.OperationID); err != nil || enq != "dispatched" {
		t.Fatalf("enqueue after ack: %s %v", enq, err)
	}
}

func TestEscrowDispatchAckDrainsCancelledCampaign(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db, b := projectAcceptedSetup(t, "disp-cancel", owner, false)
	ctx := context.Background()
	if _, err := svc.projectEscrowAcceptedV2(ctx, b.OperationID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.enqueueEscrowDispatchV2(ctx, b.OperationID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE fuzz_campaigns SET status='cancelled' WHERE id=?`, b.Open.CampaignID); err != nil {
		t.Fatal(err)
	}
	state, err := svc.ackEscrowDispatchV2(ctx, b.OperationID, "coord-ack-cancel")
	if err != nil || state != "dispatched" {
		t.Fatalf("terminal ack: %s %v", state, err)
	}
	var outbox, camp string
	if err := db.QueryRow(`SELECT status FROM local_fuzz_escrow_dispatch_outbox WHERE operation_id=?`, b.OperationID).Scan(&outbox); err != nil || outbox != "acked" {
		t.Fatalf("outbox %s %v", outbox, err)
	}
	if err := db.QueryRow(`SELECT status FROM fuzz_campaigns WHERE id=?`, b.Open.CampaignID).Scan(&camp); err != nil || camp != "cancelled" {
		t.Fatalf("campaign relaunched: %s %v", camp, err)
	}
	if again, err := svc.ackEscrowDispatchV2(ctx, b.OperationID, "coord-ack-cancel"); err != nil || again != "dispatched" {
		t.Fatalf("replay terminal ack: %s %v", again, err)
	}
}

func TestEscrowDispatchRequiresProjection(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, _, b := projectAcceptedSetup(t, "disp-early", owner, false)
	ctx := context.Background()
	if _, err := svc.enqueueEscrowDispatchV2(ctx, b.OperationID); err == nil {
		t.Fatal("enqueued before projection")
	}
	if _, err := svc.ackEscrowDispatchV2(ctx, b.OperationID, "tok"); err == nil {
		t.Fatal("acked before enqueue")
	}
}

func TestEscrowDispatchAckFaultRollsBack(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db, b := projectAcceptedSetup(t, "disp-fault", owner, false)
	ctx := context.Background()
	if _, err := svc.projectEscrowAcceptedV2(ctx, b.OperationID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.enqueueEscrowDispatchV2(ctx, b.OperationID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER fail_ack BEFORE UPDATE ON local_fuzz_escrow_dispatch_outbox BEGIN SELECT RAISE(ABORT,'ack failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ackEscrowDispatchV2(ctx, b.OperationID, "tok"); err == nil {
		t.Fatal("fault hidden")
	}
	var status, camp string
	if err := db.QueryRow(`SELECT status FROM local_fuzz_escrow_dispatch_outbox WHERE operation_id=?`, b.OperationID).Scan(&status); err != nil || status != "pending" {
		t.Fatalf("outbox %s %v", status, err)
	}
	if err := db.QueryRow(`SELECT status FROM fuzz_campaigns WHERE id=?`, b.Open.CampaignID).Scan(&camp); err != nil || camp != escrowCampaignAwaitingLaunch {
		t.Fatalf("campaign %s %v", camp, err)
	}
	if _, err := db.Exec(`DROP TRIGGER fail_ack`); err != nil {
		t.Fatal(err)
	}
	if state, err := svc.ackEscrowDispatchV2(ctx, b.OperationID, "tok"); err != nil || state != "dispatched" {
		t.Fatalf("recover: %s %v", state, err)
	}
}
