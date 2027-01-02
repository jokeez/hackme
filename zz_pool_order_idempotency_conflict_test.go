package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hackme/internal/fuzzingcli"
	"hackme/internal/sandbox"
)

func poolOrderTestDefaultScanWasm(t *testing.T) string {
	t.Helper()
	_, wasm, _, err := fuzzingcli.ResolveDigGuardWasm(fuzzingcli.DiscoverRepoRoot(), "scan_smoke", "")
	if err != nil || strings.TrimSpace(wasm) == "" {
		t.Fatalf("scan_smoke default wasm: %v", err)
	}
	return strings.ToLower(strings.TrimSpace(wasm))
}

func insertLegacyPoolOrderNoFingerprint(t *testing.T, a *app, id, title string) {
	t.Helper()
	now := time.Now().Unix()
	cfg := marshalMapJSON(map[string]any{
		"hub_pool": true, "pool_distributed": true, "auto_runner": "0",
	})
	_, err := a.db.Exec(`INSERT INTO fuzz_campaigns
		(id, campaign_type, status, title, description, owner_ref, task_id, target_ref, budget_runs, budget_seconds, config_json, summary_json, report_token_hash, report_token_issued_at, created_at, started_at, completed_at)
		VALUES (?, 'property', 'completed', ?, '', ?, '', '', 64, 3600, ?, '{}', '', 0, ?, ?, 0)`,
		id, title, a.signer.Address(), cfg, now, now)
	if err != nil {
		t.Fatal(err)
	}
}

func poolOrderAdminPOST(t *testing.T, a *app, tok string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/orders/pool-order", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", tok)
	rec := httptest.NewRecorder()
	a.handleOrdersPoolOrder(rec, req)
	return rec
}

func insertSettledPoolOrder(t *testing.T, a *app, id, title, pkg, storedOrder string, pending bool) {
	t.Helper()
	now := time.Now().Unix()
	cfg := map[string]any{
		"orders_pool_mirror": true,
		"pool_distributed":   true,
		"funding_tx_hash":    "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"pool_claim_order":   storedOrder,
		"dig_package":        pkg,
		"budget_hmc":         1.0,
	}
	status := "running"
	if pending {
		cfg["pool_claim_pending"] = true
		status = "planned"
	}
	_, err := a.db.Exec(`INSERT INTO fuzz_campaigns
		(id, campaign_type, status, title, description, owner_ref, task_id, target_ref, budget_runs, budget_seconds, config_json, summary_json, report_token_hash, report_token_issued_at, created_at, started_at, completed_at)
		VALUES (?, 'property', ?, ?, '', ?, '', '', 64, 900, ?, '{"payment":"paid on chain to the hub escrow"}', '', 0, ?, ?, 0)`,
		id, status, title, a.signer.Address(), marshalMapJSON(cfg), now, now)
	if err != nil {
		t.Fatal(err)
	}
}

func TestPoolOrderSameParamsReplayIdempotent(t *testing.T) {
	a, _ := newWalletTestApp(t)
	tok := "pool-order-id-admin"
	t.Setenv("HACKME_ADMIN_TOKEN", tok)
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", "http://127.0.0.1:9")
	stored := marshalMapJSON(map[string]any{
		"dig_package": "scan", "title": "cli-dig", "campaign_id": "dig-cli-fixed1",
		"wasm_check_hex": sandbox.MinimalGateWasmHex,
	})
	insertSettledPoolOrder(t, a, "dig-cli-fixed1", "cli-dig", "scan", stored, false)
	rec := poolOrderAdminPOST(t, a, tok, map[string]any{
		"dig_package": "scan", "title": "cli-dig", "campaign_id": "dig-cli-fixed1",
		"wasm_check_hex": sandbox.MinimalGateWasmHex,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("same-params replay HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["idempotent"] != true || got["campaign_id"] != "dig-cli-fixed1" {
		t.Fatalf("same-params replay: %v", got)
	}
}

func TestPoolOrderSettledDifferentParamsConflict(t *testing.T) {
	a, db := newWalletTestApp(t)
	tok := "pool-order-id-admin"
	t.Setenv("HACKME_ADMIN_TOKEN", tok)
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", "http://127.0.0.1:9")
	stored := marshalMapJSON(map[string]any{
		"dig_package": "scan", "title": "cli-dig", "campaign_id": "dig-cli-fixed1",
		"wasm_check_hex": sandbox.MinimalGateWasmHex,
	})
	insertSettledPoolOrder(t, a, "dig-cli-fixed1", "cli-dig", "scan", stored, false)
	var beforeTitle, beforeCfg string
	if err := db.QueryRow(`SELECT title, config_json FROM fuzz_campaigns WHERE id=?`, "dig-cli-fixed1").Scan(&beforeTitle, &beforeCfg); err != nil {
		t.Fatal(err)
	}
	rec := poolOrderAdminPOST(t, a, tok, map[string]any{
		"dig_package": "audit", "title": "different-title", "campaign_id": "dig-cli-fixed1",
		"wasm_check_hex": sandbox.MinimalGateWasmHex,
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("settled different params HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["code"] != "idempotency_conflict" {
		t.Fatalf("want idempotency_conflict, got %v", got)
	}
	var afterTitle, afterCfg, status string
	if err := db.QueryRow(`SELECT title, config_json, status FROM fuzz_campaigns WHERE id=?`, "dig-cli-fixed1").Scan(&afterTitle, &afterCfg, &status); err != nil {
		t.Fatal(err)
	}
	if afterTitle != beforeTitle || afterCfg != beforeCfg || status != "running" {
		t.Fatalf("conflict mutated stored order title=%s status=%s", afterTitle, status)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM fuzz_campaigns`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("conflict created extra campaigns: %d", n)
	}
}

func TestPoolOrderInFlightDifferentParamsConflict(t *testing.T) {
	a, db := newWalletTestApp(t)
	tok := "pool-order-id-admin"
	t.Setenv("HACKME_ADMIN_TOKEN", tok)
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", "http://127.0.0.1:9")
	stored := marshalMapJSON(map[string]any{
		"dig_package": "scan", "title": "cli-dig", "campaign_id": "dig-cli-inflight1",
		"wasm_check_hex": sandbox.MinimalGateWasmHex,
	})
	insertSettledPoolOrder(t, a, "dig-cli-inflight1", "cli-dig", "scan", stored, true)
	rec := poolOrderAdminPOST(t, a, tok, map[string]any{
		"dig_package": "deep", "title": "other", "campaign_id": "dig-cli-inflight1",
		"wasm_check_hex": sandbox.MinimalGateWasmHex,
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("in-flight different params HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["code"] != "idempotency_conflict" {
		t.Fatalf("want idempotency_conflict, got %v", got)
	}
	var status, cfgRaw string
	if err := db.QueryRow(`SELECT status, config_json FROM fuzz_campaigns WHERE id=?`, "dig-cli-inflight1").Scan(&status, &cfgRaw); err != nil {
		t.Fatal(err)
	}
	if status != "planned" {
		t.Fatalf("in-flight conflict changed status to %s", status)
	}
	cfg := parseMapJSON(cfgRaw)
	if !truthy(cfg["pool_claim_pending"]) {
		t.Fatal("in-flight conflict cleared pool_claim_pending")
	}
}

func TestPoolOrderLegacyWasmConflictWithoutClaimOrder(t *testing.T) {
	a, db := newWalletTestApp(t)
	tok := "pool-order-id-admin"
	t.Setenv("HACKME_ADMIN_TOKEN", tok)
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", "http://127.0.0.1:9")
	now := time.Now().Unix()
	cfg := marshalMapJSON(map[string]any{
		"orders_pool_mirror": true,
		"pool_distributed":   true,
		"dig_package":        "scan",
		"wasm_check_hex":     sandbox.MinimalGateWasmHex,
		"budget_hmc":         1.0,
	})
	_, err := db.Exec(`INSERT INTO fuzz_campaigns
		(id, campaign_type, status, title, description, owner_ref, task_id, target_ref, budget_runs, budget_seconds, config_json, summary_json, report_token_hash, report_token_issued_at, created_at, started_at, completed_at)
		VALUES (?, 'property', 'running', 'cli-dig', '', ?, '', '', 64, 900, ?, '{"payment":"paid on chain to the hub escrow"}', '', 0, ?, ?, 0)`,
		"dig-cli-legacy-wasm", a.signer.Address(), cfg, now, now)
	if err != nil {
		t.Fatal(err)
	}
	otherWasm := "0061736d0100000001060160017e017f0302010007090105636865636b00000a0601040041000b"
	rec := poolOrderAdminPOST(t, a, tok, map[string]any{
		"dig_package": "scan", "title": "cli-dig", "campaign_id": "dig-cli-legacy-wasm",
		"wasm_check_hex": otherWasm,
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("legacy wasm mismatch HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["code"] != "idempotency_conflict" {
		t.Fatalf("want idempotency_conflict, got %v", got)
	}
}

func TestPoolOrderEmptySeedsMatchOmitted(t *testing.T) {
	a, _ := newWalletTestApp(t)
	tok := "pool-order-id-admin"
	t.Setenv("HACKME_ADMIN_TOKEN", tok)
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", "http://127.0.0.1:9")
	stored := marshalMapJSON(map[string]any{
		"dig_package": "scan", "title": "cli-dig", "campaign_id": "dig-cli-seeds1",
		"wasm_check_hex": sandbox.MinimalGateWasmHex,
	})
	insertSettledPoolOrder(t, a, "dig-cli-seeds1", "cli-dig", "scan", stored, false)
	rec := poolOrderAdminPOST(t, a, tok, map[string]any{
		"dig_package": "scan", "title": "cli-dig", "campaign_id": "dig-cli-seeds1",
		"wasm_check_hex": sandbox.MinimalGateWasmHex, "seed_byte_corpus": []string{},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("empty seeds retry HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["idempotent"] != true {
		t.Fatalf("empty seeds must replay: %v", got)
	}
}

func TestPoolOrderKindAndTargetFingerprint(t *testing.T) {
	a, db := newWalletTestApp(t)
	tok := "pool-order-id-admin"
	t.Setenv("HACKME_ADMIN_TOKEN", tok)
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", "http://127.0.0.1:9")
	now := time.Now().Unix()
	stored := marshalMapJSON(map[string]any{
		"dig_package": "scan", "title": "cli-dig", "campaign_id": "dig-cli-kind1",
		"wasm_check_hex": sandbox.MinimalGateWasmHex,
	})
	cfg := marshalMapJSON(map[string]any{
		"orders_pool_mirror": true,
		"pool_distributed":   true,
		"pool_claim_order":   stored,
		"dig_package":        "scan",
		"budget_hmc":         1.0,
	})
	_, err := db.Exec(`INSERT INTO fuzz_campaigns
		(id, campaign_type, status, title, description, owner_ref, task_id, target_ref, budget_runs, budget_seconds, config_json, summary_json, report_token_hash, report_token_issued_at, created_at, started_at, completed_at)
		VALUES (?, 'hunt', 'running', 'cli-dig', '', ?, '', 'jsmn', 64, 900, ?, '{"payment":"paid on chain to the hub escrow"}', '', 0, ?, ?, 0)`,
		"dig-cli-kind1", a.signer.Address(), cfg, now, now)
	if err != nil {
		t.Fatal(err)
	}
	rec := poolOrderAdminPOST(t, a, tok, map[string]any{
		"dig_package": "scan", "title": "cli-dig", "campaign_id": "dig-cli-kind1",
		"wasm_check_hex": sandbox.MinimalGateWasmHex,
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("kind/target mismatch HTTP %d: %s", rec.Code, rec.Body.String())
	}
}

func TestPoolOrderLegacySameParamsIgnoresRuntimeBudgets(t *testing.T) {
	a, db := newWalletTestApp(t)
	tok := "pool-order-id-admin"
	t.Setenv("HACKME_ADMIN_TOKEN", tok)
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", "http://127.0.0.1:9")
	now := time.Now().Unix()
	cfg := marshalMapJSON(map[string]any{
		"hub_pool": true, "pool_distributed": true, "auto_runner": "0",
	})
	_, err := db.Exec(`INSERT INTO fuzz_campaigns
		(id, campaign_type, status, title, description, owner_ref, task_id, target_ref, budget_runs, budget_seconds, config_json, summary_json, report_token_hash, report_token_issued_at, created_at, started_at, completed_at)
		VALUES (?, 'property', 'completed', 'audit-1795000658634', '', ?, '', '', 64, 3600, ?, '{}', '', 0, ?, ?, 0)`,
		"campaign-audit-legacy-budget", a.signer.Address(), cfg, now, now)
	if err != nil {
		t.Fatal(err)
	}
	rec := poolOrderAdminPOST(t, a, tok, map[string]any{
		"dig_package": "scan", "title": "audit-1795000658634", "campaign_id": "campaign-audit-legacy-budget",
		"wasm_check_hex": poolOrderTestDefaultScanWasm(t),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("legacy same-params HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["idempotent"] != true {
		t.Fatalf("legacy same-params must replay: %v", got)
	}
}

func TestPoolOrderPersistsFingerprintAtCreation(t *testing.T) {
	a, db := newWalletTestApp(t)
	orderJSON, _ := json.Marshal(map[string]any{
		"dig_package": "scan", "title": "cli-dig", "campaign_id": "dig-cli-persist1",
		"wasm_check_hex": sandbox.MinimalGateWasmHex,
	})
	audit, err := ciBuildAuditRequest(ciDigRequest{
		DigPackage: "scan", Title: "cli-dig", WasmCheckHex: sandbox.MinimalGateWasmHex,
	}, ciPolicy{AllowDeep: true, AllowPool: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.savePoolOrderMirror(context.Background(), "dig-cli-persist1", audit, "", 1, orderJSON); err != nil {
		t.Fatal(err)
	}
	var cfgRaw string
	if err := db.QueryRow(`SELECT config_json FROM fuzz_campaigns WHERE id=?`, "dig-cli-persist1").Scan(&cfgRaw); err != nil {
		t.Fatal(err)
	}
	cfg := parseMapJSON(cfgRaw)
	fp, ok := poolOrderFingerprintFromMap(cfg["pool_order_fp"])
	if !ok {
		t.Fatalf("missing pool_order_fp: %v", cfg)
	}
	if fp.Wasm != sandbox.MinimalGateWasmHex || fp.Package != "scan" || fp.Title != "cli-dig" || fp.Kind != "property" {
		t.Fatalf("persisted fingerprint: %+v", fp)
	}
	if fp.Seeds != "[]" {
		t.Fatalf("omitted seeds persisted as %q", fp.Seeds)
	}
	if stringsTrim(toString(cfg["wasm_check_hex"])) != sandbox.MinimalGateWasmHex {
		t.Fatalf("wasm_check_hex not persisted: %v", cfg["wasm_check_hex"])
	}
}

func TestPoolOrderLegacyAbsentWasmDifferentConflict(t *testing.T) {
	a, db := newWalletTestApp(t)
	tok := "pool-order-id-admin"
	t.Setenv("HACKME_ADMIN_TOKEN", tok)
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", "http://127.0.0.1:9")
	insertLegacyPoolOrderNoFingerprint(t, a, "campaign-audit-legacy-wasm", "audit-legacy-wasm")
	var beforeCfg string
	if err := db.QueryRow(`SELECT config_json FROM fuzz_campaigns WHERE id=?`, "campaign-audit-legacy-wasm").Scan(&beforeCfg); err != nil {
		t.Fatal(err)
	}
	rec := poolOrderAdminPOST(t, a, tok, map[string]any{
		"dig_package": "scan", "title": "audit-legacy-wasm", "campaign_id": "campaign-audit-legacy-wasm",
		"wasm_check_hex": sandbox.MinimalGateWasmHex,
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("legacy different wasm HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["code"] != "idempotency_conflict" {
		t.Fatalf("want idempotency_conflict, got %v", got)
	}
	var afterCfg string
	if err := db.QueryRow(`SELECT config_json FROM fuzz_campaigns WHERE id=?`, "campaign-audit-legacy-wasm").Scan(&afterCfg); err != nil {
		t.Fatal(err)
	}
	if afterCfg != beforeCfg {
		t.Fatal("legacy wasm conflict mutated the row")
	}
}

func TestPoolOrderLegacyAbsentLabelAddedConflict(t *testing.T) {
	a, _ := newWalletTestApp(t)
	tok := "pool-order-id-admin"
	t.Setenv("HACKME_ADMIN_TOKEN", tok)
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", "http://127.0.0.1:9")
	insertLegacyPoolOrderNoFingerprint(t, a, "campaign-audit-legacy-label", "audit-legacy-label")
	rec := poolOrderAdminPOST(t, a, tok, map[string]any{
		"dig_package": "scan", "title": "audit-legacy-label", "campaign_id": "campaign-audit-legacy-label",
		"wasm_check_hex": poolOrderTestDefaultScanWasm(t), "label": "added-label",
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("legacy added label HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["code"] != "idempotency_conflict" {
		t.Fatalf("want idempotency_conflict, got %v", got)
	}
}

func TestPoolOrderLegacyAbsentSeedsAddedConflict(t *testing.T) {
	a, _ := newWalletTestApp(t)
	tok := "pool-order-id-admin"
	t.Setenv("HACKME_ADMIN_TOKEN", tok)
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", "http://127.0.0.1:9")
	insertLegacyPoolOrderNoFingerprint(t, a, "campaign-audit-legacy-seeds", "audit-legacy-seeds")
	rec := poolOrderAdminPOST(t, a, tok, map[string]any{
		"dig_package": "scan", "title": "audit-legacy-seeds", "campaign_id": "campaign-audit-legacy-seeds",
		"wasm_check_hex": poolOrderTestDefaultScanWasm(t), "seed_byte_corpus": []string{"00"},
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("legacy added seeds HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["code"] != "idempotency_conflict" {
		t.Fatalf("want idempotency_conflict, got %v", got)
	}
}

func TestPoolOrderLegacyAbsentFieldsDefaultsReplay(t *testing.T) {
	a, _ := newWalletTestApp(t)
	tok := "pool-order-id-admin"
	t.Setenv("HACKME_ADMIN_TOKEN", tok)
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", "http://127.0.0.1:9")
	insertLegacyPoolOrderNoFingerprint(t, a, "campaign-audit-legacy-defaults", "audit-legacy-defaults")
	rec := poolOrderAdminPOST(t, a, tok, map[string]any{
		"dig_package": "scan", "title": "audit-legacy-defaults", "campaign_id": "campaign-audit-legacy-defaults",
		"wasm_check_hex": poolOrderTestDefaultScanWasm(t),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("legacy defaults HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["idempotent"] != true {
		t.Fatalf("legacy defaults must replay: %v", got)
	}
}

func stringsTrim(s string) string {
	return strings.TrimSpace(strings.ToLower(s))
}
