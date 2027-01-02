package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHubPoolMirrorListSyncsCompletedHuntDiff(t *testing.T) {
	const tok = "hunt-diff-report-token"
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/fuzz/campaigns/hunt-20270102t104752/pulse" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Hackme-Report-Token") != tok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "status": "completed"})
	}))
	defer hub.Close()
	a := hubPoolMirrorCustomer(t, hub.URL)
	if err := a.mirrorHubPoolCampaignLocal(context.Background(), []byte(`{
		"ok":true,"pending":true,"campaign_id":"hunt-20270102t104752","hub_pool":true,
		"customer_report_token":"`+tok+`",
		"campaign":{"id":"hunt-20270102t104752","status":"pending_escrow","campaign_type":"hunt","title":"neg-diff5"}
	}`)); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns", nil)
	req.Header.Set("X-Hackme-Admin-Token", "mirror-local-admin-token-for-tests")
	rec := httptest.NewRecorder()
	a.handleFuzzCampaigns(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("list HTTP %d: %s", rec.Code, rec.Body.String())
	}
	c, err := a.getFuzzCampaign(context.Background(), "hunt-20270102t104752")
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != "completed" {
		t.Fatalf("local mirror status=%s want completed after hub completed", c.Status)
	}
}

func TestHubPoolMirrorListSyncsFailedHunt(t *testing.T) {
	const tok = "hunt-fail-report-token"
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/fuzz/campaigns/hunt-20270102tfailed1/pulse" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Hackme-Report-Token") != tok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "status": "failed"})
	}))
	defer hub.Close()
	a := hubPoolMirrorCustomer(t, hub.URL)
	if err := a.mirrorHubPoolCampaignLocal(context.Background(), []byte(`{
		"ok":true,"pending":true,"campaign_id":"hunt-20270102tfailed1","hub_pool":true,
		"customer_report_token":"`+tok+`",
		"campaign":{"id":"hunt-20270102tfailed1","status":"pending_escrow","campaign_type":"hunt","title":"neg-fail"}
	}`)); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns", nil)
	req.Header.Set("X-Hackme-Admin-Token", "mirror-local-admin-token-for-tests")
	rec := httptest.NewRecorder()
	a.handleFuzzCampaigns(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("list HTTP %d: %s", rec.Code, rec.Body.String())
	}
	c, err := a.getFuzzCampaign(context.Background(), "hunt-20270102tfailed1")
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != "failed" {
		t.Fatalf("local mirror status=%s want failed after hub failed", c.Status)
	}
}
