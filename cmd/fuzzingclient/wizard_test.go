package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"hackme/internal/fuzzengine"
	"hackme/internal/fuzzingcli"
)

// requireSecurityWasm skips tests that depend on the rust/wasm toolchain pack when
// the artifact has not been built AND rustc is unavailable, so a Go-only checkout
// gets a clear signal instead of hard failures (same convention as internal/sandbox
// and tools/fluxtap_wasm_compare). With rustc on PATH the pre-existing behavior is
// kept: pack tests self-build via buildPackWasm, explicit-path tests fail loudly.
func requireSecurityWasm(t *testing.T, name string) string {
	t.Helper()
	p := filepath.Join("..", "..", "tasks", "artifacts", "security", name)
	if _, err := os.Stat(p); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("cannot stat security wasm %s: %v", name, err)
		}
		if _, lerr := exec.LookPath("rustc"); lerr != nil {
			t.Skipf("security wasm %s not built and rustc unavailable (run scripts/build_security_task_pack.sh; toolchain: docs/RUST_CPP_TASKS_QUICKSTART.md): %v", name, err)
		}
	}
	return p
}

func TestWizardRefusesPublicBase(t *testing.T) {
	if fuzzingcli.IsLoopbackBase("https://hackme.tech") {
		t.Fatal("hackme.tech must not be loopback")
	}
	// Report #24: userinfo bypass of the wizard gate.
	if fuzzingcli.IsLoopbackBase("http://127.0.0.1:8080@evil.example") {
		t.Fatal("userinfo spoof must not pass wizard loopback gate")
	}
}

func TestWizardDryRunScanPackage(t *testing.T) {
	wasm := requireSecurityWasm(t, "rust_script_push_bounds_guard.wasm")
	m, err := doWizardDryRun("scan", wasm)
	if err != nil {
		t.Fatal(err)
	}
	if m["depth_tier"] != "wasm_only" {
		t.Fatalf("depth_tier=%v", m["depth_tier"])
	}
	if m["pool_distributed"] != false {
		t.Fatalf("scan should be local pool_distributed=false")
	}
	if m["create_poh_order"] != false {
		t.Fatalf("scan should not create PoH")
	}
	sigs, _ := m["signal_types"].([]string)
	if len(sigs) == 0 || sigs[0] != "wasm_smoke" {
		t.Fatalf("scan signals=%v", m["signal_types"])
	}
}

func TestWizardDryRunPackSecrets(t *testing.T) {
	requireSecurityWasm(t, "rust_tracefuse_detector_bytes_guard.wasm")
	m, err := doWizardDryRunPack("audit", "secrets", "")
	if err != nil {
		t.Fatal(err)
	}
	if m["pack"] != "secrets" {
		t.Fatalf("pack=%v", m["pack"])
	}
	if m["input_mode"] != "bytes" {
		t.Fatalf("input_mode=%v", m["input_mode"])
	}
	if m["guided_scheduling"] != true {
		t.Fatal("expected guided")
	}
	if m["depth_tier"] != string(fuzzengine.DepthBytesCorpus) {
		t.Fatalf("depth_tier=%v", m["depth_tier"])
	}
	if m["wasm_len"].(int) < 100 {
		t.Fatalf("wasm too small: %v", m["wasm_len"])
	}
}

func TestWizardDryRunPackagesDiffer(t *testing.T) {
	wasm := requireSecurityWasm(t, "rust_script_push_bounds_guard.wasm")
	scan, err := doWizardDryRun("scan", wasm)
	if err != nil {
		t.Fatal(err)
	}
	audit, err := doWizardDryRun("audit", wasm)
	if err != nil {
		t.Fatal(err)
	}
	deep, err := doWizardDryRun("deep", wasm)
	if err != nil {
		t.Fatal(err)
	}
	if scan["depth_tier"] == audit["depth_tier"] || audit["depth_tier"] == deep["depth_tier"] {
		t.Fatalf("tiers must differ: scan=%v audit=%v deep=%v", scan["depth_tier"], audit["depth_tier"], deep["depth_tier"])
	}
	if deep["depth_tier"] != string(fuzzengine.DepthBytesCorpus) {
		t.Fatalf("deep depth_tier=%v", deep["depth_tier"])
	}
	if deep["budget_runs"].(int) <= audit["budget_runs"].(int) {
		t.Fatalf("deep runs must exceed audit: deep=%v audit=%v", deep["budget_runs"], audit["budget_runs"])
	}
	if deep["budget_seconds"].(int) < 3600*8 {
		t.Fatalf("deep should be hours-scale budget_seconds, got %v", deep["budget_seconds"])
	}
	if deep["mutation_rounds"].(int) < 8 {
		t.Fatalf("deep should use heavy mutation, got %v", deep["mutation_rounds"])
	}
	if deep["coverage_guided"] != true {
		t.Fatal("deep should be coverage_guided")
	}
	if cap, ok := deep["power_mut_cap"].(int); !ok || cap < 10 {
		t.Fatalf("deep power_mut_cap=%v", deep["power_mut_cap"])
	}
	deepSigs, _ := deep["signal_types"].([]string)
	auditSigs, _ := audit["signal_types"].([]string)
	if len(deepSigs) <= len(auditSigs) {
		t.Fatalf("deep signals should exceed audit: deep=%v audit=%v", deepSigs, auditSigs)
	}
}

func TestWizardCreateIdentityStable(t *testing.T) {
	id1, key1 := wizardCreateIdentity("", "", "HackMe Dig · secrets", "audit", "secrets", "aa", "", "pool")
	id2, key2 := wizardCreateIdentity("", "", "HackMe Dig · secrets", "audit", "secrets", "aa", "", "pool")
	if id1 == "" || id1 != id2 || key1 != key2 {
		t.Fatalf("identity not stable: %q/%q vs %q/%q", id1, key1, id2, key2)
	}
	if len(key1) < 8 {
		t.Fatalf("idempotency key too short: %q", key1)
	}
	id3, key3 := wizardCreateIdentity("dig-cli-fixed1", "retry-key-1", "other")
	if id3 != "dig-cli-fixed1" || key3 != "retry-key-1" {
		t.Fatalf("explicit identity = %q %q", id3, key3)
	}
}

func TestWizardPoolAndSecurityAuditSendIdempotencyKey(t *testing.T) {
	var gotPool, gotAudit string
	var gotPoolBody, gotAuditBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := map[string]any{}
		_ = json.Unmarshal(raw, &body)
		switch r.URL.Path {
		case "/api/orders/pool-order":
			gotPool = r.Header.Get("Idempotency-Key")
			gotPoolBody = body
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"campaign_id":"dig-cli-test","funded_hmc":5,"funding_tx_hash":"tx","payment":"prepaid","report_url":"http://127.0.0.1/report","gate_url":"http://127.0.0.1/gate"}`))
		case "/api/security-audit":
			gotAudit = r.Header.Get("Idempotency-Key")
			gotAuditBody = body
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"campaign_id":"dig-cli-test","customer_report_token":"tok"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("HACKME_ADMIN_TOKEN", "wizard-admin-token")

	done, err := runPoolOrder(srv.URL, map[string]any{"dig_package": "audit", "title": "t", "campaign_id": "dig-cli-test"}, "dig-cli-test")
	if err != nil || !done {
		t.Fatalf("runPoolOrder done=%v err=%v", done, err)
	}
	if gotPool != "dig-cli-test" {
		t.Fatalf("pool-order Idempotency-Key %q", gotPool)
	}
	if gotPoolBody["campaign_id"] != "dig-cli-test" {
		t.Fatalf("pool-order campaign_id %v", gotPoolBody["campaign_id"])
	}

	_, code, err := postSecurityAuditAuth(srv.URL, map[string]any{"title": "t", "campaign_id": "dig-cli-test", "pool_distributed": true}, "dig-cli-test")
	if err != nil || code != http.StatusOK {
		t.Fatalf("security-audit code=%d err=%v", code, err)
	}
	if gotAudit != "dig-cli-test" {
		t.Fatalf("security-audit Idempotency-Key %q", gotAudit)
	}
	if gotAuditBody["campaign_id"] != "dig-cli-test" {
		t.Fatalf("security-audit campaign_id %v", gotAuditBody["campaign_id"])
	}

	src, err := os.ReadFile("wizard.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), `apiDoAdminHdr`) || !strings.Contains(string(src), `"Idempotency-Key"`) {
		t.Fatal("wizard.go must send Idempotency-Key through apiDoAdminHdr")
	}
}
