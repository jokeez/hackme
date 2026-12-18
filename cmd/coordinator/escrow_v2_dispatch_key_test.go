package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"hackme/internal/poolfuzz"
	"hackme/internal/store"
)

func TestEscrowV2DispatchKeyIsIdempotentAndStartsOnce(t *testing.T) {
	mux, pf := escrowV2DispatchMux(t)
	key := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	body := map[string]any{
		"id":            "camp-v2-dispatch",
		"campaign_type": "property",
		"title":         "v2",
		"owner_ref":     "HMC-1111111111111111",
		"status":        "planned",
		"budget_runs":   8,
		"budget_hmc":    1.0,
		"config": map[string]any{
			"escrow_v2_dispatch_key": key,
			"auto_runner":            "0",
		},
	}
	rec := postCoordinatorCampaign(t, mux, "admin-tok", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("first register %d %s", rec.Code, rec.Body.String())
	}
	_, status, err := pf.CampaignEscrowV2Dispatch(context.Background(), "camp-v2-dispatch")
	if err != nil || status != "planned" {
		t.Fatalf("planned status %q %v", status, err)
	}

	rec = postCoordinatorCampaign(t, mux, "admin-tok", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("retry register %d %s", rec.Code, rec.Body.String())
	}
	_, status, err = pf.CampaignEscrowV2Dispatch(context.Background(), "camp-v2-dispatch")
	if err != nil || status != "planned" {
		t.Fatalf("retry changed status %q %v", status, err)
	}

	body["status"] = "running"
	rec = postCoordinatorCampaign(t, mux, "admin-tok", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("start %d %s", rec.Code, rec.Body.String())
	}
	_, status, err = pf.CampaignEscrowV2Dispatch(context.Background(), "camp-v2-dispatch")
	if err != nil || status != "running" {
		t.Fatalf("start status %q %v", status, err)
	}

	body["config"] = map[string]any{"escrow_v2_dispatch_key": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}
	rec = postCoordinatorCampaign(t, mux, "admin-tok", body)
	if rec.Code != http.StatusConflict {
		t.Fatalf("foreign key status %d %s", rec.Code, rec.Body.String())
	}
	body["config"] = map[string]any{"auto_runner": "0"}
	rec = postCoordinatorCampaign(t, mux, "admin-tok", body)
	if rec.Code != http.StatusConflict {
		t.Fatalf("missing key status %d %s", rec.Code, rec.Body.String())
	}
}

func escrowV2DispatchMux(t *testing.T) (*http.ServeMux, *poolfuzz.Service) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "dispatch.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	pf := &poolfuzz.Service{DB: db}
	mux := http.NewServeMux()
	addFuzzPoolRoutes(mux, "admin-tok", "worker-tok", "publish-tok", false, nil, pf)
	return mux, pf
}

func postCoordinatorCampaign(t *testing.T, mux *http.ServeMux, token string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/fuzz/pool/campaigns", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", token)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}
