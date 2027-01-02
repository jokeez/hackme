package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"hackme/internal/sandbox"
)

func TestPoolOrderClientCampaignID(t *testing.T) {
	id, err := poolOrderClientCampaignID("Dig-CLI-Fixed1")
	if err != nil || id != "dig-cli-fixed1" {
		t.Fatalf("id=%q err=%v", id, err)
	}
	if _, err := poolOrderClientCampaignID("bad id"); err == nil {
		t.Fatal("spaces must be rejected")
	}
}

func TestPoolOrderRetryKeepsClientStableID(t *testing.T) {
	a, _ := newWalletTestApp(t)
	tok := "pool-order-id-admin"
	t.Setenv("HACKME_ADMIN_TOKEN", tok)
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", "http://127.0.0.1:9")
	now := time.Now().Unix()
	storedOrder := marshalMapJSON(map[string]any{
		"dig_package": "scan", "title": "cli-dig", "campaign_id": "dig-cli-fixed1",
		"wasm_check_hex": sandbox.MinimalGateWasmHex,
	})
	cfg := marshalMapJSON(map[string]any{
		"orders_pool_mirror": true,
		"pool_distributed":   true,
		"funding_tx_hash":    "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"pool_claim_order":   storedOrder,
		"dig_package":        "scan",
		"budget_hmc":         1.0,
	})
	_, err := a.db.Exec(`INSERT INTO fuzz_campaigns
		(id, campaign_type, status, title, description, owner_ref, task_id, target_ref, budget_runs, budget_seconds, config_json, summary_json, report_token_hash, report_token_issued_at, created_at, started_at, completed_at)
		VALUES (?, 'property', 'running', 'cli-dig', '', ?, '', '', 64, 900, ?, '{"payment":"paid on chain to the hub escrow"}', '', 0, ?, ?, 0)`,
		"dig-cli-fixed1", a.signer.Address(), cfg, now, now)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{
		"dig_package": "scan", "title": "cli-dig", "campaign_id": "dig-cli-fixed1",
		"wasm_check_hex": sandbox.MinimalGateWasmHex,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/orders/pool-order", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", tok)
	rec := httptest.NewRecorder()
	a.handleOrdersPoolOrder(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("retry HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["campaign_id"] != "dig-cli-fixed1" {
		t.Fatalf("campaign_id=%v want dig-cli-fixed1", got["campaign_id"])
	}
	if got["idempotent"] != true {
		t.Fatalf("retry must be idempotent: %v", got)
	}
	var n int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM fuzz_campaigns WHERE id LIKE 'campaign-pool-%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("retry minted a campaign-pool id")
	}
}
