package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hackme/internal/poolfuzz"
	"hackme/internal/sandbox"
	"hackme/internal/store"
)

func TestPublicCoordinatorStatsOmitsNestedBudgetInternals(t *testing.T) {
	wm := testWorkManagerBare()
	mux := http.NewServeMux()
	addWorkRoutes(mux, "admin-tok", "worker-tok", false, nil, wm, nil)

	req := httptest.NewRequest(http.MethodGet, "/api/work/stats", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("public stats status=%d body=%s", rec.Code, rec.Body.String())
	}
	var pub map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &pub); err != nil {
		t.Fatal(err)
	}
	if pb, ok := pub["pool_budget"].(map[string]any); ok {
		for _, k := range []string{"remaining_today_hmc", "available_now_hmc", "burst_sec", "budget_clip_events", "block_sec"} {
			if _, has := pb[k]; has {
				t.Fatalf("public pool_budget must omit %s: %#v", k, pb)
			}
		}
	}
	if sp, ok := pub["sup_policy"].(map[string]any); ok {
		for _, k := range []string{"v2_rate_of_hmc", "chain_sup_per_block", "admin_mint_retired", "rate_of_hmc", "streak_sec", "daily_cap_ratio", "sup_accrued_today"} {
			if _, has := sp[k]; has {
				t.Fatalf("public sup_policy must omit %s: %#v", k, sp)
			}
		}
	}

	req = httptest.NewRequest(http.MethodGet, "/api/work/stats?details=1", nil)
	req.Header.Set("X-Hackme-Admin-Token", "admin-tok")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin stats status=%d", rec.Code)
	}
	var admin map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &admin); err != nil {
		t.Fatal(err)
	}
	pb, _ := admin["pool_budget"].(map[string]any)
	if pb == nil {
		t.Fatal("admin details must keep pool_budget")
	}
	if _, ok := pb["budget_clip_events"]; !ok {
		t.Fatalf("admin pool_budget must keep clip events: %#v", pb)
	}
	sp, _ := admin["sup_policy"].(map[string]any)
	if sp == nil {
		t.Fatal("admin details must keep sup_policy")
	}
	if _, ok := sp["daily_cap_ratio"]; !ok {
		t.Fatalf("admin sup_policy must keep daily_cap_ratio: %#v", sp)
	}
}

func TestClaimPossessionRejectsEmptyCallerIPWhenOwnerRecorded(t *testing.T) {
	wm := &workManager{
		hybridSignerStrict: true,
		worker: map[string]workerPayoutStat{
			"victim-rig": {LastClientIP: "203.0.113.10", LastSeenUnix: time.Now().Unix()},
		},
		claimNonceSeen: map[string]uint64{},
	}
	_, reason := wm.checkClaimPossession("victim-rig", "", "", "", 0, 1000, "poh", "")
	if reason != "claim_signature_required" {
		t.Fatalf("empty caller IP must fail once owner IP is recorded: %q", reason)
	}
}

func TestSignedFuzzSubmitStampsLastClientIP(t *testing.T) {
	t.Setenv("HACKME_POOL_HUNT_REPLAY", "0")
	t.Setenv("HACKME_POOL_HUNT_REPLAY_ASYNC", "0")
	t.Setenv("HACKME_HUNT_COVERAGE_ENGINE", "0")

	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "submit-ip.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	pf := &poolfuzz.Service{DB: db}
	cfg := map[string]any{
		"pool_distributed": true,
		"check_semantics":  "pow_gate",
		"wasm_check_hex":   sandbox.MinimalGateWasmHex,
	}
	if err := pf.RegisterCampaign(ctx, poolfuzz.Campaign{ID: "ip-camp", CampaignType: "property", Status: "running", BudgetRuns: 1, Config: cfg}); err != nil {
		t.Fatal(err)
	}
	_ = pf.EnsureWorkItems(ctx, "ip-camp", time.Now().Unix())
	w, ok, err := pf.Claim(ctx, "ip-w1", time.Now().Unix())
	if err != nil || !ok {
		t.Fatalf("claim ok=%v err=%v", ok, err)
	}

	pub, priv, _ := ed25519.GenerateKey(nil)
	wm := &workManager{
		hybridSignerEnabled:  true,
		claimPerMin:          60,
		submitPerMin:         60,
		acceptedSubmitNonces: make(map[string]struct{}),
		signedSubmitNonceMax: make(map[string]uint64),
		abuse:                make(map[string]workerAbuseState),
		ipAbuse:              make(map[string]workerAbuseState),
		worker:               map[string]workerPayoutStat{},
		dropReasonCount:      make(map[string]uint64),
	}
	mux := http.NewServeMux()
	addFuzzPoolRoutes(mux, "admin-tok", "worker-tok", "", false, wm, pf)

	payload := poolfuzz.SubmitSignPayload{
		WorkerID: "ip-w1", CampaignID: w.CampaignID, ItemID: w.ItemID,
		InputN: w.InputN, ActualInput: w.ActualInput, CheckResult: 0, SubmitNonce: 1,
	}
	sig := ed25519.Sign(priv, poolfuzz.CanonicalSubmitBytes(payload))
	body, _ := json.Marshal(map[string]any{
		"worker_id": "ip-w1", "campaign_id": w.CampaignID, "item_id": w.ItemID,
		"input_n": w.InputN, "actual_input": w.ActualInput, "check_result": 0,
		"submit_nonce": 1,
		"miner_pubkey": hex.EncodeToString(pub), "miner_sig": hex.EncodeToString(sig),
		"miner_address": signerAddr(pub),
	})
	req := httptest.NewRequest(http.MethodPost, "/api/fuzz/work/submit", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", "worker-tok")
	req.RemoteAddr = "203.0.113.44:9"
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK && rec.Code != http.StatusAccepted {
		t.Fatalf("signed submit status=%d body=%s", rec.Code, rec.Body.String())
	}
	wm.mu.Lock()
	got := wm.worker["ip-w1"].LastClientIP
	wm.mu.Unlock()
	if got != "203.0.113.44" {
		t.Fatalf("accepted signed fuzz submit must stamp LastClientIP, got %q", got)
	}
}

func TestSubmitBatchAppliesInMemoryPayoutLock(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "batch-lock.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	pf := &poolfuzz.Service{DB: db}
	cfg := map[string]any{
		"pool_distributed": true,
		"check_semantics":  "pow_gate",
		"wasm_check_hex":   sandbox.MinimalGateWasmHex,
	}
	if err := pf.RegisterCampaign(ctx, poolfuzz.Campaign{ID: "batch-camp", CampaignType: "property", Status: "running", BudgetRuns: 1, Config: cfg}); err != nil {
		t.Fatal(err)
	}
	_ = pf.EnsureWorkItems(ctx, "batch-camp", time.Now().Unix())
	w, ok, err := pf.Claim(ctx, "batch-w1", time.Now().Unix())
	if err != nil || !ok {
		t.Fatalf("claim ok=%v err=%v", ok, err)
	}

	victimPub, _, _ := ed25519.GenerateKey(nil)
	atkPub, atkPriv, _ := ed25519.GenerateKey(nil)
	wm := &workManager{
		hybridSignerEnabled:  true,
		submitPerMin:         60,
		acceptedSubmitNonces: make(map[string]struct{}),
		signedSubmitNonceMax: make(map[string]uint64),
		abuse:                make(map[string]workerAbuseState),
		ipAbuse:              make(map[string]workerAbuseState),
		worker:               map[string]workerPayoutStat{"batch-w1": {PayoutAddress: signerAddr(victimPub)}},
		dropReasonCount:      make(map[string]uint64),
	}
	mux := http.NewServeMux()
	addFuzzPoolRoutes(mux, "admin-tok", "worker-tok", "", false, wm, pf)

	payload := poolfuzz.SubmitSignPayload{
		WorkerID: "batch-w1", CampaignID: w.CampaignID, ItemID: w.ItemID,
		InputN: w.InputN, ActualInput: w.ActualInput, CheckResult: 0, SubmitNonce: 1,
	}
	sig := ed25519.Sign(atkPriv, poolfuzz.CanonicalSubmitBytes(payload))
	body, _ := json.Marshal(map[string]any{
		"worker_id": "batch-w1",
		"items": []map[string]any{{
			"campaign_id": w.CampaignID, "item_id": w.ItemID,
			"input_n": w.InputN, "actual_input": w.ActualInput, "check_result": 0,
			"submit_nonce": 1,
			"miner_pubkey": hex.EncodeToString(atkPub), "miner_sig": hex.EncodeToString(sig),
			"miner_address": signerAddr(atkPub),
		}},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/fuzz/work/submit_batch", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", "worker-tok")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("batch status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	results, _ := out["results"].([]any)
	if len(results) != 1 {
		t.Fatalf("results=%v", out)
	}
	row, _ := results[0].(map[string]any)
	if row["error"] != "payout_address_locked" {
		t.Fatalf("in-memory payout lock must reject batch submit: %#v", row)
	}
}

func TestHuntReplayStatusBindsOwnerAndCallerIP(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "replay-st.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	pf := &poolfuzz.Service{DB: db}
	now := time.Now().Unix()
	if err := pf.RegisterCampaign(ctx, poolfuzz.Campaign{
		ID: "rp-camp", CampaignType: "hunt", Status: "running", BudgetRuns: 1,
		Config: map[string]any{"pool_distributed": true, "work_kind": "hunt_shard", "campaign_type": "hunt"},
	}); err != nil {
		t.Fatal(err)
	}
	_ = pf.EnsureWorkItems(ctx, "rp-camp", now)
	var itemID int64
	if err := db.QueryRowContext(ctx, `SELECT id FROM fuzz_work_items WHERE campaign_id=? LIMIT 1`, "rp-camp").Scan(&itemID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE fuzz_work_items SET status='leased', lease_owner=?, lease_until=? WHERE id=?`, "owner-w", now+60, itemID); err != nil {
		t.Fatal(err)
	}
	wm := &workManager{worker: map[string]workerPayoutStat{
		"owner-w": {LastClientIP: "203.0.113.10"},
	}}
	mux := http.NewServeMux()
	addFuzzPoolRoutes(mux, "admin-tok", "worker-tok", "", false, wm, pf)

	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/work/replay-status?campaign_id=rp-camp&item_id="+itoa64(itemID)+"&worker_id=owner-w", nil)
	req.Header.Set("X-Hackme-Admin-Token", "worker-tok")
	req.RemoteAddr = "198.51.100.9:9"
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("foreign IP must not read replay status, got %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/fuzz/work/replay-status?campaign_id=rp-camp&item_id="+itoa64(itemID)+"&worker_id=thief", nil)
	req.Header.Set("X-Hackme-Admin-Token", "worker-tok")
	req.RemoteAddr = "203.0.113.10:9"
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("foreign worker must not read replay status, got %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/fuzz/work/replay-status?campaign_id=rp-camp&item_id="+itoa64(itemID)+"&worker_id=owner-w", nil)
	req.Header.Set("X-Hackme-Admin-Token", "worker-tok")
	req.RemoteAddr = "203.0.113.10:9"
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner IP must read replay status, got %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/fuzz/work/replay-status?campaign_id=rp-camp&item_id="+itoa64(itemID), nil)
	req.Header.Set("X-Hackme-Admin-Token", "admin-tok")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin must read replay status, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestCorpusSnapshotCatalogHideStoreErrors(t *testing.T) {
	mux, pf, id, itemID := corpusDeltaMux(t)
	if pf == nil || pf.DB == nil {
		t.Fatal("missing service")
	}
	_ = pf.DB.Close()

	body, _ := json.Marshal(map[string]any{"worker_id": "w1", "campaign_id": id, "item_id": itemID})
	deltaBody, _ := json.Marshal(map[string]any{
		"worker_id": "w1", "campaign_id": id, "item_id": itemID, "namespace": "research:jsmn",
	})
	for _, tc := range []struct {
		path string
		body []byte
	}{
		{"/api/fuzz/work/corpus_snapshot", body},
		{"/api/fuzz/work/catalog_seeds", body},
		{"/api/fuzz/work/catalog_publish", body},
		{"/api/fuzz/work/corpus_delta", deltaBody},
	} {
		req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Hackme-Admin-Token", "worker-tok")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		got := rec.Body.String()
		if strings.Contains(strings.ToLower(got), "sql:") || strings.Contains(got, "database is closed") {
			t.Fatalf("%s leaked store error: %s", tc.path, got)
		}
		if rec.Code == http.StatusOK {
			t.Fatalf("%s succeeded on closed db", tc.path)
		}
	}
}

func TestCorpusPublicReasonKeepsLeaseSignal(t *testing.T) {
	if got := corpusPublicReason(fmt.Errorf("poolfuzz: research corpus_delta requires active lease")); got != "requires active lease" {
		t.Fatalf("catalog/delta lease reason=%q", got)
	}
	if got := corpusPublicReason(fmt.Errorf("poolfuzz: corpus snapshot requires active lease")); got != "corpus snapshot requires active lease" {
		t.Fatalf("snapshot lease reason=%q", got)
	}
	if got := corpusPublicReason(fmt.Errorf("sql: database is closed")); got != "corpus request failed" {
		t.Fatalf("store error must stay generic, got %q", got)
	}
}

func itoa64(n int64) string {
	return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(
		jsonNumber(n), "\n", ""), " ", ""))
}

func jsonNumber(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
