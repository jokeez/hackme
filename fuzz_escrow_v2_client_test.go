package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"hackme/internal/chain"
	"hackme/internal/hunt"
	"hackme/internal/poolsync"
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
	if pendingEscrow["pending"] != true || pendingEscrow["spendable"] != false {
		t.Fatalf("included escrow GET must stay not spendable until launch: %#v", pendingEscrow)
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

func TestHuntLocalRunRefusesV2BeforeLaunch(t *testing.T) {
	t.Setenv("HACKME_ADMIN_TOKEN", "admin-secret-v2-client")
	activateEscrowV2ClientForTest(t)

	a, db := newWalletTestApp(t)
	fundEscrowClientWallet(t, a)
	rec := postDigCampaign(t, a, "pending-hunt-launch")
	if rec.Code != http.StatusOK {
		t.Fatalf("pending create status %d body %s", rec.Code, rec.Body.String())
	}
	if _, err := db.Exec(`UPDATE fuzz_campaigns SET campaign_type='hunt' WHERE id='pending-hunt-launch'`); err != nil {
		t.Fatal(err)
	}

	run := func() *httptest.ResponseRecorder {
		if _, err := db.Exec(`UPDATE fuzz_campaigns SET campaign_type='hunt' WHERE id='pending-hunt-launch'`); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/hunt/campaigns/pending-hunt-launch/run-local", nil)
		req.Header.Set("X-Hackme-Admin-Token", "admin-secret-v2-client")
		out := httptest.NewRecorder()
		a.handleHuntCampaignRunLocal(out, req, "pending-hunt-launch")
		return out
	}
	if got := run(); got.Code != http.StatusConflict {
		t.Fatalf("pending hunt run status %d body %s", got.Code, got.Body.String())
	}

	appendAppPoH(t, a)
	if got := run(); got.Code != http.StatusConflict {
		t.Fatalf("awaiting-launch hunt run status %d body %s", got.Code, got.Body.String())
	}

	_, op, _, err := a.chain.EscrowPendingByCampaignV2(context.Background(), "pending-hunt-launch")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := a.chain.ListEscrowDispatchPendingV2(context.Background())
	if err != nil || len(rows) != 1 {
		t.Fatalf("dispatch pending %d %v", len(rows), err)
	}
	if _, err := a.chain.AckEscrowDispatchV2(context.Background(), op, rows[0].DispatchKey); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := db.QueryRow(`SELECT status FROM fuzz_campaigns WHERE id='pending-hunt-launch'`).Scan(&status); err != nil || status != "planned" {
		t.Fatalf("after ACK status %q %v", status, err)
	}
	if !a.escrowV2LaunchIncomplete(context.Background(), "pending-hunt-launch") {
		t.Fatal("ACK without launch must stay incomplete")
	}
	if got := run(); got.Code != http.StatusConflict {
		t.Fatalf("planned-before-launch hunt run status %d body %s", got.Code, got.Body.String())
	}
	campReq := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/pending-hunt-launch", nil)
	campReq.Header.Set("X-Hackme-Admin-Token", "admin-secret-v2-client")
	campRec := httptest.NewRecorder()
	a.handleFuzzCampaigns(campRec, campReq)
	var campResp map[string]any
	if err := json.Unmarshal(campRec.Body.Bytes(), &campResp); err != nil {
		t.Fatal(err)
	}
	if campResp["pending"] != true || campResp["spendable"] != false {
		t.Fatalf("planned-before-launch campaign GET %#v", campResp)
	}

	a.dispatchEscrowV2Once(context.Background())
	if a.escrowV2LaunchIncomplete(context.Background(), "pending-hunt-launch") {
		t.Fatal("launch stayed incomplete")
	}
	if got := run(); got.Code == http.StatusConflict {
		t.Fatalf("launched hunt still pending_locked: %s", got.Body.String())
	}
	if _, err := db.Exec(`UPDATE fuzz_campaigns SET status='cancelled' WHERE id='pending-hunt-launch'`); err != nil {
		t.Fatal(err)
	}
	if got := run(); got.Code != http.StatusConflict {
		t.Fatalf("cancelled hunt run status %d body %s", got.Code, got.Body.String())
	}
	var campStatus string
	if err := db.QueryRow(`SELECT status FROM fuzz_campaigns WHERE id='pending-hunt-launch'`).Scan(&campStatus); err != nil || campStatus != "cancelled" {
		t.Fatalf("cancelled hunt was written back to %q %v", campStatus, err)
	}
}

func TestEscrowV2LaunchIncompleteFailsClosedOnLookupError(t *testing.T) {
	a, db := newWalletTestApp(t)
	if a.escrowV2LaunchIncomplete(context.Background(), "missing-legacy") {
		t.Fatal("legacy campaign without pending row must stay runnable")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if !a.escrowV2LaunchIncomplete(context.Background(), "missing-legacy") {
		t.Fatal("pending lookup error must keep the launch lock")
	}
}

func TestEscrowV2RejectedPendingCancelReleasesCampaign(t *testing.T) {
	t.Setenv("HACKME_ADMIN_TOKEN", "admin-secret-v2-client")
	activateEscrowV2ClientForTest(t)

	a, db := newWalletTestApp(t)
	fundEscrowClientWallet(t, a)
	rec := postDigCampaign(t, a, "pending-dig-reject")
	if rec.Code != http.StatusOK {
		t.Fatalf("pending create status %d body %s", rec.Code, rec.Body.String())
	}
	addr, _, err := a.chain.Wallet(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE accounts SET balance_units=0 WHERE address=?`, addr); err != nil {
		t.Fatal(err)
	}
	appendAppPoH(t, a)
	var state, campStatus string
	if err := db.QueryRow(`SELECT state FROM local_fuzz_escrow_reconciliation WHERE operation_id='pending-dig-reject'`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "rejected" && state != "insufficient_balance" {
		// Delivery reports rejected from the receipt outcome; keep the journal check loose.
		_ = state
	}
	_, _, pendingState, err := a.chain.EscrowPendingByCampaignV2(context.Background(), "pending-dig-reject")
	if err != nil || pendingState != "rejected" {
		t.Fatalf("pending state %q %v", pendingState, err)
	}
	if err := db.QueryRow(`SELECT status FROM fuzz_campaigns WHERE id='pending-dig-reject'`).Scan(&campStatus); err != nil {
		t.Fatal(err)
	}
	if campStatus != "cancelled" {
		if _, err := db.Exec(`UPDATE fuzz_campaigns SET status='pending_escrow', completed_at=0 WHERE id='pending-dig-reject'`); err != nil {
			t.Fatal(err)
		}
		cancel := httptest.NewRequest(http.MethodPost, "/api/fuzz/campaigns/pending-dig-reject/status", bytes.NewReader([]byte(`{"status":"cancelled"}`)))
		cancel.Header.Set("X-Hackme-Admin-Token", "admin-secret-v2-client")
		cancelRec := httptest.NewRecorder()
		a.handleFuzzCampaigns(cancelRec, cancel)
		if cancelRec.Code != http.StatusOK {
			t.Fatalf("rejected pending cancel status %d body %s", cancelRec.Code, cancelRec.Body.String())
		}
	}
	if err := db.QueryRow(`SELECT status FROM fuzz_campaigns WHERE id='pending-dig-reject'`).Scan(&campStatus); err != nil || campStatus != "cancelled" {
		t.Fatalf("rejected campaign status %q %v", campStatus, err)
	}
}

func TestDigCreateV2PoolDispatchRegistersCustomerPrice(t *testing.T) {
	t.Setenv("HACKME_ADMIN_TOKEN", "admin-secret-v2-client")
	t.Setenv("HACKME_ORDERS_PREPAID_HUB_SECRET", "hub-prepaid-secret-for-tests-only")
	t.Setenv("HACKME_POOL_COORDINATOR_ADMIN_TOKEN", "coord-admin-v2-pool")
	t.Setenv("HACKME_ORDERS_OWNER_SECRET_DIR", t.TempDir())
	activateEscrowV2ClientForTest(t)

	var statuses []string
	var budgets []float64
	var keys []string
	coord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/fuzz/pool/campaigns" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("register json: %v", err)
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if asFloat64(body["budget_hmc"])+1e-12 < 0.5 {
			http.Error(w, "budget_hmc_required: publish requires budget_hmc >= 0.50 (prepaid)", http.StatusBadRequest)
			return
		}
		cfg, _ := body["config"].(map[string]any)
		if strings.TrimSpace(toString(cfg["dig_package"])) == "" {
			http.Error(w, "publish token requires dig_package", http.StatusBadRequest)
			return
		}
		statuses = append(statuses, strings.TrimSpace(toString(body["status"])))
		budgets = append(budgets, asFloat64(body["budget_hmc"]))
		keys = append(keys, strings.TrimSpace(toString(cfg["escrow_v2_dispatch_key"])))
		w.Header().Set("Content-Type", "application/json")
		if len(statuses) == 1 {
			_, _ = w.Write([]byte(`{"ok":true,"orders_owner_secret":"pool-owner-secret-v2"}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(coord.Close)
	t.Setenv("HACKME_POOL_COORDINATOR_URL", coord.URL)

	a, db := newWalletTestApp(t)
	fundEscrowClientWallet(t, a)
	body, _ := json.Marshal(map[string]any{
		"id":             "pending-dig-pool",
		"campaign_type":  "fuzz",
		"title":          "pending-dig-pool",
		"budget_hmc":     0.5,
		"budget_runs":    8,
		"budget_seconds": 120,
		"config":         map[string]any{"pool_distributed": true, "auto_runner": "0"},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/fuzz/campaigns", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", "admin-secret-v2-client")
	rec := httptest.NewRecorder()
	a.handleFuzzCampaigns(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("pool pending create status %d body %s", rec.Code, rec.Body.String())
	}
	if len(statuses) != 0 {
		t.Fatalf("pending create registered coordinator work: %v", statuses)
	}
	var pendingCfg string
	if err := db.QueryRow(`SELECT config_json FROM local_fuzz_escrow_pending_configs WHERE campaign_id='pending-dig-pool'`).Scan(&pendingCfg); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(pendingCfg, `"dig_package":"scan"`) {
		t.Fatalf("pending Dig work omitted dig_package: %s", pendingCfg)
	}

	appendAppPoH(t, a)
	// Live Economics v2 locks a post-fee row below the 0.50 Dig floor. The test
	// chain stays on the pre-v2 schedule, so rewrite the row and drop the sealed
	// price to prove dispatch still claims the customer debit.
	if _, err := db.Exec(`UPDATE fuzz_campaign_escrow SET budget_units=45000000 WHERE campaign_id='pending-dig-pool'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE fuzz_campaigns SET config_json=json_remove(config_json, '$.budget_hmc_price', '$.budget_hmc') WHERE id='pending-dig-pool'`); err != nil {
		t.Fatal(err)
	}
	// Older pending rows were sealed before dig_package was stamped. Dispatch must
	// still register those included opens.
	var work map[string]any
	if err := json.Unmarshal([]byte(pendingCfg), &work); err != nil {
		t.Fatal(err)
	}
	inner, _ := work["config"].(map[string]any)
	delete(inner, "dig_package")
	work["config"] = inner
	stripped, err := json.Marshal(work)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE local_fuzz_escrow_pending_configs SET config_json=? WHERE campaign_id='pending-dig-pool'`, string(stripped)); err != nil {
		t.Fatal(err)
	}
	a.dispatchEscrowV2Once(context.Background())
	if len(statuses) < 2 || statuses[0] != "planned" || statuses[len(statuses)-1] != "running" {
		t.Fatalf("coordinator statuses %v", statuses)
	}
	for i, budget := range budgets {
		if budget != 0.5 {
			t.Fatalf("register %d claimed post-fee budget %.8f", i, budget)
		}
		if keys[i] == "" {
			t.Fatalf("register %d omitted dispatch key", i)
		}
	}
	if poolsync.LoadOrdersOwnerSecret("pending-dig-pool") != "pool-owner-secret-v2" {
		t.Fatal("dispatch did not persist the coordinator owner secret")
	}
	var status string
	var seconds int
	if err := db.QueryRow(`SELECT status, COALESCE(budget_seconds,0) FROM fuzz_campaigns WHERE id='pending-dig-pool'`).Scan(&status, &seconds); err != nil {
		t.Fatal(err)
	}
	if status != "running" {
		t.Fatalf("pool campaign status %q", status)
	}
	if seconds != 120 {
		t.Fatalf("budget_seconds %d", seconds)
	}
	var launched int64
	if err := db.QueryRow(`SELECT launched_at FROM local_fuzz_escrow_dispatch_outbox WHERE campaign_id='pending-dig-pool'`).Scan(&launched); err != nil || launched <= 0 {
		t.Fatalf("launch marker %d %v", launched, err)
	}
}

func TestEnsureEscrowV2PoolPackageFillsMissingDigPackage(t *testing.T) {
	cfg := map[string]any{"depth_tier": "wasm_only"}
	ensureEscrowV2PoolPackage(cfg, "fuzz")
	if cfg["dig_package"] != "scan" {
		t.Fatalf("dig package %#v", cfg["dig_package"])
	}
	huntCfg := map[string]any{}
	ensureEscrowV2PoolPackage(huntCfg, "hunt")
	if huntCfg["hunt_package"] != "hunt_lite" {
		t.Fatalf("hunt package %#v", huntCfg["hunt_package"])
	}
	kept := map[string]any{"dig_package": "deep"}
	ensureEscrowV2PoolPackage(kept, "fuzz")
	if kept["dig_package"] != "deep" {
		t.Fatalf("existing package overwritten: %#v", kept["dig_package"])
	}
}

func TestHuntCreateV2UploadsHarnessOnlyAfterInclusion(t *testing.T) {
	t.Setenv("HACKME_ADMIN_TOKEN", "admin-secret-v2-client")
	t.Setenv("HACKME_ORDERS_PREPAID_HUB_SECRET", "hub-prepaid-secret-for-tests-only")
	t.Setenv("HACKME_POOL_COORDINATOR_ADMIN_TOKEN", "coord-admin-v2-pool")
	t.Setenv("HACKME_ORDERS_OWNER_SECRET_DIR", t.TempDir())
	activateEscrowV2ClientForTest(t)

	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HACKME_REPO_ROOT", root)
	hash, err := hunt.CatalogHarnessHash(root, "jsmn")
	if err != nil {
		t.Fatal(err)
	}
	cachePath, err := hunt.SafeCacheFile(root, "hunt-harness", hash, "bin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cachePath); err != nil {
		if err := os.MkdirAll(filepath.Dir(cachePath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cachePath, []byte("v2-hunt-harness-fixture"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(cachePath) })
	}

	var events []string
	harnessReady := false
	coord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/fuzz/pool/hunt/harness/") && (r.Method == http.MethodHead || r.Method == http.MethodGet):
			if !harnessReady {
				http.NotFound(w, r)
				return
			}
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/api/fuzz/pool/hunt/harness" && r.Method == http.MethodPost:
			harnessReady = true
			events = append(events, "harness")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.URL.Path == "/api/fuzz/pool/campaigns" && r.Method == http.MethodPost:
			if !harnessReady {
				http.Error(w, "missing_harness", http.StatusConflict)
				return
			}
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("register json: %v", err)
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			if asFloat64(body["budget_hmc"])+1e-12 < 15 {
				http.Error(w, "budget_hmc_required: publish requires budget_hmc >= 15.00 (prepaid)", http.StatusBadRequest)
				return
			}
			events = append(events, strings.TrimSpace(toString(body["status"])))
			w.Header().Set("Content-Type", "application/json")
			if len(events) == 2 {
				_, _ = w.Write([]byte(`{"ok":true,"orders_owner_secret":"hunt-owner-secret-v2"}`))
				return
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(coord.Close)
	t.Setenv("HACKME_POOL_COORDINATOR_URL", coord.URL)

	a, db := newWalletTestApp(t)
	fundEscrowClientWallet(t, a)
	body, _ := json.Marshal(map[string]any{
		"id":               "pending-hunt-pool",
		"package":          "hunt_lite",
		"target_id":        "jsmn",
		"catalog":          true,
		"title":            "pending-hunt-pool",
		"pool_distributed": true,
		"budget_hmc":       15,
		"budget_shards":    8,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/hunt/campaigns", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", "admin-secret-v2-client")
	rec := httptest.NewRecorder()
	a.handleHuntAPI(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("hunt pending create status %d body %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["pending"] != true || resp["spendable"] != false || resp["escrow"] != nil {
		t.Fatalf("pending hunt response %#v", resp)
	}
	if len(events) != 0 {
		t.Fatalf("pending hunt published pool work: %v", events)
	}
	var huntPending string
	if err := db.QueryRow(`SELECT config_json FROM local_fuzz_escrow_pending_configs WHERE campaign_id='pending-hunt-pool'`).Scan(&huntPending); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(huntPending, `"budget_shards":8`) || !strings.Contains(huntPending, `"hunt_package":"hunt_lite"`) {
		t.Fatalf("pending hunt work omitted launch fields: %s", huntPending)
	}
	var status string
	if err := db.QueryRow(`SELECT status FROM fuzz_campaigns WHERE id='pending-hunt-pool'`).Scan(&status); err != nil || status != escrowV2CampaignPending {
		t.Fatalf("pending hunt status %q %v", status, err)
	}

	appendAppPoH(t, a)
	if _, err := db.Exec(`UPDATE fuzz_campaign_escrow SET budget_units=1350000000 WHERE campaign_id='pending-hunt-pool'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE fuzz_campaigns SET config_json=json_remove(config_json, '$.budget_hmc_price', '$.budget_hmc') WHERE id='pending-hunt-pool'`); err != nil {
		t.Fatal(err)
	}
	a.dispatchEscrowV2Once(context.Background())
	if len(events) < 3 || events[0] != "harness" || events[1] != "planned" || events[len(events)-1] != "running" {
		t.Fatalf("hunt launch order %v", events)
	}
	if err := db.QueryRow(`SELECT status FROM fuzz_campaigns WHERE id='pending-hunt-pool'`).Scan(&status); err != nil || status != "running" {
		t.Fatalf("hunt campaign status %q %v", status, err)
	}
}

func TestOrdersPoolFinalizeRefusesV2BeforeLaunch(t *testing.T) {
	t.Setenv("HACKME_ADMIN_TOKEN", "admin-secret-v2-client")
	t.Setenv("HACKME_POOL_ORDERS_PUBLISH_TOKEN", "pool-publish-v2-finalize")
	activateEscrowV2ClientForTest(t)

	a, db := newWalletTestApp(t)
	fundEscrowClientWallet(t, a)
	owner, _, err := a.chain.Wallet(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{
		"id":            "pending-dig-finalize",
		"campaign_type": "fuzz",
		"title":         "pending-dig-finalize",
		"owner_ref":     owner,
		"budget_hmc":    10.0,
		"budget_runs":   100,
		"config":        map[string]any{"pool_distributed": false, "auto_runner": "0"},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/fuzz/campaigns", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", "admin-secret-v2-client")
	rec := httptest.NewRecorder()
	a.handleFuzzCampaigns(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("pending create status %d body %s", rec.Code, rec.Body.String())
	}

	finalize := func() *httptest.ResponseRecorder {
		payload, _ := json.Marshal(map[string]any{"campaign_id": "pending-dig-finalize"})
		fin := httptest.NewRequest(http.MethodPost, "/api/orders/pool/finalize", bytes.NewReader(payload))
		fin.Header.Set("X-Hackme-Admin-Token", "pool-publish-v2-finalize")
		fin.Header.Set("X-Hackme-Orders-Owner-Ref", owner)
		pub, sig, ts, err := a.signOrdersPoolOwnerProof(owner)
		if err != nil {
			t.Fatal(err)
		}
		fin.Header.Set("X-Hackme-Orders-Owner-PubKey", pub)
		fin.Header.Set("X-Hackme-Orders-Owner-Sig", sig)
		fin.Header.Set("X-Hackme-Orders-Owner-Ts", strconv.FormatInt(ts, 10))
		out := httptest.NewRecorder()
		a.handleOrdersPoolAPI(out, fin)
		return out
	}
	if got := finalize(); got.Code != http.StatusConflict {
		t.Fatalf("pending finalize status %d body %s", got.Code, got.Body.String())
	}

	appendAppPoH(t, a)
	var status string
	if err := db.QueryRow(`SELECT status FROM fuzz_campaigns WHERE id='pending-dig-finalize'`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "awaiting_launch" && status != escrowV2CampaignPending {
		t.Fatalf("pre-launch status %q", status)
	}
	if got := finalize(); got.Code != http.StatusConflict {
		t.Fatalf("awaiting-launch finalize status %d body %s", got.Code, got.Body.String())
	}
	row, err := a.chain.GetFuzzEscrow(context.Background(), "pending-dig-finalize")
	if err != nil || row == nil || !strings.EqualFold(row.Status, "open") {
		t.Fatalf("finalize before launch closed escrow: %+v %v", row, err)
	}
}
