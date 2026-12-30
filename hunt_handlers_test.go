package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"hackme/internal/chain"
	"hackme/internal/fuzzescrow"
	"hackme/internal/hunt"
	"hackme/internal/store"
)

func TestHuntPackagesPublic(t *testing.T) {
	a, _ := newWalletTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "hunt-admin-test")
	req := httptest.NewRequest(http.MethodGet, "/api/hunt/packages", nil)
	rec := httptest.NewRecorder()
	a.handleHuntAPI(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	pkgs, _ := resp["packages"].([]any)
	if len(pkgs) < 2 {
		t.Fatalf("packages=%v", pkgs)
	}
	for _, raw := range pkgs {
		p, _ := raw.(map[string]any)
		if p["key"] == "hunt_msan" {
			t.Fatalf("unauthenticated packages leaked hunt_msan: %v", pkgs)
		}
	}
	if strings.Contains(rec.Body.String(), "hunt_msan") {
		t.Fatalf("unauthenticated packages note leaked hunt_msan: %s", rec.Body.String())
	}
	foundDiff := false
	for _, raw := range pkgs {
		p, _ := raw.(map[string]any)
		if p["key"] != "hunt_diff" {
			continue
		}
		foundDiff = true
		sum, _ := p["summary"].(string)
		if !strings.Contains(sum, "inputs_hex") || !strings.Contains(sum, "two-commit") {
			t.Fatalf("GET /api/hunt/packages hunt_diff summary omitted two-commit inputs_hex: %q", sum)
		}
	}
	if !foundDiff {
		t.Fatal("GET /api/hunt/packages omitted hunt_diff")
	}
}

func TestHuntPackagesAdminListsMSAN(t *testing.T) {
	a, _ := newWalletTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "hunt-admin-test")
	req := httptest.NewRequest(http.MethodGet, "/api/hunt/packages", nil)
	req.Header.Set("X-Hackme-Admin-Token", "hunt-admin-test")
	rec := httptest.NewRecorder()
	a.handleHuntAPI(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "hunt_msan") {
		t.Fatalf("admin packages omitted hunt_msan: %s", rec.Body.String())
	}
}

func TestHuntInventoryRequiresAdmin(t *testing.T) {
	a, _ := newWalletTestApp(t)
	body := []byte(`{"path":"."}`)
	req := httptest.NewRequest(http.MethodPost, "/api/hunt/inventory", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	a.handleHuntAPI(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d", rec.Code)
	}
}

func TestHuntCampaignCreate5050Escrow(t *testing.T) {
	a, db := newWalletTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "hunt-admin-test")
	t.Setenv("HACKME_REPO_ROOT", a.repoRoot())
	ctx := context.Background()
	addr, _, err := a.chain.Wallet(ctx)
	if err != nil {
		t.Fatal(err)
	}
	credit := uint64(50 * chain.UnitsPerHMC)
	if _, err := db.ExecContext(ctx, `UPDATE wallet SET balance_units=?`, credit); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE accounts SET balance_units=? WHERE address=?`, credit, addr); err != nil {
		t.Fatal(err)
	}

	body, _ := json.Marshal(map[string]any{
		"package":   "hunt_lite",
		"target_id": "jsmn",
		"catalog":   true,
		"title":     "Hunt test jsmn",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/hunt/campaigns", bytes.NewReader(body))
	req.Header.Set("X-Hackme-Admin-Token", "hunt-admin-test")
	rec := httptest.NewRecorder()
	a.handleHuntAPI(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["escrow_split"] != fuzzescrow.EscrowSplit5050 {
		t.Fatalf("split=%v", resp["escrow_split"])
	}
	esc, _ := resp["escrow"].(map[string]any)
	if esc == nil {
		t.Fatal("missing escrow")
	}
	runsPool, _ := esc["runs_pool_hmc"].(float64)
	bountyPool, _ := esc["bounty_pool_hmc"].(float64)
	if runsPool < 9.9 || runsPool > 10.1 || bountyPool < 9.9 || bountyPool > 10.1 {
		t.Fatalf("not 50/50: runs=%v bounty=%v", runsPool, bountyPool)
	}
	if resp["report_url"] == nil || resp["gate_url"] == nil || resp["pulse_url"] == nil {
		t.Fatalf("missing deliverable urls: %v", resp)
	}
	if !strings.Contains(toString(resp["report_url"]), "/report.html") {
		t.Fatalf("report_url=%v", resp["report_url"])
	}
}

func TestHuntCreateAbortRefundsEscrow(t *testing.T) {
	a, db := newWalletTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "hunt-admin-test")
	t.Setenv("HACKME_REPO_ROOT", a.repoRoot())
	ctx := context.Background()
	addr, _, err := a.chain.Wallet(ctx)
	if err != nil {
		t.Fatal(err)
	}
	credit := uint64(50 * chain.UnitsPerHMC)
	if _, err := db.ExecContext(ctx, `UPDATE wallet SET balance_units=?`, credit); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE accounts SET balance_units=? WHERE address=?`, credit, addr); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{
		"package":   "hunt_lite",
		"target_id": "jsmn",
		"catalog":   true,
		"title":     "Hunt abort jsmn",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/hunt/campaigns", bytes.NewReader(body))
	req.Header.Set("X-Hackme-Admin-Token", "hunt-admin-test")
	rec := httptest.NewRecorder()
	a.handleHuntAPI(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	camp, _ := resp["campaign"].(map[string]any)
	id, _ := camp["id"].(string)
	if id == "" {
		t.Fatal("missing campaign id")
	}
	a.rollbackNewCampaignEscrow(ctx, id)
	var bal uint64
	if err := db.QueryRowContext(ctx, `SELECT balance_units FROM wallet WHERE id=1`).Scan(&bal); err != nil {
		t.Fatal(err)
	}
	if bal != credit {
		t.Fatalf("wallet after abort=%d want %d", bal, credit)
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_campaigns WHERE id=?`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("campaign row still present")
	}
	row, err := a.chain.GetFuzzEscrow(ctx, id)
	if err == nil && row != nil && row.Status != "closed" {
		t.Fatalf("escrow status=%s", row.Status)
	}
}

func TestRollbackKeepsCampaignWhenEscrowUndoFails(t *testing.T) {
	a, db := newWalletTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "hunt-admin-test")
	t.Setenv("HACKME_REPO_ROOT", a.repoRoot())
	ctx := context.Background()
	addr, _, err := a.chain.Wallet(ctx)
	if err != nil {
		t.Fatal(err)
	}
	credit := uint64(50 * chain.UnitsPerHMC)
	if _, err := db.ExecContext(ctx, `UPDATE wallet SET balance_units=?`, credit); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE accounts SET balance_units=? WHERE address=?`, credit, addr); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{
		"package":   "hunt_lite",
		"target_id": "jsmn",
		"catalog":   true,
		"title":     "Hunt rollback keep",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/hunt/campaigns", bytes.NewReader(body))
	req.Header.Set("X-Hackme-Admin-Token", "hunt-admin-test")
	rec := httptest.NewRecorder()
	a.handleHuntAPI(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	camp, _ := resp["campaign"].(map[string]any)
	id, _ := camp["id"].(string)
	if id == "" {
		t.Fatal("missing campaign id")
	}
	live := a.chain
	bad, err := store.Open(filepath.Join(t.TempDir(), "closed.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := bad.Close(); err != nil {
		t.Fatal(err)
	}
	a.chain = chain.New(bad)
	a.rollbackNewCampaignEscrow(ctx, id)
	var status string
	if err := db.QueryRowContext(ctx, `SELECT status FROM fuzz_campaigns WHERE id=?`, id).Scan(&status); err != nil {
		t.Fatalf("campaign row deleted while escrow undo failed: %v", err)
	}
	if status != "rollback_failed" {
		t.Fatalf("status=%s", status)
	}
	row, err := live.GetFuzzEscrow(ctx, id)
	if err != nil || row == nil || row.Status != "open" {
		t.Fatalf("escrow after failed undo: err=%v row=%+v", err, row)
	}
	a.chain = live
	a.retryFailedCampaignRollbacks(ctx)
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_campaigns WHERE id=?`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("retry left campaign row status still set, count=%d", n)
	}
	var bal uint64
	if err := db.QueryRowContext(ctx, `SELECT balance_units FROM wallet WHERE id=1`).Scan(&bal); err != nil {
		t.Fatal(err)
	}
	if bal != credit {
		t.Fatalf("wallet after retry=%d want %d", bal, credit)
	}
}

func TestAllowedCampaignTypeHunt(t *testing.T) {
	if !allowedCampaignType("hunt") {
		t.Fatal("hunt must be allowed")
	}
}

func TestHuntRunLocalCampaignID(t *testing.T) {
	id, ok := huntRunLocalCampaignID("campaigns/hunt-jsmn-1/run-local")
	if !ok || id != "hunt-jsmn-1" {
		t.Fatalf("documented path: id=%q ok=%v", id, ok)
	}
	for _, path := range []string{
		"hunt-jsmn-1/run-local",
		"campaigns/run-local",
		"campaigns//run-local",
		"campaigns/hunt-jsmn-1/extra/run-local",
		"run-local",
	} {
		if got, ok := huntRunLocalCampaignID(path); ok {
			t.Fatalf("path %q should be rejected, got %q", path, got)
		}
	}
}

func TestHuntCampaignRunLocalDocumentedRoute(t *testing.T) {
	a, db := newWalletTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "hunt-admin-test")
	const camp = "hunt-run-local-route"
	if _, err := db.Exec(
		`INSERT INTO fuzz_campaigns (id, campaign_type, status, title, budget_runs, config_json, summary_json, created_at)
		 VALUES (?, 'hunt', 'cancelled', 't', 64, '{"upstream_target_id":"jsmn"}', '{}', 1)`, camp); err != nil {
		t.Fatal(err)
	}

	unauth := httptest.NewRequest(http.MethodPost, "/api/hunt/campaigns/"+camp+"/run-local", nil)
	unauthRec := httptest.NewRecorder()
	a.handleHuntAPI(unauthRec, unauth)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth status=%d body=%s", unauthRec.Code, unauthRec.Body.String())
	}

	req := httptest.NewRequest(http.MethodPost, "/api/hunt/campaigns/"+camp+"/run-local", nil)
	req.Header.Set("X-Hackme-Admin-Token", "hunt-admin-test")
	rec := httptest.NewRecorder()
	a.handleHuntAPI(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("documented run-local status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["code"] != "campaign_terminal" {
		t.Fatalf("documented run-local code=%v body=%s", resp["code"], rec.Body.String())
	}

	missing := httptest.NewRequest(http.MethodPost, "/api/hunt/campaigns/missing-hunt-run-local/run-local", nil)
	missing.Header.Set("X-Hackme-Admin-Token", "hunt-admin-test")
	missingRec := httptest.NewRecorder()
	a.handleHuntAPI(missingRec, missing)
	if missingRec.Code != http.StatusNotFound {
		t.Fatalf("missing campaign status=%d body=%s", missingRec.Code, missingRec.Body.String())
	}
	if err := json.Unmarshal(missingRec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["error"] != "campaign not found" {
		t.Fatalf("missing campaign error=%v", resp["error"])
	}

	legacy := httptest.NewRequest(http.MethodPost, "/api/hunt/"+camp+"/run-local", nil)
	legacy.Header.Set("X-Hackme-Admin-Token", "hunt-admin-test")
	legacyRec := httptest.NewRecorder()
	a.handleHuntAPI(legacyRec, legacy)
	if legacyRec.Code != http.StatusNotFound {
		t.Fatalf("undocumented path status=%d body=%s", legacyRec.Code, legacyRec.Body.String())
	}
}

func TestHuntCampaignCreateIgnoresDeskCageOptOut(t *testing.T) {
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang required")
	}
	a, db := newWalletTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "hunt-admin-test")
	t.Setenv("HACKME_REPO_ROOT", a.repoRoot())
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "")
	t.Setenv("HACKME_HUNT_ISOLATE_STRICT", "0")
	t.Setenv("HACKME_HUNT_BUILD_SANDBOX", "0")
	ctx := context.Background()
	addr, _, err := a.chain.Wallet(ctx)
	if err != nil {
		t.Fatal(err)
	}
	credit := uint64(50 * chain.UnitsPerHMC)
	if _, err := db.ExecContext(ctx, `UPDATE wallet SET balance_units=?`, credit); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE accounts SET balance_units=? WHERE address=?`, credit, addr); err != nil {
		t.Fatal(err)
	}
	pin := t.TempDir()
	src := `int LLVMFuzzerTestOneInput(const unsigned char *d, unsigned long n) {
	(void)d; (void)n;
	return 0;
}
`
	if err := os.WriteFile(filepath.Join(pin, "fuzz_target.c"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{
		"package":         "hunt_lite",
		"title":           "paid inventory cage",
		"template_accept": true,
		"repo":            map[string]any{"path": pin},
		"inventory_target": map[string]any{
			"path":   "fuzz_target.c",
			"source": "inventory",
			"title":  "fuzz_target.c",
		},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/hunt/campaigns", bytes.NewReader(body))
	req.Header.Set("X-Hackme-Admin-Token", "hunt-admin-test")
	rec := httptest.NewRecorder()
	a.handleHuntAPI(rec, req)
	if !hunt.BubblewrapWorking() {
		if rec.Code == http.StatusOK {
			t.Fatalf("paid Hunt create succeeded with desk cage opt-out and no working bwrap: %s", rec.Body.String())
		}
		low := strings.ToLower(rec.Body.String())
		if !strings.Contains(low, "bwrap") && !strings.Contains(low, "isolate") && !strings.Contains(low, "sandbox") {
			t.Fatalf("paid Hunt create must fail closed on the cage, got %d %s", rec.Code, rec.Body.String())
		}
		return
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("caged paid Hunt create status=%d body=%s", rec.Code, rec.Body.String())
	}
}
