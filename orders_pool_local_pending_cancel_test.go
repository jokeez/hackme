package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestLocalPoolDistributedPendingCancelIgnoresCanonicalHubFallback(t *testing.T) {
	var hubHits int
	canon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hubHits++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"ok":false,"error":"canonical hub must not own a local campaign"}`))
	}))
	defer canon.Close()

	a := reviewRC20Customer(t, "")
	t.Setenv("HACKME_ORDERS_HUB_URL", "")
	t.Setenv("HACKME_POOL_HUB_URL", "")
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", canon.URL)
	t.Setenv("HACKME_POOL_COORDINATOR_URL", "")
	t.Setenv("HACKME_COORDINATOR_URL", "")

	const camp = "local-pool-pending-cancel"
	if _, err := a.db.ExecContext(context.Background(),
		`INSERT INTO fuzz_campaigns
		 (id, campaign_type, status, title, description, owner_ref, task_id, target_ref, budget_runs, budget_seconds, config_json, summary_json, report_token_hash, report_token_issued_at, created_at, started_at, completed_at)
		 VALUES (?, 'hunt', 'pending_escrow', 'local hunt', '', '', '', 'jsmn', 64, 3600, '{"pool_distributed":true}', '{}', '', 0, ?, 0, 0)`,
		camp, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}

	r := httptest.NewRequest(http.MethodPost, "/api/fuzz/campaigns/"+camp+"/status", bytes.NewBufferString(`{"status":"cancelled"}`))
	r.Header.Set("X-Hackme-Admin-Token", "review-local-admin-token-for-tests")
	w := httptest.NewRecorder()
	a.handleFuzzCampaignStatus(w, r, camp)
	if w.Code != http.StatusOK {
		t.Fatalf("local pending cancel HTTP %d: %s (canonical hub hits=%d)", w.Code, w.Body.String(), hubHits)
	}
	if hubHits != 0 {
		t.Fatalf("local pool_distributed pending cancel contacted canonical hub %d time(s)", hubHits)
	}
	c, err := a.getFuzzCampaign(context.Background(), camp)
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != "cancelled" {
		t.Fatalf("status %q, want cancelled", c.Status)
	}
}
