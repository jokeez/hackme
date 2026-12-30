package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"hackme/internal/chain"
	"hackme/internal/poolsync"
	"hackme/internal/store"
)

func TestNotePendingSettlesWithoutHubEscrowDoesNotACK(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "hold.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := chain.New(db)
	if _, _, err := svc.InitGenesis(ctx, "HMC-1111111111111111"); err != nil {
		t.Fatal(err)
	}
	preFundMainEscrow(t, ctx, db, "HMC-1111111111111111", 50)
	if _, err := svc.OpenFuzzEscrow(ctx, "local-camp", 10.0, 100); err != nil {
		t.Fatal(err)
	}

	var acks int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/fuzz/pool/settle/outbox/ack" {
			acks++
			http.Error(w, "must not ack historical unpaid rows", http.StatusForbidden)
			return
		}
		if r.URL.Path != "/api/fuzz/pool/settle/outbox" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Hackme-Admin-Token") != "admin-hold-scan-token" {
			http.Error(w, "admin required", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items": []poolsync.SettleOutboxItem{
				{ID: 11, CampaignID: "hunt-customer-byte-hold", Kind: "run_floor", MinerAddress: "HMC-2222222222222222"},
				{ID: 12, CampaignID: "smoke-finalize-hold", Kind: "finalize"},
				{ID: 13, CampaignID: "local-camp", Kind: "run", MinerAddress: "HMC-2222222222222222"},
			},
		})
	}))
	defer srv.Close()

	t.Setenv("HACKME_COORDINATOR_URL", srv.URL)
	t.Setenv("HACKME_POOL_COORDINATOR_URL", srv.URL)
	t.Setenv("HACKME_POOL_SYNC_PREFER_LOOPBACK", "0")
	t.Setenv("HACKME_ORDERS_PUBLISH_TOKEN", "publish-token-scoped-pull")
	t.Setenv("HACKME_COORDINATOR_ADMIN_TOKEN", "admin-hold-scan-token")

	a := &app{chain: svc, db: db}
	a.notePendingSettlesWithoutHubEscrow(ctx)
	if acks != 0 {
		t.Fatalf("hold scan ACKed %d row(s)", acks)
	}
	if _, err := svc.GetFuzzEscrow(ctx, "hunt-customer-byte-hold"); err == nil {
		t.Fatal("hold scan must not invent a hub escrow")
	}
	row, err := svc.GetFuzzEscrow(ctx, "local-camp")
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != "open" || row.RunsDone != 0 {
		t.Fatalf("local escrow changed: status=%s runs_done=%d", row.Status, row.RunsDone)
	}
}

func TestPendingNoEscrowInventoryIsReadOnly(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "hold-inv.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := chain.New(db)
	if _, _, err := svc.InitGenesis(ctx, "HMC-1111111111111111"); err != nil {
		t.Fatal(err)
	}
	preFundMainEscrow(t, ctx, db, "HMC-1111111111111111", 50)
	if _, err := svc.OpenFuzzEscrow(ctx, "local-camp", 10.0, 100); err != nil {
		t.Fatal(err)
	}

	var acks int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/fuzz/pool/settle/outbox/ack" {
			acks++
			http.Error(w, "must not ack historical unpaid rows", http.StatusForbidden)
			return
		}
		if r.URL.Path != "/api/fuzz/pool/settle/outbox" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Hackme-Admin-Token") != "admin-hold-scan-token" {
			http.Error(w, "admin required", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items": []poolsync.SettleOutboxItem{
				{ID: 11, CampaignID: "hunt-customer-byte-hold", Kind: "run_floor", MinerAddress: "HMC-2222222222222222"},
				{ID: 12, CampaignID: "smoke-finalize-hold", Kind: "finalize"},
				{ID: 13, CampaignID: "local-camp", Kind: "run", MinerAddress: "HMC-2222222222222222"},
			},
		})
	}))
	defer srv.Close()

	t.Setenv("HACKME_COORDINATOR_URL", srv.URL)
	t.Setenv("HACKME_POOL_COORDINATOR_URL", srv.URL)
	t.Setenv("HACKME_POOL_SYNC_PREFER_LOOPBACK", "0")
	t.Setenv("HACKME_COORDINATOR_ADMIN_TOKEN", "admin-hold-scan-token")
	t.Setenv("HACKME_ADMIN_TOKEN", "admin-hold-inventory")
	t.Setenv("HACKME_ESCROW_OPEN_V2_HTTP", "")

	a := &app{chain: svc, db: db}

	denied := httptest.NewRecorder()
	a.handleFuzzEscrowV2(denied, httptest.NewRequest(http.MethodGet, "/api/fuzz/escrow/v2/pending-no-escrow", nil))
	if denied.Code != http.StatusUnauthorized {
		t.Fatalf("inventory without admin status %d", denied.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/escrow/v2/pending-no-escrow", nil)
	req.Header.Set("X-Hackme-Admin-Token", "admin-hold-inventory")
	rec := httptest.NewRecorder()
	a.handleFuzzEscrowV2(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("inventory status %d body %s", rec.Code, rec.Body.String())
	}
	var inv map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &inv); err != nil {
		t.Fatal(err)
	}
	if inv["drain"] != "read_only" || inv["hold"] != "hold_for_review" {
		t.Fatalf("inventory %#v", inv)
	}
	camps, _ := inv["campaigns"].([]any)
	if len(camps) != 2 {
		t.Fatalf("want 2 no-escrow campaigns, got %#v", inv["campaigns"])
	}
	if acks != 0 {
		t.Fatalf("inventory ACKed %d row(s)", acks)
	}
	if _, err := svc.GetFuzzEscrow(ctx, "hunt-customer-byte-hold"); err == nil {
		t.Fatal("inventory must not invent a hub escrow")
	}
	row, err := svc.GetFuzzEscrow(ctx, "local-camp")
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != "open" || row.RunsDone != 0 {
		t.Fatalf("local escrow changed: status=%s runs_done=%d", row.Status, row.RunsDone)
	}
}
