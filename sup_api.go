package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"hackme/internal/chain"
	"hackme/internal/netutil"
)

func (a *app) supSettlementNoteForAPI(ctx context.Context) string {
	if a == nil {
		return "SUP pool accrual is coordinator-side; enable genesis for on-chain balances."
	}
	ec, err := a.chain.SUPEconomics(ctx)
	if err == nil && ec.OnChainSettleLive {
		return "SUP on-chain ledger is live (mint + transfer_sup_v1). Exchange listing still follows HMC listing policy."
	}
	return "SUP accrual in coordinator; run scripts/ops/sup_genesis_init.sh on chain host for on-chain SUP."
}

func supOnChainSettleEnabled() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_SUP_ON_CHAIN_SETTLE")))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

func (a *app) handleSUPEconomics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// fimasw 2026-11-20: incomplete-fix sibling — public GET lacked allowRate.
	if !a.allowRate("sup_economics:"+clientIP(r), allowRatePublicOrLoopback(r, 20, 240)) {
		writeAPIError(w, http.StatusTooManyRequests, "rate_limited", "rate limited", nil)
		return
	}
	ec, err := a.chain.SUPEconomics(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "economics": ec})
}

func (a *app) handleSUPGenesisInit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !requireAdminAuthStrict(w, r) {
		return
	}
	if err := a.chain.InitSUPGenesis(r.Context()); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	ec, _ := a.chain.SUPEconomics(r.Context())
	writeJSON(w, map[string]any{"ok": true, "economics": ec})
}

func (a *app) handleSUPMint(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !a.allowLoopbackAdminTxSend(r) && !requireAdminAuthStrict(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	var body struct {
		To          string  `json:"to"`
		AmountSUP   float64 `json:"amount_sup"`
		AmountUnits uint64  `json:"amount_units"`
		Memo        string  `json:"memo"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	units := body.AmountUnits
	if units == 0 && body.AmountSUP > 0 {
		units = chain.SUPToUnits(body.AmountSUP)
	}
	code, err := a.chain.MintSUP(r.Context(), strings.TrimSpace(body.To), units, body.Memo)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "code": code, "error": err.Error()})
		return
	}
	st, _ := a.chain.SupAddressState(r.Context(), body.To)
	writeJSON(w, map[string]any{"ok": true, "address_state": st})
}

func (a *app) handleSUPBurn(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !a.allowLoopbackAdminTxSend(r) && !requireAdminAuthStrict(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	var body struct {
		From        string  `json:"from"`
		AmountSUP   float64 `json:"amount_sup"`
		AmountUnits uint64  `json:"amount_units"`
		Memo        string  `json:"memo"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	from := strings.TrimSpace(body.From)
	if from == "" {
		writeJSON(w, map[string]any{"ok": false, "code": "from_required", "error": "from address required"})
		return
	}
	units := body.AmountUnits
	if units == 0 && body.AmountSUP > 0 {
		units = chain.SUPToUnits(body.AmountSUP)
	}
	if units == 0 {
		st, _ := a.chain.SupAddressState(r.Context(), from)
		units = st.BalanceSUPUnits
	}
	if units == 0 {
		writeJSON(w, map[string]any{"ok": false, "code": "zero_balance", "error": "nothing to burn"})
		return
	}
	code, err := a.chain.BurnSUPForService(r.Context(), from, units, body.Memo)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "code": code, "error": err.Error()})
		return
	}
	st, _ := a.chain.SupAddressState(r.Context(), from)
	writeJSON(w, map[string]any{"ok": true, "burned_sup_units": units, "address_state": st})
}

// handleServiceBurn is the signed, in-block service-burn entry (activation blocker 4). It is the only
// HTTP way to burn SUP/HMS for a service at/above the economy activation height, where the synchronous
// /api/sup/burn refuses. The ed25519 signature over ServiceBurnCanonicalMessage is the authorization
// (owner-proof), so the endpoint is public + rate-limited rather than admin-gated. The burn is booked
// when the next block commits the entry; this returns a pending acknowledgement.
func (a *app) handleServiceBurn(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !a.allowRate("service_burn:"+clientIP(r), 20) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusTooManyRequests)
		writeJSON(w, map[string]any{"ok": false, "error": "rate limited", "code": "rate_limited"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	var body chain.ServiceBurnBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		writeJSON(w, map[string]any{"ok": false, "error": "invalid json", "code": "invalid_json"})
		return
	}
	code, err := a.chain.SubmitServiceBurnV1(r.Context(), body)
	if err != nil {
		status := http.StatusBadRequest
		switch code {
		case "economy_in_block_inactive":
			status = http.StatusConflict
		case "invalid_signature", "address_pubkey_mismatch":
			status = http.StatusForbidden
		case "internal_error":
			status = http.StatusInternalServerError
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "code": code})
		return
	}
	writeJSON(w, map[string]any{
		"ok":           true,
		"status":       "pending",
		"asset":        body.Asset,
		"from":         body.From,
		"amount_units": body.AmountUnits,
		"note":         "committed in the next block",
	})
}

func (a *app) handleSUPTransferSend(w http.ResponseWriter, r *http.Request) {
	if !a.allowRate("sup_tx_send:"+clientIP(r), 20) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "rate limited", "code": "rate_limited"})
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusMethodNotAllowed)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "method not allowed", "code": "method_not_allowed"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid body", "code": "invalid_body"})
		return
	}
	var tx chain.SupTransferTx
	if err := json.Unmarshal(raw, &tx); err != nil {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid json", "code": "invalid_json"})
		return
	}
	simpleSign := strings.TrimSpace(tx.PubKeyEd25519) == "" && strings.TrimSpace(tx.SigEd25519) == ""
	if simpleSign && !a.allowLoopbackAdminTxSend(r) && !a.allowLoopbackDesktopDashboardAuth(r) && !requireAdminAuthStrict(w, r) {
		return
	}
	if simpleSign {
		if strings.TrimSpace(tx.From) == "" && a.signer != nil {
			tx.From = strings.TrimSpace(a.signer.Address())
		}
		if tx.TimestampUnix <= 0 {
			tx.TimestampUnix = time.Now().Unix()
		}
		if code, msg := chain.ValidateSupTransferShape(tx); code != "" {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			writeJSON(w, map[string]any{"error": msg, "code": code})
			return
		}
	}
	canonicalBase := ""
	// Followers must always relay (see handleTransferSend): no loopback-admin local-fork settle.
	if a.shouldUseCanonicalChainAPI() {
		if base := strings.TrimRight(strings.TrimSpace(a.canonicalChainBaseURL()), "/"); base != "" && !canonicalBaseWouldLoopbackProxy(r, base) {
			canonicalBase = base
		}
	}
	if canonicalBase != "" && strings.TrimSpace(tx.PubKeyEd25519) == "" && strings.TrimSpace(tx.SigEd25519) == "" {
		from := strings.TrimSpace(tx.From)
		if from == "" && a.signer != nil {
			from = strings.TrimSpace(a.signer.Address())
			tx.From = from
		}
		if from != "" {
			nonceCtx, nonceCancel := context.WithTimeout(context.Background(), 8*time.Second)
			_, canonSupNonce, nonceOK := a.fetchCanonicalSupTransferState(nonceCtx, from)
			nonceCancel()
			if nonceOK {
				tx.Nonce = canonSupNonce
			}
			if !nonceOK {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusBadGateway)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error":  "could not read canonical sup_next_nonce; refresh wallet and retry",
					"code":   "canonical_sup_nonce_unavailable",
					"source": canonicalBase,
				})
				return
			}
		}
	}
	if strings.TrimSpace(tx.PubKeyEd25519) == "" && strings.TrimSpace(tx.SigEd25519) == "" {
		if a.signer == nil {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			writeJSON(w, map[string]any{
				"error": "node signer unavailable",
				"code":  "signer_unavailable",
			})
			return
		}
		from := strings.TrimSpace(tx.From)
		signerAddr := strings.TrimSpace(a.signer.Address())
		if from == "" {
			tx.From = signerAddr
		} else if !strings.EqualFold(from, signerAddr) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			writeJSON(w, map[string]any{
				"error": "simple signing allowed only for node wallet address",
				"code":  "address_pubkey_mismatch",
			})
			return
		}
		tx.PubKeyEd25519 = strings.TrimSpace(a.signer.PublicKeyHex())
		tx.ChainID = a.txChainIDForSigning(r.Context()) // hub's network id ("" before Economics v2)
		canon, err := tx.CanonicalBytes()
		if err != nil {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			writeJSON(w, map[string]any{
				"error": "invalid tx canonical payload",
				"code":  "invalid_tx_encoding",
			})
			return
		}
		tx.SigEd25519 = strings.TrimSpace(a.signer.SignHex(canon))
	}
	submitRaw, err := json.Marshal(tx)
	if err != nil {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		writeJSON(w, map[string]any{
			"error": "invalid tx canonical payload",
			"code":  "invalid_tx_encoding",
		})
		return
	}
	if canonicalBase != "" {
		var canonStatus int
		var canonBody []byte
		txTimeout := 8 * time.Second
		curlSec := 12
		if envBool("HACKME_DESKTOP_MODE", false) {
			txTimeout = 12 * time.Second
			curlSec = 14
		}
		forwardCtx, forwardCancel := context.WithTimeout(context.Background(), txTimeout+time.Duration(curlSec+2)*time.Second)
		defer forwardCancel()
		req, err := http.NewRequestWithContext(forwardCtx, http.MethodPost, canonicalBase+"/api/sup/tx/send", bytes.NewReader(submitRaw))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			if relayTok := canonicalRelayAdminToken(r); relayTok != "" {
				req.Header.Set("X-Hackme-Admin-Token", relayTok)
			}
			client := netutil.HTTPClientNoRedirect(txTimeout)
			if resp, err := client.Do(req); err == nil && resp != nil {
				defer resp.Body.Close()
				canonBody, _ = io.ReadAll(resp.Body)
				canonStatus = resp.StatusCode
			} else if !coordinatorURLIsLoopback(canonicalBase) {
				curlCtx, cancelCurl := context.WithTimeout(context.Background(), time.Duration(curlSec+2)*time.Second)
				curlHdr := map[string]string{"Content-Type": "application/json"}
				if relayTok := canonicalRelayAdminToken(r); relayTok != "" {
					curlHdr["X-Hackme-Admin-Token"] = relayTok
				}
				st, bod, cerr := postJSONViaCurl(curlCtx, canonicalBase+"/api/sup/tx/send", submitRaw, curlHdr)
				cancelCurl()
				if cerr == nil && st > 0 {
					canonStatus = st
					canonBody = bod
				}
			}
		}
		if canonStatus > 0 {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(canonStatus)
			_, _ = w.Write(canonBody)
			return
		}
		if a.networkModeActive() || a.desktopCanonicalTransfersRequired() {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error":  "canonical chain unreachable; SUP transfer not submitted to local fork",
				"code":   "canonical_unreachable",
				"source": canonicalBase,
			})
			return
		}
	}
	if a.desktopCanonicalTransfersRequired() {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusBadGateway)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": "desktop mode requires canonical chain for SUP transfers",
			"code":  "canonical_required",
		})
		return
	}
	txHash, status, err := a.chain.SubmitSupTransferTx(r.Context(), tx)
	if err != nil {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		writeJSON(w, map[string]any{
			"error": err.Error(),
			"code":  status,
		})
		return
	}
	writeJSON(w, map[string]any{
		"ok":      true,
		"tx_hash": txHash,
		"status":  status,
	})
}

// handleSUPTransferByNonce lists SUP transfers that used (from, nonce) — same contract as
// /api/tx/by-nonce. The SUP settler resolves empty-hash stranded intents from this view.
func (a *app) handleSUPTransferByNonce(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !a.allowRate("sup_tx_by_nonce:"+clientIP(r), 30) {
		w.WriteHeader(http.StatusTooManyRequests)
		writeJSON(w, map[string]any{"error": "rate limited", "code": "rate_limited"})
		return
	}
	from := strings.TrimSpace(r.URL.Query().Get("from"))
	if !chain.IsValidAddress(from) {
		http.Error(w, "from must be an HMC- address", http.StatusBadRequest)
		return
	}
	nonce, err := strconv.ParseUint(strings.TrimSpace(r.URL.Query().Get("nonce")), 10, 64)
	if err != nil || chain.CheckSQLiteBindUint64(nonce) != nil {
		http.Error(w, "nonce must be an unsigned integer in supported range", http.StatusBadRequest)
		return
	}
	txs, err := a.chain.SupTxsByFromNonce(r.Context(), from, nonce)
	if err != nil {
		if errors.Is(err, chain.ErrHeightOutOfRange) {
			http.Error(w, "nonce must be an unsigned integer in supported range", http.StatusBadRequest)
			return
		}
		http.Error(w, "lookup failed", http.StatusInternalServerError)
		return
	}
	if txs == nil {
		txs = []chain.TransferStatusRow{}
	}
	writeJSON(w, map[string]any{"from": from, "nonce": nonce, "asset": "SUP", "txs": txs})
}

// handleSUPTransferByHash reports a SUP transfer status (settlers confirm inclusion with it).
func (a *app) handleSUPTransferByHash(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// Incomplete-fix sibling of sup_tx_by_nonce / public GET throttle series.
	if !a.allowRate("sup_tx_by_hash:"+clientIP(r), allowRatePublicOrLoopback(r, 30, 240)) {
		writeAPIError(w, http.StatusTooManyRequests, "rate_limited", "rate limited", nil)
		return
	}
	h := strings.TrimSpace(strings.TrimPrefix(r.URL.Path, "/api/sup/tx/"))
	if h == "" || len(h) > 128 || strings.Contains(h, "/") {
		http.Error(w, "tx hash required", http.StatusBadRequest)
		return
	}
	row, ok, err := a.chain.SupTxByHash(r.Context(), h)
	if err != nil {
		http.Error(w, "lookup failed", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, row)
}

// handleSUPFeeBurn pays a public-product fee in SUP (holder-signed, one burn per product/payer/ref).
// Internal products (hmc_order) are refused here: their fee is burned inside the operation.
// No unsigned admin path: the primary wallet pays its order fees inside the order open itself.
func (a *app) handleSUPFeeBurn(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !a.allowRate("sup_fee_burn:"+clientIP(r), 20) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusTooManyRequests)
		writeJSON(w, map[string]any{"ok": false, "error": "rate limited", "code": "rate_limited"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	var body chain.SUPFeeBurn
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		writeJSON(w, map[string]any{"ok": false, "error": "invalid json", "code": "invalid_json"})
		return
	}
	code, err := a.chain.BurnSUPForFee(r.Context(), body)
	if err != nil {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		status := http.StatusBadRequest
		if code == "product_internal_only" {
			status = http.StatusForbidden
		}
		w.WriteHeader(status)
		writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "code": code})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "product": body.Product, "ref": body.Ref, "burned_sup_units": body.AmountUnits})
}

func (a *app) handleSUPEarnings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// Incomplete-fix sibling: public earnings read (can fan out / heavy window).
	if !a.allowRate("sup_earnings:"+clientIP(r), allowRatePublicOrLoopback(r, 20, 240)) {
		writeAPIError(w, http.StatusTooManyRequests, "rate_limited", "rate limited", nil)
		return
	}
	if rejectPublicNodeWalletStats(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 32*time.Second)
	defer cancel()
	windowHours := 24
	if v := strings.TrimSpace(r.URL.Query().Get("window_hours")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			windowHours = n
		}
	}
	bucketSec := 3600
	if v := strings.TrimSpace(r.URL.Query().Get("bucket_sec")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			bucketSec = n
		}
	}
	earnAddr := strings.TrimSpace(a.nodeID)
	if q := parseOptionalHMCAddress(r.URL.Query().Get("address")); q != "" {
		earnAddr = q
	}
	if earnAddr == "" {
		http.Error(w, "address required", http.StatusBadRequest)
		return
	}
	source := "local_db"
	canonAttempted := false
	canonOK := false
	forceLocalEarnings := a.miner.Running() && !envBool("HACKME_DESKTOP_MODE", false)
	useCanonEarnings := !forceLocalEarnings && a.shouldUseCanonicalChainAPI() && a.networkModeActive() &&
		(!a.miner.Running() || envBool("HACKME_DESKTOP_MODE", false))
	if useCanonEarnings {
		if base := strings.TrimRight(strings.TrimSpace(a.canonicalChainBaseURL()), "/"); base != "" {
			if u, err := url.Parse(base); err == nil {
				host := strings.ToLower(strings.TrimSpace(u.Host))
				loopback := host == "127.0.0.1:8080" || host == "localhost:8080" ||
					host == "127.0.0.1:18080" || host == "localhost:18080"
				if !loopback {
					canonAttempted = true
					qv := url.Values{}
					qv.Set("window_hours", strconv.Itoa(windowHours))
					qv.Set("bucket_sec", strconv.Itoa(bucketSec))
					qv.Set("address", earnAddr)
					earnURL := strings.TrimRight(base, "/") + "/api/sup/earnings?" + qv.Encode()
					peerSec := 12
					curlSec := 16
					if envBool("HACKME_DESKTOP_MODE", false) {
						peerSec = 5
						curlSec = 6
					}
					peerCtx, cancelPeer := context.WithTimeout(ctx, time.Duration(peerSec)*time.Second)
					req, err := http.NewRequestWithContext(peerCtx, http.MethodGet, earnURL, nil)
					if err == nil {
						client := &http.Client{Timeout: time.Duration(peerSec) * time.Second}
						if resp, err := client.Do(req); err == nil && resp != nil {
							if resp.StatusCode == http.StatusOK {
								var remote map[string]any
								if err := json.NewDecoder(resp.Body).Decode(&remote); err == nil {
									if walletEarningsRemoteUsable(remote, earnAddr) {
										_ = resp.Body.Close()
										cancelPeer()
										canonOK = true
										finalizeWalletEarningsCanonicalProxy(remote)
										writeJSON(w, remote)
										return
									}
								}
							}
							_ = resp.Body.Close()
						}
					}
					cancelPeer()
					curlCtx, cancelCurl := context.WithTimeout(ctx, time.Duration(curlSec+2)*time.Second)
					parsed, curlErr := fetchJSONViaCurlMax(curlCtx, earnURL, nil, curlSec)
					cancelCurl()
					if curlErr == nil && walletEarningsRemoteUsable(parsed, earnAddr) {
						canonOK = true
						finalizeWalletEarningsCanonicalProxy(parsed)
						writeJSON(w, parsed)
						return
					}
				}
			}
		}
	}
	earnings, err := a.chain.SupWalletEarningsSummary(ctx, earnAddr, windowHours, bucketSec)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	out := map[string]any{
		"ok":     true,
		"source": source,
		"asset":  "SUP",
		"data":   earnings,
	}
	if canonAttempted && !canonOK && earnings.TxCountWindow == 0 && len(earnings.Buckets) == 0 {
		out["canonical_earnings_unavailable"] = true
	}
	writeJSON(w, out)
}

func (a *app) handleSUPTransferPool(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// fimasw 2026-11-20: incomplete-fix sibling — public GET lacked allowRate.
	if !a.allowRate("sup_tx_pool:"+clientIP(r), allowRatePublicOrLoopback(r, 20, 240)) {
		writeAPIError(w, http.StatusTooManyRequests, "rate_limited", "rate limited", nil)
		return
	}
	rows, err := a.chain.SupTransferPool(r.Context(), 500)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "asset": "SUP", "txs": rows})
}
