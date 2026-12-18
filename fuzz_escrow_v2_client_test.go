package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hackme/internal/chain"
)

func activateEscrowV2ClientForTest(t *testing.T) {
	t.Helper()
	t.Setenv("HACKME_TXSET_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ESCROW_OPEN_V2_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ESCROW_OPEN_V2_DISPATCH", "1")
	chain.ResetTxSetActivationHeightForTest()
	chain.ResetEconomyInBlockActivationHeightForTest()
	chain.ResetEscrowOpenV2ActivationHeightForTest()
	t.Cleanup(func() {
		chain.ResetTxSetActivationHeightForTest()
		chain.ResetEconomyInBlockActivationHeightForTest()
		chain.ResetEscrowOpenV2ActivationHeightForTest()
	})
}

func fundEscrowClientWallet(t *testing.T, a *app) {
	t.Helper()
	ctx := context.Background()
	addr, _, err := a.chain.Wallet(ctx)
	if err != nil {
		t.Fatal(err)
	}
	units := chain.HMCToUnits(50)
	if _, err := a.db.ExecContext(ctx, `UPDATE wallet SET balance_hmc=50, balance_units=? WHERE id=1`, units); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, `UPDATE accounts SET balance_units=? WHERE address=?`, units, addr); err != nil {
		t.Fatal(err)
	}
}

func postDigCampaign(t *testing.T, a *app, id string) *httptest.ResponseRecorder {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"id":            id,
		"campaign_type": "fuzz",
		"title":         id,
		"budget_hmc":    10.0,
		"budget_runs":   100,
		"config":        map[string]any{"pool_distributed": false, "auto_runner": "0"},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/fuzz/campaigns", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", "admin-secret-v2-client")
	rec := httptest.NewRecorder()
	a.handleFuzzCampaigns(rec, req)
	return rec
}

func TestDigCreateDefaultKeepsLegacyEscrow(t *testing.T) {
	t.Setenv("HACKME_ADMIN_TOKEN", "admin-secret-v2-client")
	t.Setenv("HACKME_ESCROW_OPEN_V2_ACTIVATION_HEIGHT", "")
	t.Setenv("HACKME_ESCROW_OPEN_V2_DISPATCH", "")
	chain.ResetEscrowOpenV2ActivationHeightForTest()
	t.Cleanup(chain.ResetEscrowOpenV2ActivationHeightForTest)

	a, db := newWalletTestApp(t)
	fundEscrowClientWallet(t, a)
	rec := postDigCampaign(t, a, "legacy-dig-default")
	if rec.Code != http.StatusOK {
		t.Fatalf("default Dig create status %d body %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["escrow"] == nil {
		t.Fatalf("default Dig create omitted spendable escrow: %s", rec.Body.String())
	}
	if pending, _ := resp["pending"].(bool); pending {
		t.Fatal("default Dig create used the v2 pending path")
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM fuzz_campaign_escrow WHERE campaign_id='legacy-dig-default'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("legacy escrow rows %d %v", n, err)
	}
}

func TestDigCreateV2RequiredReturnsPendingWithoutEscrow(t *testing.T) {
	t.Setenv("HACKME_ADMIN_TOKEN", "admin-secret-v2-client")
	activateEscrowV2ClientForTest(t)

	a, db := newWalletTestApp(t)
	fundEscrowClientWallet(t, a)
	if !a.chain.EscrowOpenV2RequiredForNextBlock(context.Background()) {
		t.Fatal("activated next block must require v2 opens")
	}
	if _, err := a.chain.OpenFuzzEscrow(context.Background(), "legacy-after-v2", 10, 100); err == nil {
		t.Fatal("legacy OpenFuzzEscrow stayed open after v2 became required")
	}

	rec := postDigCampaign(t, a, "pending-dig-v2")
	if rec.Code != http.StatusOK {
		t.Fatalf("pending Dig create status %d body %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["pending"] != true || resp["spendable"] != false || resp["escrow"] != nil {
		t.Fatalf("pending Dig response %#v", resp)
	}
	if resp["customer_report_token"] == nil || resp["customer_report_token"] == "" {
		t.Fatal("pending Dig create dropped the report token")
	}
	var escrowRows, pendingRows int
	var status string
	if err := db.QueryRow(`SELECT COUNT(*) FROM fuzz_campaign_escrow WHERE campaign_id='pending-dig-v2'`).Scan(&escrowRows); err != nil || escrowRows != 0 {
		t.Fatalf("pending Dig booked escrow %d %v", escrowRows, err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM local_fuzz_escrow_pending_owners WHERE campaign_id='pending-dig-v2'`).Scan(&pendingRows); err != nil || pendingRows != 1 {
		t.Fatalf("pending Dig reservation %d %v", pendingRows, err)
	}
	if err := db.QueryRow(`SELECT status FROM fuzz_campaigns WHERE id='pending-dig-v2'`).Scan(&status); err != nil || status != escrowV2CampaignPending {
		t.Fatalf("pending campaign status %q %v", status, err)
	}

	get := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/pending-dig-v2", nil)
	get.Header.Set("X-Hackme-Admin-Token", "admin-secret-v2-client")
	getRec := httptest.NewRecorder()
	a.handleFuzzCampaigns(getRec, get)
	if getRec.Code != http.StatusOK {
		t.Fatalf("pending GET status %d body %s", getRec.Code, getRec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(getRec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["pending"] != true || got["spendable"] != false || got["escrow"] != nil {
		t.Fatalf("pending GET %#v", got)
	}

	cancel := httptest.NewRequest(http.MethodPost, "/api/fuzz/campaigns/pending-dig-v2/status", bytes.NewReader([]byte(`{"status":"cancelled"}`)))
	cancel.Header.Set("X-Hackme-Admin-Token", "admin-secret-v2-client")
	cancelRec := httptest.NewRecorder()
	a.handleFuzzCampaigns(cancelRec, cancel)
	if cancelRec.Code != http.StatusOK {
		t.Fatalf("pending cancel status %d body %s", cancelRec.Code, cancelRec.Body.String())
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM fuzz_campaign_escrow WHERE campaign_id='pending-dig-v2'`).Scan(&escrowRows); err != nil || escrowRows != 0 {
		t.Fatalf("pending cancel booked or refunded escrow %d %v", escrowRows, err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM local_fuzz_escrow_reservations WHERE campaign_id='pending-dig-v2'`).Scan(&pendingRows); err != nil || pendingRows != 0 {
		t.Fatalf("pending cancel retained reservation %d %v", pendingRows, err)
	}
}

func TestDigCreateV2RequiredRefusesWithoutDispatch(t *testing.T) {
	t.Setenv("HACKME_ADMIN_TOKEN", "admin-secret-v2-client")
	t.Setenv("HACKME_TXSET_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ESCROW_OPEN_V2_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ESCROW_OPEN_V2_DISPATCH", "")
	chain.ResetTxSetActivationHeightForTest()
	chain.ResetEconomyInBlockActivationHeightForTest()
	chain.ResetEscrowOpenV2ActivationHeightForTest()
	t.Cleanup(func() {
		chain.ResetTxSetActivationHeightForTest()
		chain.ResetEconomyInBlockActivationHeightForTest()
		chain.ResetEscrowOpenV2ActivationHeightForTest()
	})

	a, db := newWalletTestApp(t)
	fundEscrowClientWallet(t, a)
	rec := postDigCampaign(t, a, "pending-dig-nodispatch")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("dispatch-off Dig create status %d body %s", rec.Code, rec.Body.String())
	}
	var escrowRows, pendingRows, campaigns int
	_ = db.QueryRow(`SELECT COUNT(*) FROM fuzz_campaign_escrow WHERE campaign_id='pending-dig-nodispatch'`).Scan(&escrowRows)
	_ = db.QueryRow(`SELECT COUNT(*) FROM local_fuzz_escrow_pending_owners WHERE campaign_id='pending-dig-nodispatch'`).Scan(&pendingRows)
	_ = db.QueryRow(`SELECT COUNT(*) FROM fuzz_campaigns WHERE id='pending-dig-nodispatch'`).Scan(&campaigns)
	if escrowRows != 0 || pendingRows != 0 || campaigns != 0 {
		t.Fatalf("dispatch-off create left escrow=%d pending=%d campaign=%d", escrowRows, pendingRows, campaigns)
	}
}

func appendAppPoH(t *testing.T, a *app) {
	t.Helper()
	ctx := context.Background()
	m, err := a.chain.PoHTargetMod(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h, _, err := a.chain.Tip(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var nonce, eval uint64
	found := false
	for n := uint64(0); n < 50_000_000; n++ {
		e := chain.PohEval(n)
		if m > 0 && e%m == 0 {
			nonce, eval, found = n, e, true
			break
		}
	}
	if !found {
		t.Fatal("no poh hit")
	}
	if _, err := a.chain.AppendPoHBlock(ctx, "HMC-node", nonce, eval, chain.BaseRewardForBlockIndex(h+1), m, ""); err != nil {
		t.Fatal(err)
	}
}

func TestDigCreateV2PendingIncludesAndLaunchesLocally(t *testing.T) {
	t.Setenv("HACKME_ADMIN_TOKEN", "admin-secret-v2-client")
	activateEscrowV2ClientForTest(t)

	a, db := newWalletTestApp(t)
	fundEscrowClientWallet(t, a)
	rec := postDigCampaign(t, a, "pending-dig-e2e")
	if rec.Code != http.StatusOK {
		t.Fatalf("pending Dig create status %d body %s", rec.Code, rec.Body.String())
	}
	var created map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	token, _ := created["customer_report_token"].(string)
	if token == "" {
		t.Fatal("missing report token")
	}

	escrowReq := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/pending-dig-e2e/escrow", nil)
	escrowReq.Header.Set("X-Hackme-Report-Token", token)
	escrowRec := httptest.NewRecorder()
	a.handleFuzzCampaigns(escrowRec, escrowReq)
	if escrowRec.Code != http.StatusOK {
		t.Fatalf("pending escrow GET status %d body %s", escrowRec.Code, escrowRec.Body.String())
	}
	var pendingEscrow map[string]any
	if err := json.Unmarshal(escrowRec.Body.Bytes(), &pendingEscrow); err != nil {
		t.Fatal(err)
	}
	if pendingEscrow["pending"] != true || pendingEscrow["spendable"] != false || pendingEscrow["escrow"] != nil {
		t.Fatalf("pending escrow GET %#v", pendingEscrow)
	}
	var pendingCfg string
	if err := db.QueryRow(`SELECT config_json FROM local_fuzz_escrow_pending_configs WHERE campaign_id='pending-dig-e2e'`).Scan(&pendingCfg); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(pendingCfg, "escrow_v2_report_token_hash") {
		t.Fatalf("pending work dropped the hub report token hash: %s", pendingCfg)
	}

	appendAppPoH(t, a)
	var status string
	if err := db.QueryRow(`SELECT status FROM fuzz_campaigns WHERE id='pending-dig-e2e'`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "awaiting_launch" {
		t.Fatalf("after inclusion status %q, want awaiting_launch", status)
	}
	var escrowRows int
	if err := db.QueryRow(`SELECT COUNT(*) FROM fuzz_campaign_escrow WHERE campaign_id='pending-dig-e2e' AND status='open'`).Scan(&escrowRows); err != nil || escrowRows != 1 {
		t.Fatalf("included escrow rows %d %v", escrowRows, err)
	}

	escrowReq = httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/pending-dig-e2e/escrow", nil)
	escrowReq.Header.Set("X-Hackme-Report-Token", token)
	escrowRec = httptest.NewRecorder()
	a.handleFuzzCampaigns(escrowRec, escrowReq)
	if escrowRec.Code != http.StatusOK {
		t.Fatalf("included escrow GET status %d body %s", escrowRec.Code, escrowRec.Body.String())
	}
	if err := json.Unmarshal(escrowRec.Body.Bytes(), &pendingEscrow); err != nil {
		t.Fatal(err)
	}
	if pendingEscrow["escrow"] == nil {
		t.Fatalf("included escrow GET must expose the open row for the coordinator probe: %#v", pendingEscrow)
	}
	campReq := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/pending-dig-e2e", nil)
	campReq.Header.Set("X-Hackme-Admin-Token", "admin-secret-v2-client")
	campRec := httptest.NewRecorder()
	a.handleFuzzCampaigns(campRec, campReq)
	if campRec.Code != http.StatusOK {
		t.Fatalf("included campaign GET status %d body %s", campRec.Code, campRec.Body.String())
	}
	var campResp map[string]any
	if err := json.Unmarshal(campRec.Body.Bytes(), &campResp); err != nil {
		t.Fatal(err)
	}
	if campResp["pending"] != true || campResp["spendable"] != false || campResp["escrow"] != nil {
		t.Fatalf("included campaign GET %#v", campResp)
	}

	a.dispatchEscrowV2Once(context.Background())
	if err := db.QueryRow(`SELECT status FROM fuzz_campaigns WHERE id='pending-dig-e2e'`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "running" {
		t.Fatalf("after local dispatch status %q, want running", status)
	}
	var cfgJSON string
	if err := db.QueryRow(`SELECT config_json FROM fuzz_campaigns WHERE id='pending-dig-e2e'`).Scan(&cfgJSON); err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(cfgJSON), &cfg); err != nil {
		t.Fatal(err)
	}
	if asFloat64(cfg["budget_hmc_price"]) != 10 {
		t.Fatalf("stamped price %#v", cfg["budget_hmc_price"])
	}
	escrow, err := a.chain.GetFuzzEscrow(context.Background(), "pending-dig-e2e")
	if err != nil || escrow == nil {
		t.Fatalf("escrow after launch %v", err)
	}
	if asFloat64(cfg["budget_hmc"]) != escrow.BudgetHMC {
		t.Fatalf("stamped budget_hmc %#v want escrow %.8f", cfg["budget_hmc"], escrow.BudgetHMC)
	}
	owner, op, state, err := a.chain.EscrowPendingByCampaignV2(context.Background(), "pending-dig-e2e")
	if err != nil {
		t.Fatal(err)
	}
	st, err := a.chain.EscrowPendingStatusV2(context.Background(), owner, op)
	if err != nil || st.State != "dispatched" {
		t.Fatalf("dispatch state %+v %v (campaign state %s)", st, err, state)
	}
}
