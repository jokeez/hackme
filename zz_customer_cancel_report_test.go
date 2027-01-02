package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestHubPoolCloseAcceptedPending(t *testing.T) {
	ok := map[string]any{"code": "escrow_close_pending", "status": "cancelled"}
	if !hubPoolCloseAcceptedPending(http.StatusConflict, ok) {
		t.Fatal("cancelled close-pending must be accepted")
	}
	ok["status"] = "completed"
	if !hubPoolCloseAcceptedPending(http.StatusConflict, ok) {
		t.Fatal("completed close-pending must be accepted")
	}
	if hubPoolCloseAcceptedPending(http.StatusConflict, map[string]any{"code": "escrow_close_pending", "status": "running"}) {
		t.Fatal("running close-pending must stay a failure")
	}
	if hubPoolCloseAcceptedPending(http.StatusBadGateway, ok) {
		t.Fatal("non-409 must stay a failure")
	}
}

func TestCancelHubPoolCampaignAcceptsEscrowClosePending(t *testing.T) {
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/orders/pool/cancel" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":          false,
			"code":        "escrow_close_pending",
			"error":       "escrow is still locked",
			"campaign_id": "camp-close-pending",
			"status":      "cancelled",
		})
	}))
	defer hub.Close()
	a := hubPoolMirrorCustomer(t, hub.URL)
	got, err := a.cancelHubPoolCampaign(context.Background(), "camp-close-pending")
	if err != nil {
		t.Fatalf("cancel close-pending: %v", err)
	}
	if got["status"] != "cancelled" {
		t.Fatalf("status=%v", got["status"])
	}
}

func TestFinishPoolOrderClaimStoresReportToken(t *testing.T) {
	a := hubPoolMirrorCustomer(t, "http://127.0.0.1:9")
	const camp = "campaign-pool-claim-token"
	const tok = "pool-order-report-token-xyz"
	now := time.Now().Unix()
	cfg := marshalMapJSON(map[string]any{"orders_pool_mirror": true, "pool_distributed": true, "pool_claim_pending": true})
	_, err := a.db.Exec(`INSERT INTO fuzz_campaigns
		(id, campaign_type, status, title, description, owner_ref, task_id, target_ref, budget_runs, budget_seconds, config_json, summary_json, report_token_hash, report_token_issued_at, created_at, started_at, completed_at)
		VALUES (?, 'property', 'planned', 'claim', '', ?, '', '', 256, 0, ?, '{}', '', 0, ?, ?, 0)`,
		camp, a.signer.Address(), cfg, now, now)
	if err != nil {
		t.Fatal(err)
	}
	a.finishPoolOrderClaim(context.Background(), camp, map[string]any{"customer_report_token": tok})
	var hash, status string
	if err := a.db.QueryRow(`SELECT report_token_hash, status FROM fuzz_campaigns WHERE id=?`, camp).Scan(&hash, &status); err != nil {
		t.Fatal(err)
	}
	if status != "running" {
		t.Fatalf("status=%s", status)
	}
	if hash != reportTokenHash(tok) {
		t.Fatal("claim must store the hub report token hash")
	}
	if got := a.loadHubPoolReportToken(camp); got != tok {
		t.Fatal("claim must persist the hub report token for local proxy")
	}
}

func TestPoolOrderMirrorEmptyHashProxiesPresentedReportToken(t *testing.T) {
	const camp = "campaign-pool-empty-hash"
	const tok = "presented-pool-order-token"
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Hackme-Admin-Token") != "" {
			t.Error("local admin token reached the hub")
		}
		if r.Header.Get("X-Hackme-Report-Token") != tok {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"report_token_invalid"}`))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html>pool-order-report</html>"))
	}))
	defer hub.Close()
	a := hubPoolMirrorCustomer(t, hub.URL)
	now := time.Now().Unix()
	cfg := marshalMapJSON(map[string]any{"orders_pool_mirror": true, "pool_distributed": true})
	_, err := a.db.Exec(`INSERT INTO fuzz_campaigns
		(id, campaign_type, status, title, description, owner_ref, task_id, target_ref, budget_runs, budget_seconds, config_json, summary_json, report_token_hash, report_token_issued_at, created_at, started_at, completed_at)
		VALUES (?, 'property', 'running', 'empty-hash', '', ?, '', '', 256, 0, ?, '{}', '', 0, ?, ?, 0)`,
		camp, a.signer.Address(), cfg, now, now)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+camp+"/report.html", nil)
	req.Header.Set("X-Hackme-Report-Token", tok)
	rec := httptest.NewRecorder()
	a.handleFuzzCampaigns(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "pool-order-report") {
		t.Fatalf("body=%s", rec.Body.String())
	}
}

func TestDashboardCustomerCancelAndListHonesty(t *testing.T) {
	raw, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(raw)
	if !strings.Contains(html, "await refreshFuzzCustomerCampaigns();") {
		t.Fatal("fuzz tab must refresh the customer campaign list")
	}
	fuzzTab := html[strings.Index(html, "if (name === 'fuzz')"):]
	if i := strings.Index(fuzzTab, "if (name === 'hardware')"); i > 0 {
		fuzzTab = fuzzTab[:i]
	}
	if strings.Contains(fuzzTab, "} else {\n\t\t\t\t\t\tawait refreshFuzzCustomerCampaigns();") {
		t.Fatal("customer campaign list must refresh even when the desktop admin token is present")
	}
	if !strings.Contains(html, "escrow_close_pending") {
		t.Fatal("customer cancel must treat escrow close-pending as an accepted cancel")
	}
	if strings.Contains(html, "hub_pool_close_failed") && strings.Contains(html, "String((j && j.code) || '') === 'hub_pool_close_failed'") {
		t.Fatal("customer cancel must not treat hub_pool_close_failed as success")
	}
	if !strings.Contains(html, "Refund is not claimed until escrow closes") {
		t.Fatal("customer cancel must not claim a refund before escrow closes")
	}
}
