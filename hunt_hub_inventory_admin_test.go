package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestMintingHubAdminHuntCreateRejectsCustomerInventoryPoolPath(t *testing.T) {
	a, _ := newWalletTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "hunt-admin-test")
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "1")
	t.Setenv("HACKME_ORDERS_HUB_URL", "")
	root := t.TempDir()
	src := filepath.Join(root, "fuzz")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "customer_secret.c"), []byte("int LLVMFuzzerTestOneInput(const unsigned char *d, unsigned long n){return 0;}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HACKME_REPO_ROOT", root)
	body, _ := json.Marshal(map[string]any{
		"title":            "hub-admin-inventory",
		"package":          "hunt_lite",
		"budget_hmc":       20,
		"pool_distributed": true,
		"status":           "running",
		"repo":             map[string]any{"path": root},
		"inventory_target": map[string]any{"path": "fuzz/customer_secret.c", "source": "inventory"},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/hunt/campaigns", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", "hunt-admin-test")
	rec := httptest.NewRecorder()
	a.handleHuntAPI(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("minting hub admin Hunt create must reject a customer inventory pool path, got %d %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	code, _ := resp["code"].(string)
	if code != "hub_local_repo_unsupported" && code != "hub_inventory_path_unsupported" {
		t.Fatalf("want hub path reject, got code=%v body=%s", resp["code"], rec.Body.String())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("customer_secret")) {
		t.Fatalf("reject leaked inventory path: %s", rec.Body.String())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("pool_coordinator_required")) {
		t.Fatalf("inventory pool Hunt reached coordinator setup instead of the hub path reject: %s", rec.Body.String())
	}
}

func TestMintingHubAdminHuntOneShotRejectsCompiledAttach(t *testing.T) {
	a, _ := newWalletTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "hunt-admin-test")
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "1")
	t.Setenv("HACKME_ORDERS_HUB_URL", "")
	body, _ := json.Marshal(map[string]any{
		"title":            "hub-admin-oneshot",
		"package":          "hunt_lite",
		"budget_hmc":       20,
		"pool_distributed": false,
		"binary_path":      "/tmp/harness.bin",
		"inventory_target": map[string]any{"path": "fuzz/customer_secret.c", "source": "inventory"},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/hunt/campaigns/one-shot", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", "hunt-admin-test")
	rec := httptest.NewRecorder()
	a.handleHuntAPI(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("minting hub one-shot must reject compiled attach, got %d %s", rec.Code, rec.Body.String())
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("not a Start path")) && !bytes.Contains(rec.Body.Bytes(), []byte("not an Orders Start")) {
		t.Fatalf("one-shot reject must say compiled attach is not a Start path: %s", rec.Body.String())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("customer_secret")) {
		t.Fatalf("reject leaked inventory path: %s", rec.Body.String())
	}
}

func TestMintingHubAdminHuntCreateRejectsCustomerGitURLAndRepoPath(t *testing.T) {
	a, _ := newWalletTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "hunt-admin-test")
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "1")
	t.Setenv("HACKME_ORDERS_HUB_URL", "")
	for _, body := range []map[string]any{
		{
			"title":            "hub-admin-repo-path",
			"package":          "hunt_lite",
			"budget_hmc":       20,
			"pool_distributed": true,
			"status":           "running",
			"repo":             map[string]any{"path": "/tmp/customer-repo"},
		},
		{
			"title":            "hub-admin-git-url",
			"package":          "hunt_lite",
			"budget_hmc":       20,
			"pool_distributed": true,
			"status":           "running",
			"repo":             map[string]any{"git_url": "https://example.invalid/customer.git"},
		},
	} {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/api/hunt/campaigns", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Hackme-Admin-Token", "hunt-admin-test")
		rec := httptest.NewRecorder()
		a.handleHuntAPI(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("minting hub admin pool Hunt must reject customer repo.path/git_url, got %d %s", rec.Code, rec.Body.String())
		}
		if !bytes.Contains(rec.Body.Bytes(), []byte("hub_local_repo_unsupported")) {
			t.Fatalf("want hub_local_repo_unsupported, got %s", rec.Body.String())
		}
	}
}

func TestNonHubLocalInventoryHuntIsNotRejectedAsHubPath(t *testing.T) {
	a, _ := newWalletTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "hunt-admin-test")
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "")
	t.Setenv("HACKME_ORDERS_HUB_URL", "")
	root := t.TempDir()
	src := filepath.Join(root, "fuzz")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "lab.c"), []byte("int LLVMFuzzerTestOneInput(const unsigned char *d, unsigned long n){return 0;}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HACKME_REPO_ROOT", root)
	body, _ := json.Marshal(map[string]any{
		"title":            "lab-inventory",
		"package":          "hunt_lite",
		"budget_hmc":       20,
		"pool_distributed": false,
		"status":           "running",
		"repo":             map[string]any{"path": root},
		"harness_hash":     "0123456789abcdef0123456789abcdef",
		"inventory_target": map[string]any{"path": "fuzz/lab.c", "source": "inventory"},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/hunt/campaigns", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", "hunt-admin-test")
	rec := httptest.NewRecorder()
	a.handleHuntAPI(rec, req)
	if bytes.Contains(rec.Body.Bytes(), []byte("hub_inventory_path_unsupported")) ||
		bytes.Contains(rec.Body.Bytes(), []byte("hub_local_repo_unsupported")) ||
		bytes.Contains(rec.Body.Bytes(), []byte("hub_harness_attach_unsupported")) {
		t.Fatalf("local non-hub inventory lab must not be rejected as a hub path: %s", rec.Body.String())
	}
}

func TestMintingHubAdminCatalogHuntIsNotRejectedAsInventory(t *testing.T) {
	a, _ := newWalletTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "hunt-admin-test")
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "1")
	t.Setenv("HACKME_ORDERS_HUB_URL", "")
	t.Setenv("HACKME_POOL_COORDINATOR_URL", "")
	body, _ := json.Marshal(map[string]any{
		"title":            "hub-admin-catalog",
		"package":          "hunt_lite",
		"budget_hmc":       20,
		"pool_distributed": true,
		"status":           "running",
		"catalog":          true,
		"target_id":        "jsmn",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/hunt/campaigns", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", "hunt-admin-test")
	rec := httptest.NewRecorder()
	a.handleHuntAPI(rec, req)
	if bytes.Contains(rec.Body.Bytes(), []byte("hub_inventory_path_unsupported")) ||
		bytes.Contains(rec.Body.Bytes(), []byte("hub_local_repo_unsupported")) ||
		bytes.Contains(rec.Body.Bytes(), []byte("hub_harness_attach_unsupported")) {
		t.Fatalf("catalog Hunt must not be rejected as a customer inventory path: %s", rec.Body.String())
	}
}

func TestMintingHubAdminHuntCreateRejectsLiteHarnessHashAttach(t *testing.T) {
	a, _ := newWalletTestApp(t)
	t.Setenv("HACKME_ADMIN_TOKEN", "hunt-admin-test")
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "1")
	t.Setenv("HACKME_ORDERS_HUB_URL", "")
	t.Setenv("HACKME_POOL_COORDINATOR_URL", "")
	body, _ := json.Marshal(map[string]any{
		"title":                  "hub-admin-harness-hash",
		"package":                "hunt_lite",
		"budget_hmc":             20,
		"pool_distributed":       true,
		"status":                 "running",
		"harness_hash":           "0123456789abcdef0123456789abcdef",
		"harness_content_sha256": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"inventory_target":       map[string]any{"id": "inv_customer", "source": "inventory", "title": "attach"},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/hunt/campaigns", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", "hunt-admin-test")
	rec := httptest.NewRecorder()
	a.handleHuntAPI(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("minting hub Lite Hunt must reject compiled harness_hash attach, got %d %s", rec.Code, rec.Body.String())
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("hub_harness_attach_unsupported")) {
		t.Fatalf("want hub_harness_attach_unsupported, got %s", rec.Body.String())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("pool_coordinator_required")) {
		t.Fatalf("harness_hash attach reached coordinator setup: %s", rec.Body.String())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("inv_customer")) {
		t.Fatalf("reject leaked inventory id: %s", rec.Body.String())
	}
}
