package chain

import (
	"context"
	"hackme/api/escrowv2"
	"testing"
)

func TestEscrowReconcileReceiptLifecycle(t *testing.T) {
	for _, accepted := range []bool{false, true} {
		name := "rejected"
		if accepted {
			name = "accepted"
		}
		t.Run(name, func(t *testing.T) {
			const owner = "HMC-1111111111111111"
			svc, db := openChainDB(t, name+".db", owner)
			setAccountUnits(t, db, owner, 20*UnitsPerHMC)
			ctx := context.Background()
			b := admitDeliveryTestBody(t, svc, owner, "reconcile-op", "reconcile-campaign")
			if _, err := svc.queueEscrowPendingV2(ctx, owner, b.OperationID); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.selectEscrowPendingV2(ctx, b.OperationID, "candidate"); err != nil {
				t.Fatal(err)
			}
			if state, err := svc.reconcileEscrowPendingV2(ctx, b.OperationID); err != nil || state != "selected" {
				t.Fatalf("missing receipt: %s %v", state, err)
			}
			if n := reservationCount(t, db, b.Open.CampaignID); n != 1 {
				t.Fatalf("missing receipt released %d", n)
			}
			if !accepted {
				setAccountUnits(t, db, owner, 0)
			}
			result := runEscrowV2Kernel(t, svc, 5, b)
			wantOutcome, wantState, wantRows := "insufficient_balance", "rejected", 0
			if accepted {
				wantOutcome, wantState, wantRows = "accepted", "accepted_pending_projection", 1
			}
			if result.Outcome != wantOutcome {
				t.Fatalf("outcome %+v", result)
			}
			before := escrowV2CanonicalSnapshot(t, svc)
			for i := 0; i < 2; i++ {
				// Fresh Service models process-local state loss; migration tests cover reopen.
				state, err := New(db).reconcileEscrowPendingV2(ctx, b.OperationID)
				if err != nil || state != wantState {
					t.Fatalf("reconcile %s %v", state, err)
				}
				if n := reservationCount(t, db, b.Open.CampaignID); n != wantRows {
					t.Fatalf("resources %d", n)
				}
			}
			retry, err := svc.admitEscrowPendingV2(ctx, owner, b, testEscrowPendingWork(b.Open.CampaignID))
			if err != nil || retry.State != wantState {
				t.Fatalf("status %+v %v", retry, err)
			}
			if _, err := svc.queueEscrowPendingV2(ctx, owner, b.OperationID); err == nil {
				t.Fatal("requeued terminal receipt")
			}
			if err := svc.cancelQueuedEscrowPendingV2(ctx, owner, b.OperationID); err == nil {
				t.Fatal("cancelled terminal receipt")
			}
			if escrowV2CanonicalSnapshot(t, svc) != before {
				t.Fatal("reconcile changed canonical state")
			}
		})
	}
}

func TestEscrowReconcileFailureRollsBack(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "reconcile-fault.db", owner)
	setAccountUnits(t, db, owner, 20*UnitsPerHMC)
	ctx := context.Background()
	b := admitDeliveryTestBody(t, svc, owner, "fault-op", "fault-campaign")
	if _, err := svc.queueEscrowPendingV2(ctx, owner, b.OperationID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.selectEscrowPendingV2(ctx, b.OperationID, "candidate"); err != nil {
		t.Fatal(err)
	}
	setAccountUnits(t, db, owner, 0)
	if got := runEscrowV2Kernel(t, svc, 5, b); got.Outcome != "insufficient_balance" {
		t.Fatalf("receipt %+v", got)
	}
	if _, err := db.Exec(`CREATE TRIGGER fail_reconcile BEFORE INSERT ON local_fuzz_escrow_reconciliation BEGIN SELECT RAISE(ABORT,'journal failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.reconcileEscrowPendingV2(ctx, b.OperationID); err == nil {
		t.Fatal("fault hidden")
	}
	if n := reservationCount(t, db, b.Open.CampaignID); n != 1 {
		t.Fatalf("resources lost: %d", n)
	}
	if state, _, ok := deliveryRow(t, db, b.OperationID); !ok || state != "selected" {
		t.Fatal("selection lost")
	}
	var state string
	if err := db.QueryRow(`SELECT state FROM local_fuzz_escrow_intents WHERE campaign_id=?`, b.Open.CampaignID).Scan(&state); err != nil || state != "pending" {
		t.Fatalf("intent %s %v", state, err)
	}
	if _, err := db.Exec(`DROP TRIGGER fail_reconcile`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.reconcileEscrowPendingV2(ctx, b.OperationID); err != nil {
		t.Fatal(err)
	}
}

func TestEscrowReconcileFailsClosedOnReceiptMismatch(t *testing.T) {
	for _, mutation := range []string{
		`UPDATE fuzz_escrow_open_receipts SET body_hash='wrong'`,
		`UPDATE fuzz_escrow_open_receipts SET campaign_id='wrong'`,
		`UPDATE fuzz_escrow_open_receipts SET outcome='unknown_future_code'`,
	} {
		t.Run(mutation, func(t *testing.T) {
			const owner = "HMC-1111111111111111"
			svc, db := openChainDB(t, "mismatch.db", owner)
			setAccountUnits(t, db, owner, 20*UnitsPerHMC)
			ctx := context.Background()
			b := admitDeliveryTestBody(t, svc, owner, "mismatch-op", "mismatch-campaign")
			if _, err := svc.queueEscrowPendingV2(ctx, owner, b.OperationID); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.selectEscrowPendingV2(ctx, b.OperationID, "candidate"); err != nil {
				t.Fatal(err)
			}
			setAccountUnits(t, db, owner, 0)
			if got := runEscrowV2Kernel(t, svc, 5, b); got.Outcome != "insufficient_balance" {
				t.Fatal(got)
			}
			if _, err := db.Exec(mutation); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.reconcileEscrowPendingV2(ctx, b.OperationID); err == nil {
				t.Fatal("bad receipt released request")
			}
			if n := reservationCount(t, db, b.Open.CampaignID); n != 1 {
				t.Fatal("reservation released")
			}
		})
	}
}

func TestEscrowReconcileOtherAcceptedCampaignRetainsReservation(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "other-accepted.db", owner)
	setAccountUnits(t, db, owner, 30*UnitsPerHMC)
	ctx := context.Background()
	b := admitDeliveryTestBody(t, svc, owner, "local-op", "shared-campaign")
	if _, err := svc.queueEscrowPendingV2(ctx, owner, b.OperationID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.selectEscrowPendingV2(ctx, b.OperationID, "candidate"); err != nil {
		t.Fatal(err)
	}
	other := b
	other.OperationID = "other-op"
	if got := runEscrowV2Kernel(t, svc, 5, other); got.Outcome != "accepted" {
		t.Fatal(got)
	}
	if got := runEscrowV2Kernel(t, svc, 6, b); got.Outcome != "campaign_conflict" {
		t.Fatal(got)
	}
	if _, err := db.Exec(`DELETE FROM fuzz_campaign_escrow WHERE campaign_id=?`, b.Open.CampaignID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.reconcileEscrowPendingV2(ctx, b.OperationID); err == nil {
		t.Fatal("accepted campaign tombstone ignored")
	}
	if n := reservationCount(t, db, b.Open.CampaignID); n != 1 {
		t.Fatal("reservation released")
	}
}

func TestEscrowReconcileTenantSUPResources(t *testing.T) {
	for _, accepted := range []bool{false, true} {
		name := "rejected"
		if accepted {
			name = "accepted"
		}
		t.Run(name, func(t *testing.T) {
			const owner = "HMC-aaaaaaaaaaaaaaaa"
			svc, db := openChainDB(t, "tenant-sup.db", owner)
			setAccountUnits(t, db, DevFeeAddress, 30*UnitsPerHMC)
			if _, err := db.Exec(`INSERT INTO orders_prepaid(address,balance_units,updated_at) VALUES(?,?,1)`, owner, 30*UnitsPerHMC); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`UPDATE accounts SET balance_sup_units=100 WHERE address=?`, DevFeeAddress); err != nil {
				t.Fatal(err)
			}
			legacy := reservationTestBody("tenant-sup", DevFeeAddress)
			legacy.PayerAddress = owner
			legacy.FeeAsset = FeeAssetSUP
			legacy.FeeBurnUnits = 1
			legacy.FeeSUPUnits = SUPFeeRateToHMCFee
			b := escrowv2.Body{OperationID: "tenant-sup-op", Open: escrowV2TermsFromLegacy(legacy)}
			ctx := context.Background()
			if _, err := svc.admitEscrowPendingV2(ctx, owner, b, testEscrowPendingWork(b.Open.CampaignID)); err != nil {
				t.Fatal(err)
			}
			if n := reservationCount(t, db, b.Open.CampaignID); n != 3 {
				t.Fatalf("resources %d", n)
			}
			if !accepted {
				setAccountUnits(t, db, DevFeeAddress, 0)
			}
			got := runEscrowV2Kernel(t, svc, 5, b)
			want, wantRows := "rejected", 0
			if accepted {
				want, wantRows = "accepted_pending_projection", 3
				if got.Outcome != "accepted" {
					t.Fatal(got)
				}
			} else if got.Outcome != "insufficient_balance" {
				t.Fatal(got)
			}
			before := escrowV2CanonicalSnapshot(t, svc)
			if state, err := svc.reconcileEscrowPendingV2(ctx, b.OperationID); err != nil || state != want {
				t.Fatalf("%s %v", state, err)
			}
			if n := reservationCount(t, db, b.Open.CampaignID); n != wantRows {
				t.Fatalf("resources %d", n)
			}
			units, err := svc.GetOrdersPrepaidUnits(ctx, owner)
			if err != nil || units != 30*UnitsPerHMC {
				t.Fatalf("prepaid changed %d %v", units, err)
			}
			if escrowV2CanonicalSnapshot(t, svc) != before {
				t.Fatal("canonical mutation")
			}
		})
	}
}

func TestEscrowReconcileConcurrentRetries(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "concurrent-reconcile.db", owner)
	setAccountUnits(t, db, owner, 20*UnitsPerHMC)
	ctx := context.Background()
	b := admitDeliveryTestBody(t, svc, owner, "concurrent-op", "concurrent-campaign")
	setAccountUnits(t, db, owner, 0)
	if got := runEscrowV2Kernel(t, svc, 5, b); got.Outcome != "insufficient_balance" {
		t.Fatal(got)
	}
	start := make(chan struct{})
	results := make(chan error, 4)
	for i := 0; i < 4; i++ {
		go func() { <-start; _, err := New(db).reconcileEscrowPendingV2(ctx, b.OperationID); results <- err }()
	}
	close(start)
	for i := 0; i < 4; i++ {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM local_fuzz_escrow_reconciliation WHERE operation_id=?`, b.OperationID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("journal count %d %v", n, err)
	}
	if n := reservationCount(t, db, b.Open.CampaignID); n != 0 {
		t.Fatalf("reservation count %d", n)
	}
}

func TestEscrowReconcileCorruptResourcesFailClosed(t *testing.T) {
	for _, mutation := range []string{
		`DELETE FROM local_fuzz_escrow_reservations`,
		`UPDATE local_fuzz_escrow_reservations SET units=units+1`,
		`UPDATE local_fuzz_escrow_reservations SET address='HMC-2222222222222222'`,
		`INSERT INTO local_fuzz_escrow_reservations VALUES('corrupt-campaign','sup','HMC-1111111111111111',1)`,
		`UPDATE local_fuzz_escrow_intents SET state='cancelled'`,
		`UPDATE local_fuzz_escrow_intents SET body_hash='wrong'`,
	} {
		t.Run(mutation, func(t *testing.T) {
			const owner = "HMC-1111111111111111"
			svc, db := openChainDB(t, "corrupt.db", owner)
			setAccountUnits(t, db, owner, 20*UnitsPerHMC)
			ctx := context.Background()
			b := admitDeliveryTestBody(t, svc, owner, "corrupt-op", "corrupt-campaign")
			if _, err := svc.queueEscrowPendingV2(ctx, owner, b.OperationID); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.selectEscrowPendingV2(ctx, b.OperationID, "candidate"); err != nil {
				t.Fatal(err)
			}
			setAccountUnits(t, db, owner, 0)
			if got := runEscrowV2Kernel(t, svc, 5, b); got.Outcome != "insufficient_balance" {
				t.Fatal(got)
			}
			if _, err := db.Exec(mutation); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.reconcileEscrowPendingV2(ctx, b.OperationID); err == nil {
				t.Fatal("corrupt lifecycle reconciled")
			}
			var n int
			if err := db.QueryRow(`SELECT COUNT(*) FROM local_fuzz_escrow_reconciliation`).Scan(&n); err != nil || n != 0 {
				t.Fatalf("journal written %d %v", n, err)
			}
			if state, _, ok := deliveryRow(t, db, b.OperationID); !ok || state != "selected" {
				t.Fatal("selection changed")
			}
		})
	}
}

func TestEscrowReconcileSilentReleaseFailureRollsBack(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "silent-release.db", owner)
	setAccountUnits(t, db, owner, 20*UnitsPerHMC)
	ctx := context.Background()
	b := admitDeliveryTestBody(t, svc, owner, "silent-op", "silent-campaign")
	setAccountUnits(t, db, owner, 0)
	if got := runEscrowV2Kernel(t, svc, 5, b); got.Outcome != "insufficient_balance" {
		t.Fatal(got)
	}
	if _, err := db.Exec(`CREATE TRIGGER ignore_release BEFORE DELETE ON local_fuzz_escrow_reservations BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.reconcileEscrowPendingV2(ctx, b.OperationID); err == nil {
		t.Fatal("silent release failure journalled")
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM local_fuzz_escrow_reconciliation`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("journal %d %v", n, err)
	}
	var state string
	if err := db.QueryRow(`SELECT state FROM local_fuzz_escrow_intents WHERE campaign_id=?`, b.Open.CampaignID).Scan(&state); err != nil || state != "pending" {
		t.Fatalf("intent %s %v", state, err)
	}
}

func TestEscrowReconcileMissingReceiptWithJournalFailsClosed(t *testing.T) {
	for _, accepted := range []bool{false, true} {
		name := "rejected"
		if accepted {
			name = "accepted"
		}
		t.Run(name, func(t *testing.T) {
			const owner = "HMC-1111111111111111"
			svc, db := openChainDB(t, "orphan-journal.db", owner)
			setAccountUnits(t, db, owner, 20*UnitsPerHMC)
			ctx := context.Background()
			b := admitDeliveryTestBody(t, svc, owner, "orphan-op", "orphan-campaign")
			if !accepted {
				setAccountUnits(t, db, owner, 0)
			}
			got := runEscrowV2Kernel(t, svc, 5, b)
			if accepted && got.Outcome != "accepted" {
				t.Fatal(got)
			}
			if !accepted && got.Outcome != "insufficient_balance" {
				t.Fatal(got)
			}
			if _, err := svc.reconcileEscrowPendingV2(ctx, b.OperationID); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`DELETE FROM fuzz_escrow_open_receipts WHERE operation_id=?`, b.OperationID); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.reconcileEscrowPendingV2(ctx, b.OperationID); err == nil {
				t.Fatal("trusted orphan journal")
			}
			if _, err := svc.admitEscrowPendingV2(ctx, owner, b, testEscrowPendingWork(b.Open.CampaignID)); err == nil {
				t.Fatal("admission trusted orphan journal")
			}
		})
	}
}

func TestEscrowReconcileIgnoredJournalInsertRollsBack(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "ignored-journal.db", owner)
	setAccountUnits(t, db, owner, 20*UnitsPerHMC)
	ctx := context.Background()
	b := admitDeliveryTestBody(t, svc, owner, "ignored-op", "ignored-campaign")
	if _, err := svc.queueEscrowPendingV2(ctx, owner, b.OperationID); err != nil {
		t.Fatal(err)
	}
	setAccountUnits(t, db, owner, 0)
	if got := runEscrowV2Kernel(t, svc, 5, b); got.Outcome != "insufficient_balance" {
		t.Fatal(got)
	}
	if _, err := db.Exec(`CREATE TRIGGER ignore_journal BEFORE INSERT ON local_fuzz_escrow_reconciliation BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.reconcileEscrowPendingV2(ctx, b.OperationID); err == nil {
		t.Fatal("ignored INSERT committed release")
	}
	if n := reservationCount(t, db, b.Open.CampaignID); n != 1 {
		t.Fatal("reservation lost")
	}
	if state, _, ok := deliveryRow(t, db, b.OperationID); !ok || state != "queued" {
		t.Fatal("delivery lost")
	}
	var state string
	if err := db.QueryRow(`SELECT state FROM local_fuzz_escrow_intents WHERE campaign_id=?`, b.Open.CampaignID).Scan(&state); err != nil || state != "pending" {
		t.Fatalf("intent %s %v", state, err)
	}
	if _, err := db.Exec(`DROP TRIGGER ignore_journal`); err != nil {
		t.Fatal(err)
	}
	if state, err := svc.reconcileEscrowPendingV2(ctx, b.OperationID); err != nil || state != "rejected" {
		t.Fatalf("retry %s %v", state, err)
	}
}
