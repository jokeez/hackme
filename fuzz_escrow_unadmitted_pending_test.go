package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"hackme/internal/chain"
	"hackme/internal/store"
)

func TestCancelUnadmittedPendingEscrowReleasesStuckCreate(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "unadmitted.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := chain.New(db)
	if _, _, err := svc.InitGenesis(ctx, "HMC-1111111111111111"); err != nil {
		t.Fatal(err)
	}
	const camp = "pending-unadmitted"
	if _, err := db.ExecContext(ctx,
		`INSERT INTO fuzz_campaigns
		 (id, campaign_type, status, title, description, owner_ref, task_id, target_ref, budget_runs, budget_seconds, config_json, summary_json, report_token_hash, report_token_issued_at, created_at, started_at, completed_at)
		 VALUES (?, 'hunt', 'pending_escrow', 't', '', 'HMC-1111111111111111', '', 'lua', 32, 86400, '{}', '{}', '', 0, ?, 0, 0)`,
		camp, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	a := &app{db: db, chain: svc}
	if !a.cancelUnadmittedPendingEscrow(ctx, camp) {
		t.Fatal("unadmitted pending create stayed locked")
	}
	var status string
	if err := db.QueryRowContext(ctx, `SELECT status FROM fuzz_campaigns WHERE id=?`, camp).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "cancelled" {
		t.Fatalf("status=%q", status)
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	const camp2 = "pending-delete"
	if _, err := db.ExecContext(ctx,
		`INSERT INTO fuzz_campaigns
		 (id, campaign_type, status, title, description, owner_ref, task_id, target_ref, budget_runs, budget_seconds, config_json, summary_json, report_token_hash, report_token_issued_at, created_at, started_at, completed_at)
		 VALUES (?, 'hunt', 'pending_escrow', 't', '', '', '', '', 8, 3600, '{}', '{}', '', 0, 1, 0, 0)`,
		camp2); err != nil {
		t.Fatal(err)
	}
	a.dropUnstartedEscrowV2Campaign(cancelled, camp2)
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_campaigns WHERE id=?`, camp2).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("cancelled request context left the unstarted campaign row")
	}

	const camp3 = "pending-admitted"
	if _, err := db.ExecContext(ctx,
		`INSERT INTO fuzz_campaigns
		 (id, campaign_type, status, title, description, owner_ref, task_id, target_ref, budget_runs, budget_seconds, config_json, summary_json, report_token_hash, report_token_issued_at, created_at, started_at, completed_at)
		 VALUES (?, 'hunt', 'pending_escrow', 't', '', 'HMC-1111111111111111', '', 'lua', 32, 86400, '{}', '{}', '', 0, 1, 0, 0)`,
		camp3); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO local_fuzz_escrow_intents(campaign_id, body_hash, body_json, state) VALUES(?,?,?,?)`,
		camp3, "intent-hash", "{}", "pending"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO local_fuzz_escrow_pending_owners(operation_id, campaign_id, owner_address, body_hash, body_json, state)
		 VALUES(?,?,?,?,?,?)`,
		camp3, camp3, "HMC-1111111111111111", "body-hash", "{}", "unqueued"); err != nil {
		t.Fatal(err)
	}
	if a.cancelUnadmittedPendingEscrow(ctx, camp3) {
		t.Fatal("admitted pending create was cancelled as if it had no reservation")
	}
	a.dropUnstartedEscrowV2Campaign(cancelled, camp3)
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_campaigns WHERE id=?`, camp3).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("admitted pending campaign row was deleted")
	}
}
