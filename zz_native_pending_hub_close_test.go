package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"hackme/internal/chain"
	"hackme/internal/nodecrypto"
	"hackme/internal/store"
)

func TestOrdersPoolFinalizeDoesNotReportSuccessWhileEscrowOpen(t *testing.T) {
	t.Setenv("HACKME_POOL_ORDERS_PUBLISH_TOKEN", "pool-publish-native-token")
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "1")
	t.Setenv("HACKME_ESCROW_OPEN_V2_ACTIVATION_HEIGHT", "")
	chain.ResetEscrowOpenV2ActivationHeightForTest()
	t.Cleanup(chain.ResetEscrowOpenV2ActivationHeightForTest)

	coord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/fuzz/pool/campaigns/status":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "status": "completed"})
		case r.URL.Path == "/api/fuzz/pool/campaigns/progress":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "id": r.URL.Query().Get("id"), "status": "completed",
				"native_pending": 1, "work_leased": 0,
			})
		default:
			http.Error(w, "no", http.StatusNotFound)
		}
	}))
	t.Cleanup(coord.Close)
	t.Setenv("HACKME_POOL_COORDINATOR_URL", coord.URL)
	t.Setenv("HACKME_COORDINATOR_URL", coord.URL)
	t.Setenv("HACKME_COORDINATOR_ADMIN_TOKEN", "coord-admin-native-token")

	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	signer, err := nodecrypto.LoadOrCreate(filepath.Join(dir, "signer"))
	if err != nil {
		t.Fatal(err)
	}
	svc := chain.New(db)
	owner := chain.OrdersPrepaidNormalizeAddr(signer.Address())
	if _, _, err := svc.InitGenesis(context.Background(), owner); err != nil {
		t.Fatal(err)
	}
	units := chain.HMCToUnits(40)
	if _, err := db.Exec(`UPDATE wallet SET balance_units=?, balance_hmc=? WHERE id=1`, units, 40.0); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE accounts SET balance_units=? WHERE address=?`, units, owner); err != nil {
		t.Fatal(err)
	}
	const camp = "native-pending-hub-close"
	if _, err := db.Exec(`INSERT INTO fuzz_campaigns(id,campaign_type,status,title,owner_ref,config_json,created_at)
		VALUES (?, 'hunt', 'running', 'open', ?, '{"pool_distributed":true}', 1)`, camp, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenFuzzEscrow(context.Background(), camp, 10.0, 100); err != nil {
		t.Fatal(err)
	}

	a := &app{chain: svc, db: db, signer: signer}
	body, _ := json.Marshal(map[string]any{"campaign_id": camp})
	req := httptest.NewRequest(http.MethodPost, "/api/orders/pool/finalize", bytes.NewReader(body))
	req.Header.Set("X-Hackme-Admin-Token", "pool-publish-native-token")
	req.Header.Set("X-Hackme-Orders-Owner-Ref", owner)
	attachAppOwnerProofV2(t, a, req, owner)
	rec := httptest.NewRecorder()
	a.handleOrdersPoolAPI(rec, req)
	if rec.Code == 0 {
		t.Fatal("finalize handler did not run")
	}

	row, err := svc.GetFuzzEscrow(context.Background(), camp)
	if err != nil {
		t.Fatal(err)
	}
	if row == nil {
		t.Fatal("escrow missing")
	}
	t.Logf("finalize code=%d body=%s escrow=%s", rec.Code, rec.Body.String(), row.Status)
	if row.Status == "open" || row.Status == "bounty_paid" {
		if rec.Code == http.StatusOK {
			var resp map[string]any
			_ = json.Unmarshal(rec.Body.Bytes(), &resp)
			if resp["ok"] == true {
				t.Fatalf("hub reported close success while escrow still %s: %s", row.Status, rec.Body.String())
			}
		}
		return
	}
	t.Fatalf("expected escrow to remain locked while native work is open, status=%s code=%d body=%s", row.Status, rec.Code, rec.Body.String())
}
