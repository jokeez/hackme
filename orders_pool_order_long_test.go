package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hackme/internal/chain"
)

func poolOrderDebitPeer(t *testing.T, short, long string, shortBal, longBal, shortNonce, longNonce uint64, onSend func(chain.TransferTx)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/status" || strings.HasPrefix(r.URL.Path, "/api/status"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"economics_v2": map[string]any{"active_at_tip": true},
			})
		case r.URL.Path == "/api/address/"+short:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"address": short, "balance_units": shortBal, "next_nonce": shortNonce,
			})
		case r.URL.Path == "/api/address/"+long:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"address": long, "balance_units": longBal, "next_nonce": longNonce,
			})
		case r.URL.Path == "/api/tx/send" && r.Method == http.MethodPost:
			var tx chain.TransferTx
			if err := json.NewDecoder(r.Body).Decode(&tx); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			if onSend != nil {
				onSend(tx)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"tx_hash": "aa" + strings.Repeat("11", 31), "status": "submitted"})
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestSelectPoolOrderDebitPrefersCoveringLong(t *testing.T) {
	a, _ := newWalletTestApp(t)
	short := a.signer.Address()
	long := a.signer.LongAddress()
	need := chain.HMCToUnits(8) + chain.DefaultTransferMinFee
	peer := poolOrderDebitPeer(t, short, long, need+chain.HMCToUnits(3), need, 1, 4, nil)
	defer peer.Close()
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", peer.URL)

	from, nonce, bal, err := a.selectPoolOrderDebit(context.Background(), peer.URL, need)
	if err != nil {
		t.Fatal(err)
	}
	if from != long || nonce != 4 || bal != need {
		t.Fatalf("debit from=%s nonce=%d bal=%d want long %s nonce 4 bal %d", from, nonce, bal, long, need)
	}
}

func TestSelectPoolOrderDebitFallsBackToLegacyWhenLongIsShort(t *testing.T) {
	a, _ := newWalletTestApp(t)
	short := a.signer.Address()
	long := a.signer.LongAddress()
	need := chain.HMCToUnits(8) + chain.DefaultTransferMinFee
	peer := poolOrderDebitPeer(t, short, long, need, need-1, 2, 0, nil)
	defer peer.Close()
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", peer.URL)

	from, nonce, _, err := a.selectPoolOrderDebit(context.Background(), peer.URL, need)
	if err != nil {
		t.Fatal(err)
	}
	if from != short || nonce != 2 {
		t.Fatalf("debit from=%s nonce=%d want legacy %s nonce 2", from, nonce, short)
	}
}

func TestSelectPoolOrderDebitDoesNotAddLongAndLegacyBalances(t *testing.T) {
	a, _ := newWalletTestApp(t)
	short := a.signer.Address()
	long := a.signer.LongAddress()
	need := chain.HMCToUnits(8) + chain.DefaultTransferMinFee
	half := need / 2
	peer := poolOrderDebitPeer(t, short, long, half, half, 1, 1, nil)
	defer peer.Close()
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", peer.URL)

	from, _, _, err := a.selectPoolOrderDebit(context.Background(), peer.URL, need)
	if err == nil {
		t.Fatalf("merged debit succeeded from %s", from)
	}
	if err.Code != "insufficient_on_chain" {
		t.Fatalf("code=%s msg=%s", err.Code, err.Msg)
	}
}

func TestPoolOrderClaimAndRecoverUseStoredLongDebit(t *testing.T) {
	a, _ := newWalletTestApp(t)
	short := a.signer.Address()
	long := a.signer.LongAddress()
	camp := "campaign-pool-long-debit"
	orderJSON := []byte(`{"title":"paid-scan","dig_package":"scan"}`)
	audit := securityAuditRequest{Title: "paid-scan", DigPackage: "scan", BudgetRuns: 64, BudgetSeconds: 3600, BudgetHMC: 8}
	if err := a.savePoolOrderMirror(context.Background(), camp, audit, "", 4, orderJSON); err != nil {
		t.Fatal(err)
	}
	if err := a.recordPoolOrderFundingFrom(context.Background(), camp, long); err != nil {
		t.Fatal(err)
	}
	if got := a.poolOrderConcreteFrom(context.Background(), camp); got != long {
		t.Fatalf("concrete from=%s want long %s (short %s)", got, long, short)
	}

	hubAddr := "HMC-2222222222222222"
	var sawOwner, sawFrom string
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
			if r.URL.Query().Get("from") == long {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"txs": []map[string]any{{
						"tx_hash": strings.Repeat("ab", 32), "status": "included",
						"from": long, "to": hubAddr, "memo": ordersPoolEscrowMemoPrefix + camp,
					}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"txs": []any{}})
		case r.URL.Path == "/api/orders/pool-escrow" && r.Method == http.MethodPost:
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			sawOwner, _ = body["owner_address"].(string)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "campaign_id": camp})
		case r.URL.Path == "/api/tx/send":
			var tx chain.TransferTx
			_ = json.NewDecoder(r.Body).Decode(&tx)
			sawFrom = tx.From
			http.Error(w, "must not pay again", 500)
		default:
			http.NotFound(w, r)
		}
	}))
	defer peer.Close()
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", peer.URL)

	hash, err := a.payOrRecoverPoolOrder(context.Background(), peer.URL, camp, short, orderJSON, audit)
	if err != nil {
		t.Fatal(err)
	}
	if hash != strings.Repeat("ab", 32) {
		t.Fatalf("recovered hash=%s", hash)
	}
	if sawFrom != "" {
		t.Fatalf("recover paid again from %s", sawFrom)
	}

	if _, _, err := a.claimHubPoolEscrow(context.Background(), peer.URL, "/api/orders/pool-escrow", camp, hash, orderJSON); err != nil {
		t.Fatal(err)
	}
	if sawOwner != long {
		t.Fatalf("claim owner=%s want long %s", sawOwner, long)
	}

	flip := "0"
	if long[len(long)-1] == '0' {
		flip = "1"
	}
	near := long[:len(long)-1] + flip
	if err := a.recordPoolOrderFundingFrom(context.Background(), camp, near); err == nil {
		t.Fatal("prefix-sharing long debit was recorded")
	}
}

func TestHubPoolEscrowPayToPrefersLongWhenActive(t *testing.T) {
	hub := hubPoolEscrowInfo{
		Address:     "HMC-2222222222222222",
		AddressLong: "HMC-2222222222222222" + strings.Repeat("ab", 24),
	}
	if got := hub.payToAddress(true); got != hub.AddressLong {
		t.Fatalf("pay-to %s want long %s", got, hub.AddressLong)
	}
	if got := hub.payToAddress(false); got != hub.Address {
		t.Fatalf("inactive pay-to %s want legacy %s", got, hub.Address)
	}
	hub.AddressLong = "HMC-not-a-long-address"
	if got := hub.payToAddress(true); got != hub.Address {
		t.Fatalf("invalid long pay-to %s want legacy", got)
	}
}

func TestPoolOrderPaysAdvertisedHubLong(t *testing.T) {
	a, _ := newWalletTestApp(t)
	from := a.signer.Address()
	camp := "campaign-pool-hub-long-pay"
	orderJSON := []byte(`{"title":"paid-scan","dig_package":"scan"}`)
	audit := securityAuditRequest{Title: "paid-scan", DigPackage: "scan", BudgetRuns: 64, BudgetSeconds: 3600, BudgetHMC: 8}
	if err := a.savePoolOrderMirror(context.Background(), camp, audit, "", 3, orderJSON); err != nil {
		t.Fatal(err)
	}
	hubShort := "HMC-2222222222222222"
	hubLong := hubShort + strings.Repeat("cd", 24)
	var sawTo string
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/status" || strings.HasPrefix(r.URL.Path, "/api/status"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"economics_v2": map[string]any{"active_at_tip": true},
				"orders_pool_escrow": map[string]any{
					"enabled": true, "address": hubShort, "address_long": hubLong,
					"memo_prefix": ordersPoolEscrowMemoPrefix, "path": "/api/orders/pool-escrow",
				},
			})
		case r.URL.Path == "/api/address/"+from:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"address": from, "balance_units": chain.HMCToUnits(20), "next_nonce": 3,
			})
		case strings.HasPrefix(r.URL.Path, "/api/tx/by-nonce"):
			_ = json.NewEncoder(w).Encode(map[string]any{"txs": []any{}})
		case r.URL.Path == "/api/tx/send" && r.Method == http.MethodPost:
			var tx chain.TransferTx
			if err := json.NewDecoder(r.Body).Decode(&tx); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			sawTo = tx.To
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
	if sawTo != hubLong {
		t.Fatalf("paid to %s want hub long %s (legacy %s)", sawTo, hubLong, hubShort)
	}
}

func TestPoolOrderRecoversPaymentToLegacyHubWhenLongAdvertised(t *testing.T) {
	a, _ := newWalletTestApp(t)
	from := a.signer.Address()
	camp := "campaign-pool-hub-legacy-recover"
	orderJSON := []byte(`{"title":"paid-scan","dig_package":"scan"}`)
	audit := securityAuditRequest{Title: "paid-scan", DigPackage: "scan", BudgetRuns: 64, BudgetSeconds: 3600, BudgetHMC: 8}
	if err := a.savePoolOrderMirror(context.Background(), camp, audit, "", 5, orderJSON); err != nil {
		t.Fatal(err)
	}
	hubShort := "HMC-2222222222222222"
	hubLong := hubShort + strings.Repeat("ef", 24)
	wantHash := strings.Repeat("11", 32)
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/status" || strings.HasPrefix(r.URL.Path, "/api/status"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"economics_v2": map[string]any{"active_at_tip": true},
				"orders_pool_escrow": map[string]any{
					"enabled": true, "address": hubShort, "address_long": hubLong,
					"memo_prefix": ordersPoolEscrowMemoPrefix, "path": "/api/orders/pool-escrow",
				},
			})
		case strings.HasPrefix(r.URL.Path, "/api/tx/by-nonce"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"txs": []map[string]any{{
					"tx_hash": wantHash, "status": "included",
					"from": from, "to": hubShort, "memo": ordersPoolEscrowMemoPrefix + camp,
				}},
			})
		case r.URL.Path == "/api/tx/send":
			http.Error(w, "must not pay again", 500)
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
	if hash != wantHash {
		t.Fatalf("recovered hash=%s want %s", hash, wantHash)
	}
}
