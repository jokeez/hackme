package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"hackme/internal/chain"
	"hackme/internal/hunt"
	"hackme/internal/store"
)

func TestOrdersPoolFundConfirmAuthAndCredit(t *testing.T) {
	t.Setenv("HACKME_POOL_ORDERS_PUBLISH_TOKEN", "pool-publish-test-token")
	t.Setenv("HACKME_ORDERS_PREPAID_HUB_SECRET", "hub-prepaid-secret-for-tests-only")
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "1")

	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := chain.New(db)
	ctx := context.Background()
	if _, _, err := svc.InitGenesis(ctx, "HMC-poolapitestnode01"); err != nil {
		t.Fatal(err)
	}

	a := &app{chain: svc}
	owner := "HMC-aabbccddeeff0011"
	units := chain.HMCToUnits(20)

	body, _ := json.Marshal(map[string]any{"tx_hash": "aa00112233445566778899aabbccddee", "amount_units": units})
	req := httptest.NewRequest(http.MethodPost, "/api/orders/pool/fund/confirm", bytes.NewReader(body))
	req.Header.Set("X-Hackme-Admin-Token", "pool-publish-test-token")
	req.Header.Set("X-Hackme-Orders-Owner-Ref", owner)
	rec := httptest.NewRecorder()
	a.handleOrdersPoolAPI(rec, req)
	// Publish token alone is not enough — owner proof required to credit prepaid.
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("want owner_proof_required without proof, got %d %s", rec.Code, rec.Body.String())
	}

	req2 := httptest.NewRequest(http.MethodPost, "/api/orders/pool/fund/confirm", bytes.NewReader(body))
	req2.Header.Set("X-Hackme-Admin-Token", "pool-publish-test-token")
	rec2 := httptest.NewRecorder()
	a.handleOrdersPoolAPI(rec2, req2)
	if rec2.Code != http.StatusBadRequest {
		t.Fatalf("want 400 without owner-ref, got %d %s", rec2.Code, rec2.Body.String())
	}

	req3 := httptest.NewRequest(http.MethodPost, "/api/orders/pool/fund/confirm", bytes.NewReader(body))
	req3.Header.Set("X-Hackme-Admin-Token", "wrong")
	req3.Header.Set("X-Hackme-Orders-Owner-Ref", owner)
	rec3 := httptest.NewRecorder()
	a.handleOrdersPoolAPI(rec3, req3)
	if rec3.Code != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", rec3.Code)
	}

	if _, err := svc.CreditOrdersFundForOwner(ctx, owner, "bb00112233445566778899aabbccddee", units); err != nil {
		t.Fatal(err)
	}
	bal, err := svc.GetOrdersPrepaidHMC(ctx, owner)
	if err != nil || bal < 19.9 {
		t.Fatalf("bal=%.4f err=%v", bal, err)
	}
}

func TestOrdersAllowLocalFallbackDefaultOff(t *testing.T) {
	t.Setenv("HACKME_ORDERS_ALLOW_LOCAL_FALLBACK", "")
	if ordersAllowLocalFallback() {
		t.Fatal("default must be off")
	}
	t.Setenv("HACKME_ORDERS_ALLOW_LOCAL_FALLBACK", "1")
	if !ordersAllowLocalFallback() {
		t.Fatal("want on")
	}
}

func TestHubPoolHuntRejectsCustomerLocalRepoPath(t *testing.T) {
	cases := []struct {
		name  string
		repo  map[string]any
		extra map[string]any
	}{
		{name: "path", repo: map[string]any{"path": "/tmp/customer-only-repo"}},
		{name: "git_url", repo: map[string]any{"git_url": "https://github.com/example/repo.git"}},
		{name: "catalog_plus_path", repo: map[string]any{"path": "/home/x/overlay"}, extra: map[string]any{"catalog": true, "target_id": "jsmn"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := &app{}
			payload := map[string]any{
				"title":            "neg-local",
				"package":          "hunt_lite",
				"budget_hmc":       20,
				"budget_shards":    32,
				"pool_distributed": true,
				"status":           "running",
				"repo":             tc.repo,
			}
			for k, v := range tc.extra {
				payload[k] = v
			}
			body, _ := json.Marshal(payload)
			req := httptest.NewRequest(http.MethodPost, "/api/orders/pool/hunt", bytes.NewReader(body))
			rec := httptest.NewRecorder()
			a.serveHuntCampaignCreatePoolHub(rec, req, "HMC-aabbccddeeff0011")
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("want 400 hub_local_repo_unsupported, got %d %s", rec.Code, rec.Body.String())
			}
			var resp map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if resp["code"] != "hub_local_repo_unsupported" {
				t.Fatalf("code=%v body=%s", resp["code"], rec.Body.String())
			}
			if tc.name == "git_url" {
				if strings.Contains(rec.Body.String(), "published harness hashes") || strings.Contains(rec.Body.String(), "attach harness_hash") {
					t.Fatalf("git_url reject still presents published harness attach as a Lite/Standard/Heavy Start path: %s", rec.Body.String())
				}
				if !strings.Contains(rec.Body.String(), "not a Start path") {
					t.Fatalf("git_url reject must say compiled harness attach is not a Start path: %s", rec.Body.String())
				}
			}
		})
	}
}

func TestHubHuntCreateRejectsCustomerInventoryPath(t *testing.T) {
	a := &app{}
	payload := map[string]any{
		"title":            "neg-inventory",
		"package":          "hunt_lite",
		"budget_hmc":       20,
		"budget_shards":    32,
		"pool_distributed": true,
		"status":           "running",
		"inventory_target": map[string]any{"path": "fuzz/customer_secret.c", "source": "inventory"},
	}
	body, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, "/api/orders/pool/hunt", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	a.serveHuntCampaignCreatePoolHub(rec, req, "HMC-aabbccddeeff0011")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("want 400 hub_inventory_path_unsupported, got %d %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["code"] != "hub_inventory_path_unsupported" {
		t.Fatalf("code=%v body=%s", resp["code"], rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "customer_secret") {
		t.Fatalf("error body leaked inventory path: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "attach harness_hash") {
		t.Fatalf("inventory reject still presents harness_hash as a Start path: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "not a Start path") {
		t.Fatalf("inventory reject must say compiled harness attach is not a Start path: %s", rec.Body.String())
	}
}

func TestHubHuntCreateLiteHarnessHashIsNotAStartPath(t *testing.T) {
	for _, pkg := range []string{"hunt_lite", "hunt_standard", "hunt_heavy"} {
		t.Run(pkg, func(t *testing.T) {
			a := &app{}
			payload := map[string]any{
				"title":                  "neg-harness-hash",
				"package":                pkg,
				"budget_hmc":             20,
				"budget_shards":          32,
				"pool_distributed":       true,
				"status":                 "running",
				"catalog":                true,
				"target_id":              "jsmn",
				"harness_hash":           "0123456789abcdef0123456789abcdef",
				"harness_content_sha256": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			}
			body, _ := json.Marshal(payload)
			req := httptest.NewRequest(http.MethodPost, "/api/orders/pool/hunt", bytes.NewReader(body))
			rec := httptest.NewRecorder()
			a.serveHuntCampaignCreatePoolHub(rec, req, "HMC-aabbccddeeff0011")
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("hub %s Hunt must reject compiled harness_hash attach, got %d %s", pkg, rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "pool_coordinator_required") {
				t.Fatalf("harness_hash attach reached coordinator setup: %s", rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "hub_harness_attach_unsupported") {
				t.Fatalf("want hub_harness_attach_unsupported, got %s", rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "not a Start path") {
				t.Fatalf("harness_hash reject must say compiled attach is not a Start path: %s", rec.Body.String())
			}
		})
	}
}

func TestHubHuntCreateCatalogWithoutHarnessHashIsNotAttachReject(t *testing.T) {
	code, message, rejected := customerHubHuntCreateRejected(hunt.CreateRequest{
		Package: "hunt_lite", PoolDistributed: true, Catalog: true, TargetID: "jsmn",
	})
	if rejected {
		t.Fatalf("catalog Hunt without harness_hash must not be rejected as compiled attach: %s %s", code, message)
	}
}

func TestFuzzCampaignDeliverableURLsPreferHubForCustomer(t *testing.T) {
	t.Setenv("HACKME_ORDERS_HUB_URL", "https://hackme.tech")
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "")
	got := fuzzCampaignDeliverableURLs("camp-1")
	if got["report_url"] != "https://hackme.tech/api/fuzz/campaigns/camp-1/report.html" {
		t.Fatalf("report_url=%q", got["report_url"])
	}
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "1")
	got = fuzzCampaignDeliverableURLs("camp-1")
	if got["report_url"] != "/api/fuzz/campaigns/camp-1/report.html" {
		t.Fatalf("hub minting should keep relative URLs, got %q", got["report_url"])
	}
}

func TestMergeDeliverableURLsRewritesRelativeHubProxy(t *testing.T) {
	t.Setenv("HACKME_ORDERS_HUB_URL", "https://hackme.tech")
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "")
	resp := map[string]any{
		"ok":          true,
		"campaign_id": "camp-proxy-1",
		"report_url":  "/api/fuzz/campaigns/camp-proxy-1/report.html",
	}
	mergeDeliverableURLs(resp, "camp-proxy-1")
	if resp["report_url"] != "https://hackme.tech/api/fuzz/campaigns/camp-proxy-1/report.html" {
		t.Fatalf("report_url=%v", resp["report_url"])
	}
	if !strings.HasPrefix(toString(resp["gate_url"]), "https://hackme.tech/") {
		t.Fatalf("gate_url=%v", resp["gate_url"])
	}
}
