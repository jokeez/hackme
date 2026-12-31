package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHuntCreateMSANPoolFailClosed(t *testing.T) {
	if _, err := huntCreatePoolDistributed("hunt_msan", true); err == nil || !strings.Contains(err.Error(), "--pool") {
		t.Fatalf("hunt_msan --pool must fail closed: %v", err)
	}
	if _, err := huntCreatePoolDistributed("msan", true); err == nil {
		t.Fatal("msan alias --pool must fail closed")
	}
	pool, err := huntCreatePoolDistributed("hunt_msan", false)
	if err != nil || pool {
		t.Fatalf("hunt_msan --pool=false: pool=%v err=%v", pool, err)
	}
}

func TestHuntCreateASANPoolUnchanged(t *testing.T) {
	pool, err := huntCreatePoolDistributed("hunt_lite", true)
	if err != nil || !pool {
		t.Fatalf("default ASAN pool=%v err=%v", pool, err)
	}
	pool, err = huntCreatePoolDistributed("hunt_standard", false)
	if err != nil || pool {
		t.Fatalf("ASAN --pool=false: pool=%v err=%v", pool, err)
	}
	pool, err = huntCreatePoolDistributed("hunt_diff", true)
	if err != nil || !pool {
		t.Fatalf("hunt_diff default --pool must stay true so a product Orders node can forward the paid create: pool=%v err=%v", pool, err)
	}
	pool, err = huntCreatePoolDistributed("hunt_diff", false)
	if err != nil || pool {
		t.Fatalf("hunt_diff --pool=false: pool=%v err=%v", pool, err)
	}
}

func TestHuntCLIRejectsInventoryOnHubForwardNode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/status" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"orders_hub_forward": true})
	}))
	defer srv.Close()
	err := huntCLIRejectHubForward(srv.URL, map[string]any{"package": "hunt_lite", "catalog": false}, "/tmp/customer-repo", "", true)
	if err == nil || !strings.Contains(err.Error(), "local-lab") {
		t.Fatalf("inventory pool Hunt on a hub-forward node must fail closed: %v", err)
	}
	if err := huntCLIRejectHubForward(srv.URL, map[string]any{"package": "hunt_lite", "catalog": false}, "/tmp/customer-repo", "", false); err != nil {
		t.Fatalf("local lab inventory with --pool=false must stay allowed: %v", err)
	}
	if err := huntCLIRejectHubForward(srv.URL, map[string]any{"package": "hunt_harness"}, "/tmp/customer-repo", "https://github.com/example/repo.git", true); err == nil {
		t.Fatal("hunt_harness --repo-path on a hub-forward node must fail closed")
	}
	if err := huntCLIRejectHubForward(srv.URL, map[string]any{"package": "hunt_harness"}, "", "https://github.com/example/repo.git", true); err != nil {
		t.Fatal(err)
	}
}

func TestHuntCLIRejectsInventoryOnMintingHub(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/status" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"orders_hub_forward": false,
			"chain_minting_hub":  true,
			"desktop_mode":       false,
		})
	}))
	defer srv.Close()
	err := huntCLIRejectHubForward(srv.URL, map[string]any{"package": "hunt_lite", "catalog": false}, "/tmp/customer-repo", "", true)
	if err == nil || !strings.Contains(err.Error(), "local-lab") {
		t.Fatalf("inventory pool Hunt on the minting hub must fail closed: %v", err)
	}
	if err := huntCLIRejectHubForward(srv.URL, map[string]any{"package": "hunt_lite", "catalog": false}, "/tmp/customer-repo", "", false); err != nil {
		t.Fatalf("local lab inventory with --pool=false must stay allowed on the minting hub: %v", err)
	}
}
