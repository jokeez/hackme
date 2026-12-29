package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"hackme/internal/chain"
	"hackme/internal/store"
)

func strandedPoolCoordinator(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/fuzz/pool/campaigns/progress":
			status := "completed"
			if r.URL.Query().Get("id") == "stranded-pool-running" {
				status = "running"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "id": r.URL.Query().Get("id"), "status": status,
				"runs_done": 8, "budget_runs": 8, "work_leased": 0, "native_pending": 0,
			})
		case "/api/fuzz/pool/settle/outbox":
			if r.URL.Query().Get("count") == "1" {
				_ = json.NewEncoder(w).Encode(map[string]any{"pending": 0})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
		case "/api/fuzz/pool/settle/outbox/ack":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestRetryStrandedPoolEscrowClosesCompletedCampaign(t *testing.T) {
	coord := strandedPoolCoordinator(t)
	defer coord.Close()

	t.Setenv("HACKME_POOL_COORDINATOR_URL", coord.URL)
	t.Setenv("HACKME_COORDINATOR_ADMIN_TOKEN", "coord-admin")
	t.Setenv("HACKME_ORDERS_PUBLISH_TOKEN", "publish-token")
	t.Setenv("HACKME_POOL_ORDERS_PUBLISH_TOKEN", "publish-token")
	t.Setenv("HACKME_ORDERS_PREPAID_HUB_SECRET", "hub-prepaid-secret-for-tests-only")
	t.Setenv("HACKME_ORDERS_HUB_URL", "")
	t.Setenv("HACKME_POOL_HUB_URL", "")
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", "")
	t.Setenv("HACKME_PUBLIC_AUTHORITY_BASE", "")
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "1")

	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "stranded-pool.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := chain.New(db)
	payer := "HMC-1111111111111111"
	if _, _, err := svc.InitGenesis(ctx, payer); err != nil {
		t.Fatal(err)
	}
	preFundMainEscrow(t, ctx, db, payer, 80)

	const closedCamp = "stranded-pool-done"
	const runningCamp = "stranded-pool-running"
	for _, row := range []struct {
		id, status string
	}{
		{closedCamp, "completed"},
		{runningCamp, "running"},
	} {
		if _, err := db.ExecContext(ctx,
			`INSERT INTO fuzz_campaigns
			 (id, campaign_type, status, title, description, owner_ref, task_id, target_ref, budget_runs, budget_seconds, config_json, summary_json, report_token_hash, report_token_issued_at, created_at, started_at, completed_at)
			 VALUES (?, 'hunt', ?, 't', '', '', '', '', 8, 3600, '{"pool_distributed":true}', '{}', '', 0, 1, 1, 2)`,
			row.id, row.status); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.OpenHuntEscrow(ctx, row.id, 20.0, 8); err != nil {
			t.Fatal(err)
		}
	}

	a := &app{db: db, chain: svc}
	a.retryStrandedPoolEscrows(ctx)

	done, err := svc.GetFuzzEscrow(ctx, closedCamp)
	if err != nil || done == nil {
		t.Fatalf("completed escrow: %v", err)
	}
	if done.Status != "closed" {
		t.Fatalf("completed pool escrow status=%q; want closed", done.Status)
	}
	running, err := svc.GetFuzzEscrow(ctx, runningCamp)
	if err != nil || running == nil {
		t.Fatalf("running escrow: %v", err)
	}
	if running.Status == "closed" {
		t.Fatal("running pool campaign escrow was closed")
	}
}

func TestRetryStrandedPoolEscrowKeepsOpenWhenDrainRefuses(t *testing.T) {
	t.Setenv("HACKME_POOL_COORDINATOR_URL", "http://127.0.0.1:19099")
	t.Setenv("HACKME_COORDINATOR_ADMIN_TOKEN", "")
	t.Setenv("HACKME_POOL_COORDINATOR_ADMIN_TOKEN", "")
	t.Setenv("HACKME_POOL_COORDINATOR_TOKEN", "worker-only")
	t.Setenv("HACKME_ORDERS_PUBLISH_TOKEN", "")
	t.Setenv("HACKME_POOL_ORDERS_PUBLISH_TOKEN", "")
	t.Setenv("HACKME_ORDERS_PREPAID_HUB_SECRET", "hub-prepaid-secret-for-tests-only")
	t.Setenv("HACKME_ORDERS_HUB_URL", "")
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", "")
	t.Setenv("HACKME_PUBLIC_AUTHORITY_BASE", "")
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "1")

	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "stranded-refuse.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := chain.New(db)
	payer := "HMC-1111111111111111"
	if _, _, err := svc.InitGenesis(ctx, payer); err != nil {
		t.Fatal(err)
	}
	preFundMainEscrow(t, ctx, db, payer, 50)
	const camp = "stranded-pool-refuse"
	if _, err := db.ExecContext(ctx,
		`INSERT INTO fuzz_campaigns
		 (id, campaign_type, status, title, description, owner_ref, task_id, target_ref, budget_runs, budget_seconds, config_json, summary_json, report_token_hash, report_token_issued_at, created_at, started_at, completed_at)
		 VALUES (?, 'hunt', 'completed', 't', '', '', '', '', 8, 3600, '{"pool_distributed":true}', '{}', '', 0, 1, 1, 2)`,
		camp); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenHuntEscrow(ctx, camp, 20.0, 8); err != nil {
		t.Fatal(err)
	}
	walletBefore := walletUnits(t, db)
	a := &app{db: db, chain: svc}
	a.retryStrandedPoolEscrows(ctx)
	row, err := svc.GetFuzzEscrow(ctx, camp)
	if err != nil || row == nil {
		t.Fatal(err)
	}
	if row.Status == "closed" {
		t.Fatal("refused drain closed the stranded pool escrow")
	}
	if walletUnits(t, db) != walletBefore {
		t.Fatalf("wallet changed on refused stranded close: before=%d after=%d", walletBefore, walletUnits(t, db))
	}
}

func TestRetryStrandedPoolEscrowHoldsMissingCampaign(t *testing.T) {
	t.Setenv("HACKME_POOL_COORDINATOR_URL", "")
	t.Setenv("HACKME_ORDERS_HUB_URL", "")
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", "")
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "1")

	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "stranded-missing.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := chain.New(db)
	payer := "HMC-1111111111111111"
	if _, _, err := svc.InitGenesis(ctx, payer); err != nil {
		t.Fatal(err)
	}
	preFundMainEscrow(t, ctx, db, payer, 50)
	const camp = "stranded-pool-missing"
	if _, err := db.ExecContext(ctx,
		`INSERT INTO fuzz_campaigns
		 (id, campaign_type, status, title, description, owner_ref, task_id, target_ref, budget_runs, budget_seconds, config_json, summary_json, report_token_hash, report_token_issued_at, created_at, started_at, completed_at)
		 VALUES (?, 'hunt', 'completed', 't', '', '', '', '', 8, 3600, '{"pool_distributed":true}', '{}', '', 0, 1, 1, 2)`,
		camp); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenHuntEscrow(ctx, camp, 20.0, 8); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM fuzz_campaigns WHERE id=?`, camp); err != nil {
		t.Fatal(err)
	}
	walletBefore := walletUnits(t, db)
	a := &app{db: db, chain: svc}
	a.retryStrandedPoolEscrows(ctx)
	row, err := svc.GetFuzzEscrow(ctx, camp)
	if err != nil || row == nil {
		t.Fatal(err)
	}
	if row.Status == "closed" {
		t.Fatal("missing campaign row closed the stranded escrow")
	}
	if walletUnits(t, db) != walletBefore {
		t.Fatalf("wallet changed on missing-campaign stranded scan: before=%d after=%d", walletBefore, walletUnits(t, db))
	}
}
