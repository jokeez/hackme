package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hackme/internal/chain"
	"hackme/internal/hunt"
)

func paidDiffBody() map[string]any {
	return map[string]any{
		"title":           "paid-diff-yajl",
		"package":         "hunt_diff",
		"family":          "yajl_stdin",
		"left_target_id":  "yajl",
		"right_target_id": "yajl-210",
		"inputs_hex":      []string{"7b7d"},
		"budget_hmc":      20,
	}
}

func TestPaidHubHuntDiffCreateDebitsPrepaid(t *testing.T) {
	a, owner := hubPoolCreateApp(t)
	a.dataDir = t.TempDir()
	before := prepaidHMC(t, a, owner)
	rec := postHubPool(t, a, owner, "/api/orders/pool/hunt", paidDiffBody(), "hunt-diff-paid-once")
	if rec.Code != http.StatusOK {
		t.Fatalf("paid hub differential create: %d %s", rec.Code, rec.Body.String())
	}
	var created map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created["product"] != "hunt_diff" && created["product"] != "hunt" {
		t.Fatalf("product=%v body=%s", created["product"], rec.Body.String())
	}
	if created["customer_report_token"] == nil || created["customer_report_token"] == "" {
		t.Fatalf("missing report token: %s", rec.Body.String())
	}
	after := prepaidHMC(t, a, owner)
	if after >= before-0.01 {
		t.Fatalf("paid differential did not debit prepaid: before=%.4f after=%.4f", before, after)
	}
	if strings.Contains(rec.Body.String(), `"equivalent":true`) {
		t.Fatalf("create labeled equivalent: %s", rec.Body.String())
	}
}

func TestPaidHubHuntDiffDenyWithoutAuthOrPayment(t *testing.T) {
	a, owner := hubPoolCreateApp(t)
	raw, _ := json.Marshal(paidDiffBody())

	unauth := httptest.NewRequest(http.MethodPost, "/api/orders/pool/hunt", bytes.NewReader(raw))
	unauth.Header.Set("Content-Type", "application/json")
	unauthRec := httptest.NewRecorder()
	a.handleOrdersPoolAPI(unauthRec, unauth)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("missing publish token: %d %s", unauthRec.Code, unauthRec.Body.String())
	}

	seedPrepaid(t, a, owner, 0)
	broke := postHubPool(t, a, owner, "/api/orders/pool/hunt", paidDiffBody(), "hunt-diff-broke")
	if broke.Code == http.StatusOK {
		t.Fatalf("unpaid differential must fail closed: %s", broke.Body.String())
	}
	if broke.Code != http.StatusPaymentRequired && broke.Code != http.StatusBadRequest && broke.Code != http.StatusConflict {
		t.Fatalf("unpaid status=%d body=%s", broke.Code, broke.Body.String())
	}

	local := newHuntDiffTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "hunt-admin-test")
	noAdmin := httptest.NewRequest(http.MethodPost, "/api/hunt/campaigns", bytes.NewReader(raw))
	noAdmin.Header.Set("Content-Type", "application/json")
	noAdminRec := httptest.NewRecorder()
	local.handleHuntAPI(noAdminRec, noAdmin)
	if noAdminRec.Code != http.StatusUnauthorized {
		t.Fatalf("local paid create without admin: %d %s", noAdminRec.Code, noAdminRec.Body.String())
	}
}

func TestPaidHuntDiffCoordinatorRecheckIgnoresWorker(t *testing.T) {
	a, owner := hubPoolCreateApp(t)
	a.dataDir = t.TempDir()
	prevReplay := hunt.DiffReplayInput
	prevEnsure := hunt.DiffEnsureCatalogHarness
	t.Cleanup(func() {
		hunt.DiffReplayInput = prevReplay
		hunt.DiffEnsureCatalogHarness = prevEnsure
	})
	hunt.DiffEnsureCatalogHarness = func(ctx context.Context, repoRoot, targetID string) (string, error) {
		return "/tmp/hunt-diff-" + targetID + ".bin", nil
	}
	hunt.DiffReplayInput = func(ctx context.Context, harness string, input []byte) (hunt.DiffSideObs, error) {
		if strings.Contains(harness, "yajl-210") {
			return hunt.DiffSideObs{Crash: true, Bucket: "crash|asan|heap-buffer-overflow", SanitizerClass: "asan"}, nil
		}
		return hunt.DiffSideObs{}, nil
	}
	rec := postHubPool(t, a, owner, "/api/orders/pool/hunt", paidDiffBody(), "hunt-diff-recheck")
	if rec.Code != http.StatusOK {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var created map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	camp, _ := created["campaign"].(map[string]any)
	id, _ := camp["id"].(string)
	if id == "" {
		id, _ = created["campaign_id"].(string)
	}
	if id == "" {
		t.Fatalf("missing campaign id: %s", rec.Body.String())
	}
	token, _ := created["customer_report_token"].(string)
	c, err := a.getFuzzCampaign(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	fc := fuzzAutoCampaign{ID: c.ID, Status: c.Status, BudgetRuns: c.BudgetRuns, ConfigJSON: marshalMapJSON(c.Config), SummaryJSON: marshalMapJSON(c.Summary)}
	if err := a.huntDiffAutorunTick(context.Background(), fc, c.Config, c.CreatedAt); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+id+"/report?format=json", nil)
	req.Header.Set("X-Hackme-Report-Token", token)
	repRec := httptest.NewRecorder()
	a.handleFuzzCampaigns(repRec, req)
	if repRec.Code != http.StatusOK {
		t.Fatalf("payer report: %d %s", repRec.Code, repRec.Body.String())
	}
	var report map[string]any
	if err := json.Unmarshal(repRec.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report["verdict"] != "divergence" {
		t.Fatalf("coordinator recheck missing: %v", report["verdict"])
	}
	if report["equivalent"] != false {
		t.Fatalf("equivalent=%v", report["equivalent"])
	}
	if report["coordinator_recheck"] != true {
		t.Fatalf("recheck flag=%v", report["coordinator_recheck"])
	}
	diff, _ := report["hunt_differential"].(map[string]any)
	if diff == nil {
		t.Fatalf("missing hunt_differential: %s", repRec.Body.String())
	}
	if _, leaked := diff["left_harness"]; leaked {
		t.Fatalf("customer report leaked harness path: %v", diff)
	}
}

func TestPaidHuntDiffPrivateReportRequiresToken(t *testing.T) {
	a, owner := hubPoolCreateApp(t)
	a.dataDir = t.TempDir()
	rec := postHubPool(t, a, owner, "/api/orders/pool/hunt", paidDiffBody(), "hunt-diff-private-report")
	if rec.Code != http.StatusOK {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var created map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	camp, _ := created["campaign"].(map[string]any)
	id, _ := camp["id"].(string)
	if id == "" {
		t.Fatalf("missing id: %s", rec.Body.String())
	}
	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+id+"/report?format=json", nil)
	out := httptest.NewRecorder()
	a.handleFuzzCampaigns(out, req)
	if out.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated differential report: %d %s", out.Code, out.Body.String())
	}
}

func TestPaidHuntDiffRejectsOverflowAndNoDivergenceNotEquivalent(t *testing.T) {
	a, owner := hubPoolCreateApp(t)
	a.dataDir = t.TempDir()
	hexes := make([]string, 0, 33)
	for i := 0; i < 33; i++ {
		hexes = append(hexes, hex.EncodeToString([]byte{byte(i + 1)}))
	}
	body := paidDiffBody()
	body["inputs_hex"] = hexes
	over := postHubPool(t, a, owner, "/api/orders/pool/hunt", body, "hunt-diff-overflow")
	if over.Code == http.StatusOK {
		t.Fatalf("overflow sold: %s", over.Body.String())
	}
	if over.Code != http.StatusBadRequest {
		t.Fatalf("overflow status=%d body=%s", over.Code, over.Body.String())
	}

	prevReplay := hunt.DiffReplayInput
	prevEnsure := hunt.DiffEnsureCatalogHarness
	t.Cleanup(func() {
		hunt.DiffReplayInput = prevReplay
		hunt.DiffEnsureCatalogHarness = prevEnsure
	})
	hunt.DiffEnsureCatalogHarness = func(ctx context.Context, repoRoot, targetID string) (string, error) {
		return "/tmp/hunt-diff-" + targetID + ".bin", nil
	}
	hunt.DiffReplayInput = func(ctx context.Context, harness string, input []byte) (hunt.DiffSideObs, error) {
		return hunt.DiffSideObs{}, nil
	}
	rec := postHubPool(t, a, owner, "/api/orders/pool/hunt", paidDiffBody(), "hunt-diff-match")
	if rec.Code != http.StatusOK {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var created map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	camp, _ := created["campaign"].(map[string]any)
	id, _ := camp["id"].(string)
	token, _ := created["customer_report_token"].(string)
	c, err := a.getFuzzCampaign(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	fc := fuzzAutoCampaign{ID: c.ID, Status: c.Status, BudgetRuns: c.BudgetRuns, ConfigJSON: marshalMapJSON(c.Config), SummaryJSON: marshalMapJSON(c.Summary)}
	if err := a.huntDiffAutorunTick(context.Background(), fc, c.Config, c.CreatedAt); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+id+"/report?format=json", nil)
	req.Header.Set("X-Hackme-Report-Token", token)
	rep := httptest.NewRecorder()
	a.handleFuzzCampaigns(rep, req)
	if rep.Code != http.StatusOK {
		t.Fatalf("report: %d %s", rep.Code, rep.Body.String())
	}
	var report map[string]any
	if err := json.Unmarshal(rep.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report["verdict"] != "no_divergence_on_inputs" {
		t.Fatalf("verdict=%v", report["verdict"])
	}
	if report["verdict"] == "equivalent" || report["equivalent"] == true {
		t.Fatalf("no-divergence labeled equivalent: %v", report)
	}
	note, _ := report["assurance_note"].(string)
	if !strings.Contains(strings.ToLower(note), "not") {
		t.Fatalf("assurance note=%q", note)
	}
}

func TestHubHuntDiffRejectsLocalPaths(t *testing.T) {
	a := &app{}
	payload := paidDiffBody()
	payload["left_harness"] = "/tmp/customer-left.bin"
	payload["right_harness"] = "/tmp/customer-right.bin"
	raw, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, "/api/orders/pool/hunt", bytes.NewReader(raw))
	rec := httptest.NewRecorder()
	a.serveHuntCampaignCreatePoolHub(rec, req, "HMC-aabbccddeeff0011")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "customer-left") {
		t.Fatalf("error leaked harness path: %s", rec.Body.String())
	}
}

func TestPaidHuntDiffWalletCreateRequiresFunds(t *testing.T) {
	a, db := newWalletTestApp(t)
	a.dataDir = t.TempDir()
	t.Setenv("HACKME_ADMIN_TOKEN", "hunt-admin-test")
	t.Setenv("HACKME_REPO_ROOT", a.repoRoot())
	ctx := context.Background()
	addr, _, err := a.chain.Wallet(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE wallet SET balance_units=0`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE accounts SET balance_units=0 WHERE address=?`, addr); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(paidDiffBody())
	req := httptest.NewRequest(http.MethodPost, "/api/hunt/campaigns", bytes.NewReader(raw))
	req.Header.Set("X-Hackme-Admin-Token", "hunt-admin-test")
	rec := httptest.NewRecorder()
	a.handleHuntAPI(rec, req)
	if rec.Code == http.StatusOK {
		t.Fatalf("create without funds succeeded: %s", rec.Body.String())
	}
	_ = chain.UnitsPerHMC
}
