package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"

	"hackme/internal/chain"
	"hackme/internal/nodecrypto"
	"hackme/internal/store"
)

func TestOrdersPoolFinalizeRetriesOpenEscrowAfterCompleted(t *testing.T) {
	t.Setenv("HACKME_POOL_ORDERS_PUBLISH_TOKEN", "pool-publish-terminal-token")
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "1")
	t.Setenv("HACKME_ESCROW_OPEN_V2_ACTIVATION_HEIGHT", "")
	chain.ResetEscrowOpenV2ActivationHeightForTest()
	t.Cleanup(chain.ResetEscrowOpenV2ActivationHeightForTest)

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
	const camp = "terminal-open-escrow"
	if _, err := db.Exec(`INSERT INTO fuzz_campaigns(id,campaign_type,status,title,owner_ref,config_json,created_at,completed_at)
		VALUES (?, 'hunt', 'completed', 'done', ?, '{}', 1, 2)`, camp, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenFuzzEscrow(context.Background(), camp, 10.0, 100); err != nil {
		t.Fatal(err)
	}

	a := &app{chain: svc, db: db, signer: signer}
	body, _ := json.Marshal(map[string]any{"campaign_id": camp})
	req := httptest.NewRequest(http.MethodPost, "/api/orders/pool/finalize", bytes.NewReader(body))
	req.Header.Set("X-Hackme-Admin-Token", "pool-publish-terminal-token")
	req.Header.Set("X-Hackme-Orders-Owner-Ref", owner)
	pub, sig, ts, err := a.signOrdersPoolOwnerProof(owner)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Hackme-Orders-Owner-PubKey", pub)
	req.Header.Set("X-Hackme-Orders-Owner-Sig", sig)
	req.Header.Set("X-Hackme-Orders-Owner-Ts", strconv.FormatInt(ts, 10))
	rec := httptest.NewRecorder()
	a.handleOrdersPoolAPI(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("finalize status %d body %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["already_terminal"] != true {
		t.Fatalf("response %#v", resp)
	}
	row, err := svc.GetFuzzEscrow(context.Background(), camp)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != "closed" {
		t.Fatalf("completed retry left escrow %s", row.Status)
	}
}
