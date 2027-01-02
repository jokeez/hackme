package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"hackme/internal/chain"
	"hackme/internal/store"
)

func TestFuzzPulseDoesNotWaitOnEscrowCloseDrain(t *testing.T) {
	coord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/fuzz/pool/campaigns/progress":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "id": "pulse-drain-camp", "status": "cancelled",
				"runs_done": 12, "budget_runs": 64, "native_pending": 6,
				"work_leased": 0, "work_pending": 0,
			})
		case "/api/fuzz/pool/settle/outbox":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer coord.Close()

	t.Setenv("HACKME_POOL_COORDINATOR_URL", coord.URL)
	t.Setenv("HACKME_COORDINATOR_ADMIN_TOKEN", "coord-admin-pulse")
	t.Setenv("HACKME_ADMIN_TOKEN", "pulse-admin-drain")
	t.Setenv("HACKME_ORDERS_HUB_URL", "")
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "1")

	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "pulse-drain.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := chain.New(db)
	payer := "HMC-1111111111111111"
	if _, _, err := svc.InitGenesis(ctx, payer); err != nil {
		t.Fatal(err)
	}
	const camp = "pulse-drain-camp"
	now := time.Now().Unix()
	if _, err := db.ExecContext(ctx,
		`INSERT INTO fuzz_campaigns
		 (id, campaign_type, status, title, description, owner_ref, task_id, target_ref, budget_runs, budget_seconds, config_json, summary_json, report_token_hash, report_token_issued_at, created_at, started_at, completed_at)
		 VALUES (?, 'property', 'cancelled', 'pulse drain', '', ?, '', '', 64, 3600, '{"pool_distributed":true}', '{}', '', 0, ?, ?, ?)`,
		camp, payer, now, now, now); err != nil {
		t.Fatal(err)
	}
	a := &app{db: db, chain: svc}

	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+camp+"/pulse", nil)
	req.Header.Set("X-Hackme-Admin-Token", "pulse-admin-drain")
	rec := httptest.NewRecorder()
	start := time.Now()
	a.handleFuzzCampaigns(rec, req)
	elapsed := time.Since(start)
	if rec.Code != http.StatusOK {
		t.Fatalf("pulse status=%d body=%s", rec.Code, rec.Body.String())
	}
	if elapsed > 8*time.Second {
		t.Fatalf("pulse waited %s on escrow close drain", elapsed)
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["status"] != "cancelled" {
		t.Fatalf("pulse status=%v want cancelled", resp["status"])
	}
}
