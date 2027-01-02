package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"hackme/internal/chain"
)

func TestLookupPoolOrderFundingPublicHubWhenByNonceBlocked(t *testing.T) {
	a, _ := newWalletTestApp(t)
	from := a.signer.Address()
	hubAddr := "HMC-2222222222222222"
	camp := "campaign-pool-public-lookup"
	memo := ordersPoolEscrowMemoPrefix + camp
	wantHash := strings.Repeat("ab", 32)

	type view struct {
		byNonce int
		pool    []map[string]any
		next    uint64
		recent  []map[string]any
		tx      map[string]any
		addrOK  bool
	}

	serve := func(v view) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasPrefix(r.URL.Path, "/api/tx/by-nonce"):
				http.Error(w, "forbidden", v.byNonce)
			case r.URL.Path == "/api/tx/pool":
				_ = json.NewEncoder(w).Encode(map[string]any{"txs": v.pool})
			case r.URL.Path == "/api/address/"+from:
				if !v.addrOK {
					http.Error(w, "unavailable", http.StatusBadGateway)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"address": from, "balance_units": chain.HMCToUnits(20), "next_nonce": v.next,
				})
			case r.URL.Path == "/api/wallet/activity":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok": true, "data": map[string]any{"recent": v.recent},
				})
			case strings.HasPrefix(r.URL.Path, "/api/tx/") && r.URL.Path != "/api/tx/pool" && r.URL.Path != "/api/tx/send":
				if v.tx == nil {
					http.NotFound(w, r)
					return
				}
				_ = json.NewEncoder(w).Encode(v.tx)
			case r.URL.Path == "/api/status" || strings.HasPrefix(r.URL.Path, "/api/status"):
				_ = json.NewEncoder(w).Encode(map[string]any{
					"canonical_tip_hash": "deadbeef", "canonical_tip_height": 99,
				})
			default:
				http.NotFound(w, r)
			}
		}))
	}

	t.Run("unused slot pays", func(t *testing.T) {
		peer := serve(view{byNonce: http.StatusForbidden, next: 4, addrOK: true})
		defer peer.Close()
		t.Setenv("HACKME_CANONICAL_CHAIN_URL", peer.URL)
		hash, found, err := a.lookupPoolOrderFunding(context.Background(), peer.URL, from, 4, memo, hubAddr)
		if err != nil {
			t.Fatal(err)
		}
		if found || hash != "" {
			t.Fatalf("unused slot recovered hash=%s found=%v", hash, found)
		}
	})

	t.Run("pending pool match recovers", func(t *testing.T) {
		peer := serve(view{
			byNonce: http.StatusForbidden, next: 4, addrOK: true,
			pool: []map[string]any{{
				"tx_hash": wantHash, "status": "pending", "from": from, "to": hubAddr,
				"nonce": 4, "memo": memo,
			}},
		})
		defer peer.Close()
		t.Setenv("HACKME_CANONICAL_CHAIN_URL", peer.URL)
		hash, found, err := a.lookupPoolOrderFunding(context.Background(), peer.URL, from, 4, memo, hubAddr)
		if err != nil {
			t.Fatal(err)
		}
		if !found || hash != wantHash {
			t.Fatalf("pending recover hash=%s found=%v", hash, found)
		}
	})

	t.Run("included activity match recovers", func(t *testing.T) {
		peer := serve(view{
			byNonce: http.StatusForbidden, next: 5, addrOK: true,
			recent: []map[string]any{{"tx_hash": wantHash, "memo": memo, "direction": "out"}},
			tx: map[string]any{
				"tx_hash": wantHash, "status": "included", "from": from, "to": hubAddr,
				"nonce": 4, "memo": memo,
			},
		})
		defer peer.Close()
		t.Setenv("HACKME_CANONICAL_CHAIN_URL", peer.URL)
		hash, found, err := a.lookupPoolOrderFunding(context.Background(), peer.URL, from, 4, memo, hubAddr)
		if err != nil {
			t.Fatal(err)
		}
		if !found || hash != wantHash {
			t.Fatalf("included recover hash=%s found=%v", hash, found)
		}
	})

	t.Run("consumed nonce without match stays fail-closed", func(t *testing.T) {
		peer := serve(view{byNonce: http.StatusForbidden, next: 5, addrOK: true})
		defer peer.Close()
		t.Setenv("HACKME_CANONICAL_CHAIN_URL", peer.URL)
		hash, found, err := a.lookupPoolOrderFunding(context.Background(), peer.URL, from, 4, memo, hubAddr)
		if err == nil {
			t.Fatalf("unknown consumed slot treated as decided hash=%s found=%v", hash, found)
		}
		if found || hash != "" {
			t.Fatalf("unknown payment treated as confirmed hash=%s", hash)
		}
	})

	t.Run("address lookup failure stays fail-closed", func(t *testing.T) {
		peer := serve(view{byNonce: http.StatusForbidden, next: 4, addrOK: false})
		defer peer.Close()
		t.Setenv("HACKME_CANONICAL_CHAIN_URL", peer.URL)
		_, found, err := a.lookupPoolOrderFunding(context.Background(), peer.URL, from, 4, memo, hubAddr)
		if err == nil {
			t.Fatal("address lookup failure was treated as unused")
		}
		if found {
			t.Fatal("unknown payment treated as confirmed")
		}
	})
}

func TestPayOrRecoverPoolOrderWhenPublicByNonceBlocked(t *testing.T) {
	a, _ := newWalletTestApp(t)
	from := a.signer.Address()
	camp := "campaign-pool-public-pay"
	orderJSON := []byte(`{"title":"paid-scan","dig_package":"scan"}`)
	audit := securityAuditRequest{Title: "paid-scan", DigPackage: "scan", BudgetRuns: 64, BudgetSeconds: 3600, BudgetHMC: 8}
	if err := a.savePoolOrderMirror(context.Background(), camp, audit, "", 3, orderJSON); err != nil {
		t.Fatal(err)
	}
	hubAddr := "HMC-2222222222222222"
	var paid bool
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/status" || strings.HasPrefix(r.URL.Path, "/api/status"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"economics_v2": map[string]any{"active_at_tip": true},
				"orders_pool_escrow": map[string]any{
					"enabled": true, "address": hubAddr, "memo_prefix": ordersPoolEscrowMemoPrefix, "path": "/api/orders/pool-escrow",
				},
			})
		case strings.HasPrefix(r.URL.Path, "/api/tx/by-nonce"):
			http.Error(w, "forbidden", http.StatusForbidden)
		case r.URL.Path == "/api/tx/pool":
			_ = json.NewEncoder(w).Encode(map[string]any{"txs": []any{}})
		case r.URL.Path == "/api/wallet/activity":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": map[string]any{"recent": []any{}}})
		case r.URL.Path == "/api/address/"+from:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"address": from, "balance_units": chain.HMCToUnits(20), "next_nonce": 3,
			})
		case r.URL.Path == "/api/tx/send" && r.Method == http.MethodPost:
			paid = true
			_ = json.NewEncoder(w).Encode(map[string]any{"tx_hash": strings.Repeat("cd", 32), "status": "submitted"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer peer.Close()
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", peer.URL)

	hash, err := a.payOrRecoverPoolOrder(context.Background(), peer.URL, camp, from, orderJSON, audit)
	if err != nil {
		t.Fatal(err)
	}
	if hash != strings.Repeat("cd", 32) {
		t.Fatalf("hash=%s", hash)
	}
	if !paid {
		t.Fatal("blocked by-nonce prevented a first payment after public unused-slot proof")
	}
}

func TestPayOrRecoverPoolOrderDoesNotPayWhenPublicLookupUnknown(t *testing.T) {
	a, _ := newWalletTestApp(t)
	from := a.signer.Address()
	camp := "campaign-pool-public-unknown"
	orderJSON := []byte(`{"title":"paid-scan","dig_package":"scan"}`)
	audit := securityAuditRequest{Title: "paid-scan", DigPackage: "scan", BudgetRuns: 64, BudgetSeconds: 3600, BudgetHMC: 8}
	if err := a.savePoolOrderMirror(context.Background(), camp, audit, "", 3, orderJSON); err != nil {
		t.Fatal(err)
	}
	hubAddr := "HMC-2222222222222222"
	var paid bool
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/status" || strings.HasPrefix(r.URL.Path, "/api/status"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"economics_v2": map[string]any{"active_at_tip": true},
				"orders_pool_escrow": map[string]any{
					"enabled": true, "address": hubAddr, "memo_prefix": ordersPoolEscrowMemoPrefix, "path": "/api/orders/pool-escrow",
				},
			})
		case strings.HasPrefix(r.URL.Path, "/api/tx/by-nonce"):
			http.Error(w, "forbidden", http.StatusForbidden)
		case r.URL.Path == "/api/tx/pool":
			_ = json.NewEncoder(w).Encode(map[string]any{"txs": []any{}})
		case r.URL.Path == "/api/wallet/activity":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": map[string]any{"recent": []any{}}})
		case r.URL.Path == "/api/address/"+from:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"address": from, "balance_units": chain.HMCToUnits(20), "next_nonce": 4,
			})
		case r.URL.Path == "/api/tx/send":
			paid = true
			http.Error(w, "must not pay", 500)
		default:
			http.NotFound(w, r)
		}
	}))
	defer peer.Close()
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", peer.URL)

	_, err := a.payOrRecoverPoolOrder(context.Background(), peer.URL, camp, from, orderJSON, audit)
	if err == nil {
		t.Fatal("unknown consumed nonce was treated as unpaid")
	}
	if paid {
		t.Fatal("paid again after an unknown payment lookup")
	}
}

func TestNginxDoesNotPublishTxByNonce(t *testing.T) {
	body, err := os.ReadFile("scripts/ops/nginx/hackme-site-domain.tls.conf")
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	if strings.Contains(text, "by-nonce") {
		t.Fatal("public nginx allowlist must not publish /api/tx/by-nonce")
	}
	if !strings.Contains(text, "location /api/") || !strings.Contains(text, "return 403;") {
		t.Fatal("public nginx must keep deny-by-default /api/")
	}
}
