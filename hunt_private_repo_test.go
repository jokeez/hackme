package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var privateHuntReqSeq int

func privateHuntGET(path string) *http.Request {
	privateHuntReqSeq++
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = "203.0.113." + itoaPrivate(privateHuntReqSeq%200+1) + ":9"
	return req
}

func itoaPrivate(n int) string {
	if n <= 0 {
		return "1"
	}
	var b [12]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func seedPrivateRepoHunt(t *testing.T, a *app, campaignID, token string) {
	t.Helper()
	seedFuzzCampaignWithReportToken(t, a, campaignID, token)
	cfg := `{
		"campaign_type":"hunt",
		"work_kind":"hunt_shard",
		"hunt_source":"inventory",
		"hunt_private_repo":true,
		"hunt_git_url":"https://git.example.invalid/customer/private.git",
		"hunt_pin_path":"/var/lib/hackme/hunt-repos/private-customer",
		"hunt_source_rel":"fuzz/secret_target.c",
		"harness_hash":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"public_proof":true,
		"upstream_target_id":"inv_private_target"
	}`
	if _, err := a.db.Exec(`UPDATE fuzz_campaigns SET campaign_type='hunt', status='completed', title=?, config_json=?, summary_json=? WHERE id=?`,
		"Private customer Hunt", cfg, `{"runs_done":2}`, campaignID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if _, err := a.db.Exec(
		`INSERT INTO fuzz_pool_corpus (campaign_id, input_u64, input_bytes, energy, edge_bucket, path_bucket, is_crash, first_seen_at, last_seen_at, exec_count)
		 VALUES (?, 1, ?, 1, 1, 1, 1, ?, ?, 1)`,
		campaignID, []byte("private-crash-input"), now, now); err != nil {
		t.Fatal(err)
	}
}

func TestPrivateRepoHuntDenyAndPayerAllow(t *testing.T) {
	a, _ := newWalletTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "admin-private-repo-hunt")
	const camp = "hunt-private-repo-camp"
	const token = "payer-report-token-private-repo"
	seedPrivateRepoHunt(t, a, camp, token)

	denyPaths := []string{
		"/api/fuzz/campaigns/" + camp + "/report?format=json",
		"/api/fuzz/campaigns/" + camp + "/report.html",
		"/api/fuzz/campaigns/" + camp + "/corpus/export",
		"/api/fuzz/campaigns/" + camp + "/coverage",
		"/api/fuzz/campaigns/" + camp + "/deliverable",
		"/api/fuzz/campaigns/" + camp + "/crashes",
		"/api/fuzz/campaigns/" + camp + "/gate",
		"/api/fuzz/campaigns/" + camp + "/pulse",
		"/api/fuzz/campaigns/" + camp + "/proof?format=json",
	}
	for _, path := range denyPaths {
		req := privateHuntGET(path)
		rec := httptest.NewRecorder()
		a.handleFuzzCampaigns(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s unauth want 401 got %d %s", path, rec.Code, rec.Body.String())
		}
		if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
			t.Fatalf("%s unauth Cache-Control=%q", path, cc)
		}
		if strings.Contains(rec.Body.String(), "private-crash-input") || strings.Contains(rec.Body.String(), "secret_target") {
			t.Fatalf("%s leaked private material: %s", path, rec.Body.String())
		}

		wrong := privateHuntGET(path)
		wrong.Header.Set("X-Hackme-Report-Token", "wrong-token")
		wrongRec := httptest.NewRecorder()
		a.handleFuzzCampaigns(wrongRec, wrong)
		if wrongRec.Code != http.StatusUnauthorized {
			t.Fatalf("%s wrong token want 401 got %d", path, wrongRec.Code)
		}

		query := privateHuntGET(path + "&report_token=" + token)
		if !strings.Contains(path, "?") {
			query = privateHuntGET(path + "?report_token=" + token)
		}
		queryRec := httptest.NewRecorder()
		a.handleFuzzCampaigns(queryRec, query)
		if queryRec.Code != http.StatusUnauthorized {
			t.Fatalf("%s query token must not authorize, got %d %s", path, queryRec.Code, queryRec.Body.String())
		}
	}

	allow := []string{
		"/api/fuzz/campaigns/" + camp + "/report?format=json",
		"/api/fuzz/campaigns/" + camp + "/corpus/export",
		"/api/fuzz/campaigns/" + camp + "/coverage",
		"/api/fuzz/campaigns/" + camp + "/deliverable",
	}
	for _, path := range allow {
		req := privateHuntGET(path)
		req.Header.Set("X-Hackme-Report-Token", token)
		rec := httptest.NewRecorder()
		a.handleFuzzCampaigns(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s payer want 200 got %d %s", path, rec.Code, rec.Body.String())
		}
		if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
			t.Fatalf("%s payer Cache-Control=%q", path, cc)
		}
	}

	req := privateHuntGET("/api/fuzz/campaigns/" + camp + "/corpus/export")
	req.Header.Set("X-Hackme-Report-Token", token)
	rec := httptest.NewRecorder()
	a.handleFuzzCampaigns(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("payer corpus export %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "707269766174652d63726173682d696e707574") { // private-crash-input
		t.Fatalf("payer corpus export missing crash bytes: %s", rec.Body.String())
	}

	other := privateHuntGET("/api/fuzz/campaigns/" + camp + "/corpus/export")
	other.Header.Set("X-Hackme-Report-Token", "token-for-someone-else")
	otherRec := httptest.NewRecorder()
	a.handleFuzzCampaigns(otherRec, other)
	if otherRec.Code != http.StatusUnauthorized {
		t.Fatalf("foreign token export want 401 got %d", otherRec.Code)
	}
}

func TestPrivateRepoHuntProofStaysClosed(t *testing.T) {
	a, db := newWalletTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "admin-private-proof")
	const camp = "hunt-private-proof-camp"
	const token = "payer-proof-token"
	seedPrivateRepoHunt(t, a, camp, token)

	req := privateHuntGET("/api/fuzz/campaigns/" + camp + "/proof?format=json")
	rec := httptest.NewRecorder()
	a.handleFuzzCampaigns(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("private hunt public_proof must not open proof, got %d %s", rec.Code, rec.Body.String())
	}

	okReq := privateHuntGET("/api/fuzz/campaigns/" + camp + "/proof?format=json")
	okReq.Header.Set("X-Hackme-Report-Token", token)
	okRec := httptest.NewRecorder()
	a.handleFuzzCampaigns(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("payer proof want 200 got %d %s", okRec.Code, okRec.Body.String())
	}
	if strings.Contains(okRec.Body.String(), "git.example.invalid") || strings.Contains(okRec.Body.String(), "secret_target") {
		t.Fatalf("payer proof leaked repo material: %s", okRec.Body.String())
	}
	if cc := okRec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("token-gated private proof Cache-Control=%q", cc)
	}
	if strings.Contains(okRec.Body.String(), `"public":true`) {
		t.Fatalf("token-gated private proof must not advertise public: %s", okRec.Body.String())
	}

	badge := privateHuntGET("/api/fuzz/campaigns/" + camp + "/badge.svg")
	badge.Header.Set("X-Hackme-Report-Token", token)
	badgeRec := httptest.NewRecorder()
	a.handleFuzzCampaigns(badgeRec, badge)
	if badgeRec.Code != http.StatusOK {
		t.Fatalf("payer badge want 200 got %d %s", badgeRec.Code, badgeRec.Body.String())
	}
	if cc := badgeRec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("token-gated private badge Cache-Control=%q", cc)
	}
	_ = db
}

func TestPrivateRepoHuntMarketplaceOmitsRepoMaterial(t *testing.T) {
	a, _ := newWalletTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "admin-private-market")
	const camp = "hunt-private-market-camp"
	seedPrivateRepoHunt(t, a, camp, "market-token")
	if _, err := a.db.Exec(`UPDATE fuzz_campaigns SET status='running' WHERE id=?`, camp); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/marketplace", nil)
	rec := httptest.NewRecorder()
	a.handleFuzzMarketplace(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("marketplace %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, leak := range []string{camp, "git.example.invalid", "private-customer", "secret_target", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "private-crash-input"} {
		if strings.Contains(body, leak) {
			t.Fatalf("marketplace leaked %q: %s", leak, body)
		}
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
}

func TestPrivateRepoHuntHarnessGetRequiresAdmin(t *testing.T) {
	a, _ := newWalletTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "admin-private-harness")
	req := httptest.NewRequest(http.MethodGet, "/api/hunt/harness/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", nil)
	rec := httptest.NewRecorder()
	a.handleHuntAPI(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("node harness GET unauth want 401 got %d %s", rec.Code, rec.Body.String())
	}

	trav := httptest.NewRequest(http.MethodGet, "/api/hunt/harness/../../etc/passwd", nil)
	trav.Header.Set("X-Hackme-Admin-Token", "admin-private-harness")
	travRec := httptest.NewRecorder()
	a.handleHuntAPI(travRec, trav)
	if travRec.Code == http.StatusOK {
		t.Fatalf("path traversal harness GET must not succeed: %s", travRec.Body.String())
	}
}

func TestPrivateRepoHuntCrossCampaignTokenRejected(t *testing.T) {
	a, _ := newWalletTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "admin-private-idor")
	seedPrivateRepoHunt(t, a, "hunt-private-a", "token-a")
	seedPrivateRepoHunt(t, a, "hunt-private-b", "token-b")
	req := privateHuntGET("/api/fuzz/campaigns/hunt-private-b/corpus/export")
	req.Header.Set("X-Hackme-Report-Token", "token-a")
	rec := httptest.NewRecorder()
	a.handleFuzzCampaigns(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("IDOR export want 401 got %d %s", rec.Code, rec.Body.String())
	}
	_ = context.Background()
}
