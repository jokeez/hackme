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
