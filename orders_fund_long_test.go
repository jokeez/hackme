package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"hackme/internal/chain"
)

func TestOrdersFundConfirmAcceptsLongDebitAndRejectsPrefix(t *testing.T) {
	a, _ := newWalletTestApp(t)
	short := a.signer.Address()
	long := a.signer.LongAddress()
	tok := "orders-fund-admin-token-32chars!!"
	t.Setenv("HACKME_ADMIN_TOKEN", tok)
	t.Setenv("HACKME_DESKTOP_MODE", "1")
	t.Setenv("HACKME_ORDERS_HUB_URL", "")

	txHash := "bbbb1234bbbb5678aaaa0000bbbb9999"
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/tx/") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tx_hash":      txHash,
				"status":       "included",
				"from":         long,
				"to":           chain.DevFeeAddress,
				"amount_units": chain.HMCToUnits(20),
				"memo":         chain.OrdersFundMemo(long),
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer peer.Close()
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", peer.URL)

	body, _ := json.Marshal(map[string]any{"tx_hash": txHash, "amount_hmc": 20})
	req := httptest.NewRequest(http.MethodPost, "/api/orders/fund/confirm", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", tok)
	rec := httptest.NewRecorder()
	a.handleOrdersFundAPI(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("long confirm status=%d body=%s", rec.Code, rec.Body.String())
	}
	_, bal, err := a.chain.Wallet(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if bal < 19.9 {
		t.Fatalf("spendable after long confirm=%v", bal)
	}
	prev, ok, err := a.chain.OrdersFundAlreadyApplied(context.Background(), txHash)
	if err != nil || !ok {
		t.Fatalf("applied=%v err=%v", ok, err)
	}
	if prev.FromAddress != long {
		t.Fatalf("recorded debit %s want long %s (short %s)", prev.FromAddress, long, short)
	}

	flip := "0"
	if long[len(long)-1] == '0' {
		flip = "1"
	}
	near := long[:len(long)-1] + flip
	badPeer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/tx/") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tx_hash":      "cccc1234cccc5678aaaa0000cccc9999",
				"status":       "included",
				"from":         near,
				"to":           chain.DevFeeAddress,
				"amount_units": chain.HMCToUnits(20),
				"memo":         chain.OrdersFundMemo(near),
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer badPeer.Close()
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", badPeer.URL)
	badBody, _ := json.Marshal(map[string]any{"tx_hash": "cccc1234cccc5678aaaa0000cccc9999", "amount_hmc": 20})
	reqBad := httptest.NewRequest(http.MethodPost, "/api/orders/fund/confirm", bytes.NewReader(badBody))
	reqBad.Header.Set("Content-Type", "application/json")
	reqBad.Header.Set("X-Hackme-Admin-Token", tok)
	recBad := httptest.NewRecorder()
	a.handleOrdersFundAPI(recBad, reqBad)
	if recBad.Code == http.StatusOK {
		t.Fatalf("prefix-only long debit confirmed: %s", recBad.Body.String())
	}
	_, bal2, _ := a.chain.Wallet(context.Background())
	if bal2 > bal+0.0001 {
		t.Fatalf("prefix confirm inflated %v -> %v", bal, bal2)
	}
}

func TestOrdersFundConfirmRejectsMemoForAnotherOwner(t *testing.T) {
	a, _ := newWalletTestApp(t)
	long := a.signer.LongAddress()
	tok := "orders-fund-admin-token-32chars!!"
	t.Setenv("HACKME_ADMIN_TOKEN", tok)
	t.Setenv("HACKME_DESKTOP_MODE", "1")
	t.Setenv("HACKME_ORDERS_HUB_URL", "")
	txHash := "ffff1234ffff5678aaaa0000ffff1111"
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/tx/") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tx_hash": txHash, "status": "included", "from": long, "to": chain.DevFeeAddress,
				"amount_units": chain.HMCToUnits(20),
				"memo":         chain.OrdersFundMemo("HMC-0123456789abcdef"),
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer peer.Close()
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", peer.URL)
	body, _ := json.Marshal(map[string]any{"tx_hash": txHash, "amount_hmc": 20})
	req := httptest.NewRequest(http.MethodPost, "/api/orders/fund/confirm", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", tok)
	rec := httptest.NewRecorder()
	a.handleOrdersFundAPI(rec, req)
	if rec.Code == http.StatusOK {
		t.Fatalf("foreign memo owner credited: %s", rec.Body.String())
	}
	_, bal, _ := a.chain.Wallet(context.Background())
	if bal > 0.0001 {
		t.Fatalf("spendable=%v", bal)
	}
}

func TestOrdersFundSpendsLongAccountWhenItCoversAlone(t *testing.T) {
	a, _ := newWalletTestApp(t)
	short := a.signer.Address()
	long := a.signer.LongAddress()
	tok := "orders-fund-admin-token-32chars!!"
	t.Setenv("HACKME_ADMIN_TOKEN", tok)
	t.Setenv("HACKME_DESKTOP_MODE", "1")
	t.Setenv("DESKTOP_PROFILE", "orders")
	t.Setenv("HACKME_ORDERS_HUB_URL", "")

	need := chain.HMCToUnits(20) + chain.DefaultTransferMinFee
	var sawFrom string
	txHash := "dddd1234dddd5678aaaa0000dddd9999"
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/status":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"economics_v2": map[string]any{"active_at_tip": true},
			})
		case r.URL.Path == "/api/address/"+short:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"address": short, "balance_units": need + chain.HMCToUnits(5), "next_nonce": 1,
			})
		case r.URL.Path == "/api/address/"+long:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"address": long, "balance_units": need, "next_nonce": 3,
			})
		case r.URL.Path == "/api/tx/send" && r.Method == http.MethodPost:
			var tx chain.TransferTx
			if err := json.NewDecoder(r.Body).Decode(&tx); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			sawFrom = tx.From
			if tx.From != long || tx.Nonce != 3 || tx.Memo != chain.OrdersFundMemo(long) {
				http.Error(w, "unexpected debit", 400)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"tx_hash": txHash, "status": "submitted"})
		case strings.HasPrefix(r.URL.Path, "/api/tx/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tx_hash": txHash, "status": "included", "from": long, "to": chain.DevFeeAddress,
				"amount_units": chain.HMCToUnits(20), "memo": chain.OrdersFundMemo(long),
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer peer.Close()
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", peer.URL)

	body, _ := json.Marshal(map[string]any{"amount_hmc": 20})
	req := httptest.NewRequest(http.MethodPost, "/api/orders/fund", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", tok)
	rec := httptest.NewRecorder()
	a.handleOrdersFundAPI(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("fund status=%d body=%s from=%s", rec.Code, rec.Body.String(), sawFrom)
	}
	if sawFrom != long {
		t.Fatalf("debited %s want long %s", sawFrom, long)
	}
	prev, ok, err := a.chain.OrdersFundAlreadyApplied(context.Background(), txHash)
	if err != nil || !ok || prev.FromAddress != long {
		t.Fatalf("credit from=%s ok=%v err=%v", prev.FromAddress, ok, err)
	}
}

func TestOrdersFundFallsBackToLegacyWhenLongIsShort(t *testing.T) {
	a, _ := newWalletTestApp(t)
	short := a.signer.Address()
	long := a.signer.LongAddress()
	tok := "orders-fund-admin-token-32chars!!"
	t.Setenv("HACKME_ADMIN_TOKEN", tok)
	t.Setenv("HACKME_DESKTOP_MODE", "1")
	t.Setenv("DESKTOP_PROFILE", "orders")
	t.Setenv("HACKME_ORDERS_HUB_URL", "")

	need := chain.HMCToUnits(20) + chain.DefaultTransferMinFee
	var sawFrom string
	txHash := "eeee1234eeee5678aaaa0000eeee9999"
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/status":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"economics_v2": map[string]any{"active_at_tip": true},
			})
		case r.URL.Path == "/api/address/"+short:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"address": short, "balance_units": need, "next_nonce": 4,
			})
		case r.URL.Path == "/api/address/"+long:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"address": long, "balance_units": need - 1, "next_nonce": 0,
			})
		case r.URL.Path == "/api/tx/send" && r.Method == http.MethodPost:
			var tx chain.TransferTx
			if err := json.NewDecoder(r.Body).Decode(&tx); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			sawFrom = tx.From
			_ = json.NewEncoder(w).Encode(map[string]any{"tx_hash": txHash, "status": "submitted"})
		case strings.HasPrefix(r.URL.Path, "/api/tx/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tx_hash": txHash, "status": "included", "from": short, "to": chain.DevFeeAddress,
				"amount_units": chain.HMCToUnits(20), "memo": chain.OrdersFundMemo(short),
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer peer.Close()
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", peer.URL)

	body, _ := json.Marshal(map[string]any{"amount_hmc": 20})
	req := httptest.NewRequest(http.MethodPost, "/api/orders/fund", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", tok)
	rec := httptest.NewRecorder()
	a.handleOrdersFundAPI(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("fund status=%d body=%s", rec.Code, rec.Body.String())
	}
	if sawFrom != short {
		t.Fatalf("debited %s want legacy %s", sawFrom, short)
	}
}

func TestOrdersFundDoesNotAddLongAndLegacyBalances(t *testing.T) {
	a, _ := newWalletTestApp(t)
	short := a.signer.Address()
	long := a.signer.LongAddress()
	tok := "orders-fund-admin-token-32chars!!"
	t.Setenv("HACKME_ADMIN_TOKEN", tok)
	t.Setenv("HACKME_DESKTOP_MODE", "1")
	t.Setenv("DESKTOP_PROFILE", "orders")
	t.Setenv("HACKME_ORDERS_HUB_URL", "")

	need := chain.HMCToUnits(20) + chain.DefaultTransferMinFee
	half := need / 2
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/status":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"economics_v2": map[string]any{"active_at_tip": true},
			})
		case r.URL.Path == "/api/address/"+short:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"address": short, "balance_units": half, "next_nonce": 1,
			})
		case r.URL.Path == "/api/address/"+long:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"address": long, "balance_units": half, "next_nonce": 1,
			})
		case r.URL.Path == "/api/tx/send":
			http.Error(w, "must not debit a merged balance", 500)
		default:
			http.NotFound(w, r)
		}
	}))
	defer peer.Close()
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", peer.URL)

	body, _ := json.Marshal(map[string]any{"amount_hmc": 20})
	req := httptest.NewRequest(http.MethodPost, "/api/orders/fund", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", tok)
	rec := httptest.NewRecorder()
	a.handleOrdersFundAPI(rec, req)
	if rec.Code != http.StatusPaymentRequired {
		t.Fatalf("merged-balance fund status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestEnsureOrdersSpendableDebitsLongWhenShortIsEmpty(t *testing.T) {
	a, _ := newWalletTestApp(t)
	short := a.signer.Address()
	long := a.signer.LongAddress()
	t.Setenv("HACKME_DESKTOP_MODE", "1")
	t.Setenv("DESKTOP_PROFILE", "orders")
	t.Setenv("HACKME_ORDERS_HUB_URL", "")

	need := chain.HMCToUnits(20) + chain.DefaultTransferMinFee
	var sawFrom string
	txHash := "aa111122223333444455556666777788"
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/status":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"economics_v2": map[string]any{"active_at_tip": true},
			})
		case r.URL.Path == "/api/address/"+short:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"address": short, "balance_units": 0, "next_nonce": 1,
			})
		case r.URL.Path == "/api/address/"+long:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"address": long, "balance_units": need + chain.HMCToUnits(1), "next_nonce": 2,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/tx/send":
			var tx chain.TransferTx
			if err := json.NewDecoder(r.Body).Decode(&tx); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			sawFrom = tx.From
			_ = json.NewEncoder(w).Encode(map[string]any{"tx_hash": txHash, "status": "submitted"})
		case strings.HasPrefix(r.URL.Path, "/api/tx/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tx_hash": txHash, "status": "included", "from": long, "to": chain.DevFeeAddress,
				"amount_units": chain.HMCToUnits(20), "memo": chain.OrdersFundMemo(long),
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer peer.Close()
	t.Setenv("HACKME_CANONICAL_CHAIN_URL", peer.URL)

	funded, err := a.ensureOrdersSpendableForBudget(context.Background(), 20)
	if err != nil {
		t.Fatalf("auto-fund from long: %v", err)
	}
	if funded == nil || funded.FromAddress != long {
		t.Fatalf("funded=%+v want from %s", funded, long)
	}
	if sawFrom != long {
		t.Fatalf("debited %s want long %s", sawFrom, long)
	}
}

func TestDashboardOrdersOnChainShowsLongSeparately(t *testing.T) {
	raw, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(raw)
	if !strings.Contains(html, "longOnChainHMC") {
		t.Fatal("dashboard must keep the long on-chain balance distinct")
	}
	if !strings.Contains(html, "never add the two together") {
		t.Fatal("dashboard Orders hint must not merge long and short balances")
	}
}
