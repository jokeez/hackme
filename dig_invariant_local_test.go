package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"hackme/internal/chain"
	"hackme/internal/fuzzengine"
)

const (
	invWasmRet0 = "0061736d0100000001060160017e017f0302010007090105636865636b00000a0601040041000b"
	invWasmRet1 = "0061736d0100000001060160017e017f0302010007090105636865636b00000a0601040041010b"
	invWasmRet2 = "0061736d0100000001060160017e017f0302010007090105636865636b00000a0601040041020b"
	invWasmLoop = "0061736d0100000001060160017e017f0302010007090105636865636b00000a14011200200050044041010f0b03400c000b41010b"
)

func startLocalInvariantCampaign(t *testing.T, a *app, id, wasmHex string) string {
	t.Helper()
	pool := false
	poh := false
	body, _ := json.Marshal(map[string]any{
		"title":            id,
		"campaign_id":      id,
		"order_id":         "order-" + id,
		"budget_hmc":       5.0,
		"budget_runs":      8,
		"budget_seconds":   60,
		"wasm_check_hex":   wasmHex,
		"guard_pack":       "malformed_state",
		"dig_package":      "scan",
		"create_poh_order": poh,
		"pool_distributed": pool,
		"mutation_rounds":  0,
		"exec_per_unit":    1,
		"seed_corpus":      []uint64{1},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/security-audit", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", "dig-inv-admin")
	rec := httptest.NewRecorder()
	a.rlHits = make(map[string]rateSlot)
	a.rlBan = make(map[string]int64)
	a.handleSecurityAudit(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("security-audit %d: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	tok, _ := resp["customer_report_token"].(string)
	if tok == "" {
		t.Fatalf("missing report token: %v", resp)
	}
	return tok
}

func autorunUntil(t *testing.T, a *app, campaignID string, wantFindings bool) {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if err := a.fuzzAutoRunnerTick(ctx); err != nil {
			t.Logf("autorun tick: %v", err)
		}
		var runs, findings int
		_ = a.db.QueryRowContext(ctx, `SELECT COALESCE(json_extract(summary_json,'$.runs_done'),0) FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&runs)
		_ = a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_findings WHERE campaign_id=?`, campaignID).Scan(&findings)
		if wantFindings && findings >= 1 && runs >= 1 {
			return
		}
		if !wantFindings && runs >= 8 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("campaign %s did not finish autorun", campaignID)
}

func TestLocalDigInvariantNodeRecheck(t *testing.T) {
	a, db := newWalletTestApp(t)
	addr, _, _ := a.chain.Wallet(context.Background())
	units := chain.HMCToUnits(50)
	if _, err := db.ExecContext(context.Background(), `UPDATE wallet SET balance_hmc=50, balance_units=? WHERE id=1`, units); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(context.Background(), `UPDATE accounts SET balance_units=? WHERE address=?`, units, addr); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HACKME_ADMIN_TOKEN", "dig-inv-admin")
	t.Setenv("HACKME_POOL_COORDINATOR_URL", "")
	t.Setenv("HACKME_FUZZ_AUTORUN", "0")
	t.Setenv("HACKME_FUZZ_WORK_TIMEOUT_MS", "350")

	tokMiss := startLocalInvariantCampaign(t, a, "campaign-inv-miss", invWasmRet1)
	autorunUntil(t, a, "campaign-inv-miss", false)
	var missN int
	_ = db.QueryRow(`SELECT COUNT(*) FROM fuzz_findings WHERE campaign_id=?`, "campaign-inv-miss").Scan(&missN)
	if missN != 0 {
		t.Fatalf("holding invariant must stay CLEAN, findings=%d", missN)
	}
	gateMiss := getGate(t, a, "campaign-inv-miss", tokMiss, "min_runs_done=1")
	if gateMiss["pass"] != true {
		t.Fatalf("CLEAN invariant smoke should pass the gate: %+v", gateMiss)
	}
	if note, _ := gateMiss["assurance_note"].(string); note == "" || !invNoteOK(note) {
		t.Fatalf("assurance_note=%q", note)
	}

	tokHit := startLocalInvariantCampaign(t, a, "campaign-inv-hit", invWasmRet0)
	autorunUntil(t, a, "campaign-inv-hit", true)
	var hitType string
	if err := db.QueryRow(`SELECT finding_type FROM fuzz_findings WHERE campaign_id=? LIMIT 1`, "campaign-inv-hit").Scan(&hitType); err != nil {
		t.Fatal(err)
	}
	if hitType != fuzzengine.FindingInvariantBreak {
		t.Fatalf("hit type=%q", hitType)
	}
	gateHit := getGate(t, a, "campaign-inv-hit", tokHit, "")
	if gateHit["pass"] != false {
		t.Fatalf("rechecked invariant_break must fail the gate: %+v", gateHit)
	}

	_ = startLocalInvariantCampaign(t, a, "campaign-inv-ret2", invWasmRet2)
	autorunUntil(t, a, "campaign-inv-ret2", true)
	var ret2Type string
	if err := db.QueryRow(`SELECT finding_type FROM fuzz_findings WHERE campaign_id=? LIMIT 1`, "campaign-inv-ret2").Scan(&ret2Type); err != nil {
		t.Fatal(err)
	}
	if ret2Type != fuzzengine.FindingInvariantFailClose {
		t.Fatalf("malformed return type=%q", ret2Type)
	}

	_ = startLocalInvariantCampaign(t, a, "campaign-inv-timeout", invWasmLoop)
	autorunUntil(t, a, "campaign-inv-timeout", true)
	var toType string
	if err := db.QueryRow(`SELECT finding_type FROM fuzz_findings WHERE campaign_id=? LIMIT 1`, "campaign-inv-timeout").Scan(&toType); err != nil {
		t.Fatal(err)
	}
	if toType != fuzzengine.FindingInvariantFailClose {
		t.Fatalf("timeout type=%q", toType)
	}
}

func invNoteOK(s string) bool {
	return bytes.Contains([]byte(s), []byte("not a proof")) && bytes.Contains([]byte(s), []byte("not a full audit"))
}
