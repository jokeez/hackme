package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPrepaidStatusReportsPayerEscrowLocked(t *testing.T) {
	a, owner := hubPoolCreateApp(t)
	if _, err := a.chain.OpenHuntEscrowForOwner(context.Background(), "prepaid-lock-1", owner, 20, 32); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/orders/pool/prepaid", nil)
	req.Header.Set("X-Hackme-Admin-Token", "retry-fix-publish-token")
	req.Header.Set("X-Hackme-Orders-Owner-Ref", owner)
	attachAppOwnerProofV2(t, a, req, owner)
	rec := httptest.NewRecorder()
	a.handleOrdersPoolAPI(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("prepaid HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	locked, _ := got["escrow_locked_hmc"].(float64)
	if locked < 19.9 {
		t.Fatalf("escrow_locked_hmc=%v want hub hold ~20", locked)
	}
}
