package main

// Self-serve pool orders paid on chain (customer Orders node side). See orders_pool_escrow.go
// for the hub side and the whole flow.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"hackme/internal/chain"
	"hackme/internal/fuzzingcli"
	"hackme/internal/logsafe"
	"hackme/internal/netutil"
	"hackme/internal/poolsync"
)

type hubPoolEscrowInfo struct {
	Enabled     bool   `json:"enabled"`
	Address     string `json:"address"`
	AddressLong string `json:"address_long"`
	MemoPrefix  string `json:"memo_prefix"`
	Path        string `json:"path"`
}

// payToAddress prefers the advertised hub long account for new payments when
// long addresses are active. The legacy address stays valid for recovery.
func (h hubPoolEscrowInfo) payToAddress(longActive bool) string {
	long := strings.TrimSpace(h.AddressLong)
	if longActive && chain.IsLongAddress(long) {
		return long
	}
	return strings.TrimSpace(h.Address)
}

func (h hubPoolEscrowInfo) lookupPayToAddresses(longActive bool) []string {
	seen := map[string]bool{}
	out := make([]string, 0, 2)
	for _, addr := range []string{h.payToAddress(longActive), strings.TrimSpace(h.Address), strings.TrimSpace(h.AddressLong)} {
		if addr == "" || seen[addr] || !chain.IsValidAddress(addr) {
			continue
		}
		seen[addr] = true
		out = append(out, addr)
	}
	return out
}

// fetchHubPoolEscrowInfo reads the hub's advertised pool-order route from canonical /api/status.
func (a *app) fetchHubPoolEscrowInfo(ctx context.Context, base string) (hubPoolEscrowInfo, error) {
	var out hubPoolEscrowInfo
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, base+"/api/status?lite=1", nil)
	if err != nil {
		return out, err
	}
	resp, err := netutil.HTTPClientNoRedirect(10 * time.Second).Do(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	var st struct {
		OrdersPoolEscrow *hubPoolEscrowInfo `json:"orders_pool_escrow"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&st); err != nil {
		return out, err
	}
	if st.OrdersPoolEscrow == nil || !st.OrdersPoolEscrow.Enabled || !chain.IsValidAddress(st.OrdersPoolEscrow.Address) ||
		st.OrdersPoolEscrow.MemoPrefix != ordersPoolEscrowMemoPrefix || !strings.HasPrefix(st.OrdersPoolEscrow.Path, "/api/") {
		return out, fmt.Errorf("the network does not accept paid pool orders yet")
	}
	info := *st.OrdersPoolEscrow
	info.Address = strings.TrimSpace(info.Address)
	info.AddressLong = strings.TrimSpace(info.AddressLong)
	if info.AddressLong != "" && !chain.IsLongAddress(info.AddressLong) {
		info.AddressLong = ""
	}
	return info, nil
}

func (a *app) handleOrdersPoolOrder(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed", nil)
		return
	}
	if !a.allowRate("orders_pool_order:"+clientIP(r), 1) {
		writeAPIError(w, http.StatusTooManyRequests, "rate_limited", "rate limited", nil)
		return
	}
	if !requireAdminAuthStrict(w, r) {
		return
	}
	logAdminAction(r, "orders_pool_order")
	if a.signer == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "signer_unavailable", "node wallet unavailable", nil)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, ordersPoolEscrowMaxBodySize+1))
	if err != nil || len(body) > ordersPoolEscrowMaxBodySize {
		writeAPIError(w, http.StatusRequestEntityTooLarge, "body_too_large", "request too large", nil)
		return
	}
	var order ordersPoolOrder
	if err := json.Unmarshal(body, &order); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_json", "invalid json", nil)
		return
	}
	// Same builder the hub runs: the price we pay is the price the hub will check.
	audit, err := ciBuildAuditRequest(order.ciDigRequest, ciPolicy{AllowDeep: true, AllowPool: true})
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_order", err.Error(), nil)
		return
	}
	clientCampaignID, idErr := poolOrderClientCampaignID(order.CampaignID)
	if idErr != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_campaign_id", idErr.Error(), nil)
		return
	}
	if clientCampaignID != "" {
		order.CampaignID = clientCampaignID
	}
	orderJSON, _ := json.Marshal(order)
	base := strings.TrimRight(strings.TrimSpace(a.canonicalChainBaseURL()), "/")
	if base == "" {
		writeAPIError(w, http.StatusConflict, "no_canonical_chain", "this node has no canonical chain to pay on", nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()

	localOwner := strings.TrimSpace(a.signer.Address())
	if clientCampaignID != "" {
		if a.replayExistingPoolOrder(w, ctx, base, localOwner, clientCampaignID, orderJSON) {
			return
		}
	}
	if camp, txHash, storedOrder, found := a.inFlightPoolOrder(ctx, localOwner); found {
		if clientCampaignID != "" && camp != clientCampaignID {
			writeAPIError(w, http.StatusConflict, "pool_order_in_flight",
				"a paid pool order is still being claimed; retry that order instead of paying again",
				map[string]any{"campaign_id": camp, "tx_hash": txHash})
			return
		}
		if !bytes.Equal(bytes.TrimSpace(storedOrder), bytes.TrimSpace(orderJSON)) {
			writeAPIError(w, http.StatusConflict, "pool_order_in_flight",
				"a paid pool order is still being claimed; retry that order instead of paying again",
				map[string]any{"campaign_id": camp, "tx_hash": txHash})
			return
		}
		from := a.poolOrderConcreteFrom(ctx, camp)
		if strings.TrimSpace(txHash) == "" {
			paid, payErr := a.payOrRecoverPoolOrder(ctx, base, camp, from, storedOrder, audit)
			if payErr != nil {
				writeAPIError(w, http.StatusBadGateway, "payment_submit_failed", payErr.Error(),
					map[string]any{"campaign_id": camp})
				return
			}
			txHash = paid
		}
		a.finishPaidPoolOrder(w, ctx, base, camp, txHash, storedOrder)
		return
	}

	if _, err := a.fetchHubPoolEscrowInfo(ctx, base); err != nil {
		writeAPIError(w, http.StatusConflict, "pool_orders_unavailable", err.Error()+" — run the scan locally instead", nil)
		return
	}
	price := chain.HMCToUnits(audit.BudgetHMC)
	fee := chain.DefaultTransferMinFee
	from, nonce, bal, debitErr := a.selectPoolOrderDebit(ctx, base, price+fee)
	if debitErr != nil {
		writeAPIError(w, debitErr.HTTPStatus, debitErr.Code, debitErr.Msg, debitErr.Extra)
		return
	}
	if bal < price+fee {
		writeAPIError(w, http.StatusPaymentRequired, "insufficient_on_chain",
			fmt.Sprintf("%s costs %.8f HMC (+%.8f network fee); this account has %.8f HMC", audit.DigPackage,
				chain.UnitsToHMC(price), chain.UnitsToHMC(fee), chain.UnitsToHMC(bal)),
			map[string]any{"price_hmc": chain.UnitsToHMC(price), "on_chain_hmc": chain.UnitsToHMC(bal), "address": from})
		return
	}
	campaignID := clientCampaignID
	if campaignID == "" {
		campaignID = "campaign-pool-" + time.Now().UTC().Format("20060102t150405") + fmt.Sprintf("%06d", time.Now().Nanosecond()/1000)
	}

	// Record the intent, including the payer nonce and campaign-scoped memo, before
	// submitting payment. A crash after submit then resumes this campaign instead of
	// minting a new id and paying the hub again. Local owner_ref stays the legacy
	// wallet key; funding_from is the concrete on-chain debit.
	if err := a.savePoolOrderMirror(ctx, campaignID, audit, "", nonce, orderJSON); err != nil {
		writeAPIError(w, http.StatusInternalServerError, "pool_order_intent_failed",
			"could not record the pool order before payment", nil)
		return
	}
	if err := a.recordPoolOrderFundingFrom(ctx, campaignID, from); err != nil {
		writeAPIError(w, http.StatusInternalServerError, "pool_order_intent_failed",
			"could not record the pool order debit account", nil)
		return
	}
	txHash, err := a.payOrRecoverPoolOrder(ctx, base, campaignID, from, orderJSON, audit)
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, "payment_submit_failed", err.Error(),
			map[string]any{"campaign_id": campaignID})
		return
	}
	a.finishPaidPoolOrder(w, ctx, base, campaignID, txHash, orderJSON)
}

// inFlightPoolOrder returns the newest pool order that is still waiting to be paid or claimed.
// An unpaid intent (empty funding_tx_hash) is in-flight so a retry reuses the campaign id.
func (a *app) inFlightPoolOrder(ctx context.Context, owner string) (campaignID, txHash string, orderJSON []byte, ok bool) {
	if a == nil || a.db == nil {
		return "", "", nil, false
	}
	owner = strings.TrimSpace(owner)
	rows, err := a.db.QueryContext(ctx, `
		SELECT id, COALESCE(config_json,'{}') FROM fuzz_campaigns
		 WHERE owner_ref = ? ORDER BY created_at DESC LIMIT 32`, owner)
	if err != nil {
		return "", "", nil, false
	}
	defer rows.Close()
	for rows.Next() {
		var id, cfgRaw string
		if err := rows.Scan(&id, &cfgRaw); err != nil {
			return "", "", nil, false
		}
		cfg := parseMapJSON(cfgRaw)
		if !truthy(cfg["pool_claim_pending"]) {
			continue
		}
		stored := []byte(toString(cfg["pool_claim_order"]))
		if len(stored) == 0 {
			continue
		}
		return strings.TrimSpace(id), strings.TrimSpace(toString(cfg["funding_tx_hash"])), stored, true
	}
	return "", "", nil, false
}

// selectPoolOrderDebit picks the concrete account that pays a pool order.
// Long is preferred when that account alone covers price+fee. Balances are never added.
func (a *app) selectPoolOrderDebit(ctx context.Context, base string, need uint64) (from string, nonce, balUnits uint64, err *ordersAutoFundError) {
	short := strings.TrimSpace(a.signer.Address())
	long := strings.TrimSpace(a.signer.LongAddress())
	addrCtx, addrCancel := context.WithTimeout(ctx, 10*time.Second)
	defer addrCancel()
	shortBal, shortNonce, shortOK := a.fetchCanonicalAddressState(addrCtx, short)
	longActive := long != "" && long != short && a.canonicalLongAddressesActive(addrCtx, base)
	var longBal, longNonce uint64
	var longOK bool
	if longActive {
		longBal, longNonce, longOK = a.fetchCanonicalAddressState(addrCtx, long)
	}
	if longActive && longOK && longBal >= need {
		return long, longNonce, longBal, nil
	}
	if shortOK && shortBal >= need {
		return short, shortNonce, shortBal, nil
	}
	if !shortOK && !(longActive && longOK) {
		return "", 0, 0, &ordersAutoFundError{
			HTTPStatus: http.StatusBadGateway,
			Code:       "canonical_balance_unavailable",
			Msg:        "could not read the on-chain balance",
		}
	}
	extra := map[string]any{
		"price_hmc":      chain.UnitsToHMC(need - chain.DefaultTransferMinFee),
		"fee_units":      chain.DefaultTransferMinFee,
		"orders_address": short,
		"on_chain_hmc":   chain.UnitsToHMC(shortBal),
	}
	if longActive && longOK {
		extra["on_chain_long_hmc"] = chain.UnitsToHMC(longBal)
		extra["orders_long_address"] = long
	}
	msg := fmt.Sprintf("legacy on-chain balance %.8f HMC < need %.8f HMC (price+fee)",
		chain.UnitsToHMC(shortBal), chain.UnitsToHMC(need))
	if longActive && longOK {
		msg += fmt.Sprintf("; long account %.8f HMC is a separate balance and is also short", chain.UnitsToHMC(longBal))
	}
	return "", 0, 0, &ordersAutoFundError{
		HTTPStatus: http.StatusPaymentRequired,
		Code:       "insufficient_on_chain",
		Msg:        msg,
		Extra:      extra,
	}
}

// poolOrderConcreteFrom is the stored debit account, or the legacy wallet for
// intents recorded before funding_from existed. It never collapses a long debit.
func (a *app) poolOrderConcreteFrom(ctx context.Context, campaignID string) string {
	cfg := a.poolOrderConfig(ctx, campaignID)
	if got, ok := a.ordersFundOwnedDebit(toString(cfg["funding_from"])); ok {
		return got
	}
	if a.signer == nil {
		return ""
	}
	return strings.TrimSpace(a.signer.Address())
}

func (a *app) recordPoolOrderFundingFrom(ctx context.Context, campaignID, from string) error {
	owned, ok := a.ordersFundOwnedDebit(from)
	if !ok {
		return fmt.Errorf("pool order debit is not this wallet's legacy or long account")
	}
	var cfgRaw string
	if err := a.db.QueryRowContext(ctx, `SELECT COALESCE(config_json,'{}') FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&cfgRaw); err != nil {
		return err
	}
	cfg := parseMapJSON(cfgRaw)
	cfg["funding_from"] = owned
	_, err := a.db.ExecContext(ctx, `UPDATE fuzz_campaigns SET config_json=? WHERE id=?`, marshalMapJSON(cfg), campaignID)
	return err
}

// payOrRecoverPoolOrder pays the hub for campaignID, or adopts a transfer already
// submitted with that campaign's memo. The memo is the payment idempotency key.
func (a *app) payOrRecoverPoolOrder(ctx context.Context, base, campaignID, from string, orderJSON []byte, audit securityAuditRequest) (string, error) {
	if owned, ok := a.ordersFundOwnedDebit(from); ok {
		from = owned
	} else {
		return "", fmt.Errorf("pool order debit is not this wallet's legacy or long account")
	}
	cfg := a.poolOrderConfig(ctx, campaignID)
	if stored, ok := a.ordersFundOwnedDebit(toString(cfg["funding_from"])); ok {
		from = stored
	}
	if tx := strings.TrimSpace(toString(cfg["funding_tx_hash"])); tx != "" {
		return tx, nil
	}
	hub, err := a.fetchHubPoolEscrowInfo(ctx, base)
	if err != nil {
		return "", err
	}
	memo := hub.MemoPrefix + campaignID
	longActive := a.canonicalLongAddressesActive(ctx, base)
	payTo := hub.payToAddress(longActive)
	nonceRaw := strings.TrimSpace(toString(cfg["funding_nonce"]))
	nonce := asUint64(cfg["funding_nonce"])
	if nonceRaw != "" {
		if hash, found, lookErr := a.lookupPoolOrderFundingToHub(ctx, base, from, nonce, memo, hub, longActive); lookErr != nil {
			return "", lookErr
		} else if found {
			if err := a.savePoolOrderMirror(ctx, campaignID, audit, hash, nonce, orderJSON); err != nil {
				return "", err
			}
			return hash, nil
		}
	}

	price := chain.HMCToUnits(audit.BudgetHMC)
	fee := chain.DefaultTransferMinFee
	bal, nextNonce, ok := a.fetchCanonicalAddressState(ctx, from)
	if !ok {
		return "", fmt.Errorf("could not read the on-chain balance")
	}
	if nonceRaw == "" {
		nonce = nextNonce
		if hash, found, lookErr := a.lookupPoolOrderFundingToHub(ctx, base, from, nonce, memo, hub, longActive); lookErr != nil {
			return "", lookErr
		} else if found {
			if err := a.savePoolOrderMirror(ctx, campaignID, audit, hash, nonce, orderJSON); err != nil {
				return "", err
			}
			return hash, nil
		}
	} else if nextNonce != nonce {
		// The stored slot was consumed. Paying a new nonce without seeing this memo
		// can debit the wallet twice if the first submit actually landed.
		return "", fmt.Errorf("payment nonce already used; not paying campaign %s again", campaignID)
	}
	if bal < price+fee {
		return "", fmt.Errorf("%s costs %.8f HMC (+%.8f network fee); this wallet has %.8f HMC", audit.DigPackage,
			chain.UnitsToHMC(price), chain.UnitsToHMC(fee), chain.UnitsToHMC(bal))
	}
	if err := a.savePoolOrderMirror(ctx, campaignID, audit, "", nonce, orderJSON); err != nil {
		return "", err
	}

	tx := chain.TransferTx{
		TxType:        "transfer_v1",
		SigAlg:        chain.TransferSigAlgEd25519,
		From:          from,
		To:            payTo,
		AmountUnits:   price,
		FeeUnits:      fee,
		Nonce:         nonce,
		TimestampUnix: time.Now().Unix(),
		Memo:          memo,
		PubKeyEd25519: strings.TrimSpace(a.signer.PublicKeyHex()),
	}
	tx.ChainID = a.txChainIDForSigning(ctx)
	canon, err := tx.CanonicalBytes()
	if err != nil {
		return "", err
	}
	tx.SigEd25519 = strings.TrimSpace(a.signer.SignHex(canon))
	raw, _ := json.Marshal(tx)
	txHash, submitStatus, err := a.relayOrdersFundTransfer(ctx, base, raw)
	if err != nil || txHash == "" {
		if hash, found, lookErr := a.lookupPoolOrderFundingToHub(ctx, base, from, nonce, memo, hub, longActive); lookErr == nil && found {
			_ = a.savePoolOrderMirror(ctx, campaignID, audit, hash, nonce, orderJSON)
			return hash, nil
		}
		if err == nil {
			err = fmt.Errorf("payment submit failed (%s)", submitStatus)
		}
		return "", err
	}
	log.Printf("orders pool order: %s paid %.8f HMC to hub escrow (tx %s)", logsafe.ID(campaignID), chain.UnitsToHMC(price), logsafe.ID(txHash))
	if err := a.savePoolOrderMirror(ctx, campaignID, audit, txHash, nonce, orderJSON); err != nil {
		return "", err
	}
	return txHash, nil
}

func (a *app) poolOrderConfig(ctx context.Context, campaignID string) map[string]any {
	if a == nil || a.db == nil {
		return map[string]any{}
	}
	var cfgRaw string
	_ = a.db.QueryRowContext(ctx, `SELECT COALESCE(config_json,'{}') FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&cfgRaw)
	return parseMapJSON(cfgRaw)
}

func matchPoolOrderFunding(txs []chain.TransferStatusRow, memo, to string) string {
	memo = strings.TrimSpace(memo)
	to = strings.TrimSpace(to)
	for _, tx := range txs {
		st := strings.ToLower(strings.TrimSpace(tx.Status))
		if st == "rejected" || st == "failed" {
			continue
		}
		if strings.TrimSpace(tx.Memo) != memo {
			continue
		}
		if to != "" && !strings.EqualFold(strings.TrimSpace(tx.To), to) {
			continue
		}
		if h := strings.TrimSpace(tx.TxHash); h != "" {
			return h
		}
	}
	return ""
}

// lookupPoolOrderFunding finds a not-rejected transfer for this campaign memo.
// A lookup error is fail-closed: paying again without knowing whether the first
// submit landed can debit the wallet twice.
//
// Public nginx on hackme.tech deny-by-defaults /api/ and never published
// GET /api/tx/by-nonce (the hash route is [A-Za-z0-9]+, so the hyphenated path
// falls through to 403). Hub loopback still answers by-nonce. Desktop nodes
// talking to the public hub therefore reconstruct the same (from, nonce) view
// from already-public reads: /api/tx/pool, /api/address/{addr},
// /api/wallet/activity, and /api/tx/{hash}. An unknown slot is never treated as
// confirmed.
func (a *app) lookupPoolOrderFunding(ctx context.Context, base, from string, nonce uint64, memo, to string) (string, bool, error) {
	hash, answered, err := a.fetchCanonicalPoolFundingByNonce(ctx, base, from, nonce, memo, to)
	if answered && err == nil {
		if hash != "" {
			return hash, true, nil
		}
		if local, localFound, localErr := a.localPoolOrderFundingIfAuthoritative(ctx, base, from, nonce, memo, to); localErr != nil {
			return "", false, localErr
		} else if localFound {
			return local, true, nil
		}
		return "", false, nil
	}
	if hash, found, decided := a.lookupPoolOrderFundingPublic(ctx, base, from, nonce, memo, to); decided {
		if found {
			return hash, true, nil
		}
		return "", false, nil
	}
	if local, localFound, localErr := a.localPoolOrderFundingIfAuthoritative(ctx, base, from, nonce, memo, to); localErr != nil {
		return "", false, localErr
	} else if localFound {
		return local, true, nil
	} else if a.localChainAuthoritativeFor(ctx, base) {
		return "", false, nil
	}
	return "", false, fmt.Errorf("canonical payment lookup failed")
}

// localChainAuthoritativeFor is true when this node's ledger is the canonical
// view, or when the local tip hash matches the canonical tip. A lagging desktop
// replica must not report an empty slot as unused.
func (a *app) localChainAuthoritativeFor(ctx context.Context, base string) bool {
	if a == nil || a.chain == nil {
		return false
	}
	if a.canonicalBaseIsSelfNode(base) {
		return true
	}
	localH, localHash, err := a.chain.Tip(ctx)
	if err != nil || strings.TrimSpace(localHash) == "" {
		return false
	}
	st, status, ferr := a.fetchCanonicalPublicJSON(ctx, strings.TrimRight(base, "/")+"/api/status?lite=1")
	if ferr != nil || status != http.StatusOK || st == nil {
		return false
	}
	canonHash := strings.TrimSpace(asString(st["canonical_tip_hash"]))
	if canonHash == "" {
		canonHash = strings.TrimSpace(asString(st["tip_hash"]))
	}
	canonH := asUint64(st["canonical_tip_height"])
	if canonH == 0 {
		canonH = asUint64(st["tip_height"])
	}
	return canonHash != "" && strings.EqualFold(canonHash, localHash) && canonH == localH
}

func (a *app) localPoolOrderFundingIfAuthoritative(ctx context.Context, base, from string, nonce uint64, memo, to string) (string, bool, error) {
	if !a.localChainAuthoritativeFor(ctx, base) {
		return "", false, nil
	}
	txs, err := a.chain.TransfersByFromNonce(ctx, from, nonce)
	if err != nil {
		return "", false, fmt.Errorf("canonical payment lookup failed")
	}
	if hash := matchPoolOrderFunding(txs, memo, to); hash != "" {
		return hash, true, nil
	}
	return "", false, nil
}

// lookupPoolOrderFundingPublic rebuilds a (from, nonce) payment view from routes
// that public nginx already publishes. decided is false when those reads cannot
// prove either a match or an unused slot.
func (a *app) lookupPoolOrderFundingPublic(ctx context.Context, base, from string, nonce uint64, memo, to string) (hash string, found, decided bool) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	from = strings.TrimSpace(from)
	if base == "" || from == "" {
		return "", false, false
	}
	if h := a.matchPoolOrderFundingFromPool(ctx, base, from, nonce, memo, to); h != "" {
		return h, true, true
	}
	if h := a.matchPoolOrderFundingFromActivity(ctx, base, from, nonce, memo, to); h != "" {
		return h, true, true
	}
	_, nextNonce, ok := a.fetchCanonicalAddressState(ctx, from)
	if !ok {
		return "", false, false
	}
	if nextNonce == nonce {
		// Included transfers consume the slot. A still-pending payment would have
		// matched in the public mempool above. Re-read the pool so a submit that
		// landed between the first scan and the nonce read is not treated as unused.
		if h := a.matchPoolOrderFundingFromPool(ctx, base, from, nonce, memo, to); h != "" {
			return h, true, true
		}
		pool, status, err := a.fetchCanonicalPublicJSON(ctx, base+"/api/tx/pool")
		if err != nil || status != http.StatusOK || pool == nil {
			return "", false, false
		}
		return "", false, true
	}
	return "", false, false
}

func (a *app) matchPoolOrderFundingFromPool(ctx context.Context, base, from string, nonce uint64, memo, to string) string {
	parsed, status, err := a.fetchCanonicalPublicJSON(ctx, strings.TrimRight(base, "/")+"/api/tx/pool")
	if err != nil || status != http.StatusOK || parsed == nil {
		return ""
	}
	raw, _ := json.Marshal(parsed["txs"])
	var txs []chain.TransferStatusRow
	_ = json.Unmarshal(raw, &txs)
	filtered := make([]chain.TransferStatusRow, 0, len(txs))
	for _, tx := range txs {
		if !strings.EqualFold(strings.TrimSpace(tx.From), from) {
			continue
		}
		if tx.Nonce != nonce {
			continue
		}
		filtered = append(filtered, tx)
	}
	return matchPoolOrderFunding(filtered, memo, to)
}

func (a *app) matchPoolOrderFundingFromActivity(ctx context.Context, base, from string, nonce uint64, memo, to string) string {
	u := strings.TrimRight(base, "/") + "/api/wallet/activity?address=" + url.QueryEscape(from) + "&limit=80&window_hours=720"
	parsed, status, err := a.fetchCanonicalPublicJSON(ctx, u)
	if err != nil || status != http.StatusOK || parsed == nil {
		return ""
	}
	data, _ := parsed["data"].(map[string]any)
	if data == nil {
		data = parsed
	}
	recent, _ := data["recent"].([]any)
	memo = strings.TrimSpace(memo)
	for _, item := range recent {
		row, _ := item.(map[string]any)
		if row == nil {
			continue
		}
		if memo != "" && strings.TrimSpace(asString(row["memo"])) != memo {
			continue
		}
		txHash := strings.TrimSpace(asString(row["tx_hash"]))
		if txHash == "" {
			continue
		}
		txMap, txStatus, txErr := a.fetchCanonicalPublicJSON(ctx, strings.TrimRight(base, "/")+"/api/tx/"+url.PathEscape(txHash))
		if txErr != nil || txStatus != http.StatusOK || txMap == nil {
			continue
		}
		raw, _ := json.Marshal([]map[string]any{txMap})
		var txs []chain.TransferStatusRow
		_ = json.Unmarshal(raw, &txs)
		if len(txs) == 0 {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(txs[0].From), from) || txs[0].Nonce != nonce {
			continue
		}
		if h := matchPoolOrderFunding(txs, memo, to); h != "" {
			return h
		}
	}
	return ""
}

func (a *app) fetchCanonicalPublicJSON(ctx context.Context, u string) (map[string]any, int, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return nil, 0, err
	}
	resp, err := netutil.HTTPClientHTTP1NoRedirect(8 * time.Second).Do(req)
	if err == nil && resp != nil {
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if resp.StatusCode == http.StatusOK {
			var parsed map[string]any
			if json.Unmarshal(body, &parsed) == nil {
				return parsed, resp.StatusCode, nil
			}
		} else {
			return nil, resp.StatusCode, nil
		}
	}
	curlCtx, curlCancel := context.WithTimeout(ctx, 8*time.Second)
	parsed, curlErr := fetchJSONViaCurl(curlCtx, u, nil)
	curlCancel()
	if curlErr != nil {
		if err != nil {
			return nil, 0, err
		}
		return nil, 0, curlErr
	}
	return parsed, http.StatusOK, nil
}

// lookupPoolOrderFundingToHub recovers a campaign payment sent to either hub form.
// A payment to the long account must not be missed just because the advertised
// legacy address is still present.
func (a *app) lookupPoolOrderFundingToHub(ctx context.Context, base, from string, nonce uint64, memo string, hub hubPoolEscrowInfo, longActive bool) (string, bool, error) {
	var lastErr error
	for _, to := range hub.lookupPayToAddresses(longActive) {
		hash, found, err := a.lookupPoolOrderFunding(ctx, base, from, nonce, memo, to)
		if err != nil {
			lastErr = err
			continue
		}
		if found {
			return hash, true, nil
		}
	}
	if lastErr != nil {
		return "", false, lastErr
	}
	return "", false, nil
}

func (a *app) fetchCanonicalPoolFundingByNonce(ctx context.Context, base, from string, nonce uint64, memo, to string) (string, bool, error) {
	u := strings.TrimRight(base, "/") + "/api/tx/by-nonce?from=" + url.QueryEscape(from) + "&nonce=" + fmt.Sprintf("%d", nonce)
	parsed, status, err := a.fetchCanonicalPublicJSON(ctx, u)
	if err != nil {
		return "", false, fmt.Errorf("canonical payment lookup failed")
	}
	if status != http.StatusOK || parsed == nil {
		return "", false, fmt.Errorf("canonical payment lookup failed")
	}
	raw, _ := json.Marshal(parsed["txs"])
	var txs []chain.TransferStatusRow
	_ = json.Unmarshal(raw, &txs)
	return matchPoolOrderFunding(txs, memo, to), true, nil
}

// finishPaidPoolOrder waits for inclusion and claims the hub escrow for an already-paid campaign.
func (a *app) finishPaidPoolOrder(w http.ResponseWriter, ctx context.Context, base, campaignID, txHash string, orderJSON []byte) {
	hub, err := a.fetchHubPoolEscrowInfo(ctx, base)
	if err != nil {
		writeAPIError(w, http.StatusConflict, "pool_orders_unavailable", err.Error()+" — run the scan locally instead",
			map[string]any{"campaign_id": campaignID, "tx_hash": txHash})
		return
	}
	a.holdPoolMirrorSync(campaignID, 10*time.Minute)
	defer a.holdPoolMirrorSync(campaignID, 0)

	included := false
	for deadline := time.Now().Add(4 * time.Minute); time.Now().Before(deadline) && !included; {
		if m, ferr := a.fetchCanonicalTransferMap(ctx, base, txHash); ferr == nil && m != nil {
			switch strings.ToLower(strings.TrimSpace(fmt.Sprint(m["status"]))) {
			case "included", "applied", "confirmed":
				included = true
				continue
			case "rejected", "failed":
				writeAPIError(w, http.StatusBadGateway, "payment_rejected", fmt.Sprint("payment rejected: ", m["reject_code"]), map[string]any{"tx_hash": txHash, "campaign_id": campaignID})
				return
			}
		}
		select {
		case <-ctx.Done():
			deadline = time.Now()
		case <-time.After(3 * time.Second):
		}
	}
	if !included {
		writeAPIError(w, http.StatusAccepted, "payment_pending",
			"payment sent but not yet in a block; this node claims the order automatically once it is", map[string]any{"campaign_id": campaignID, "tx_hash": txHash})
		return
	}

	res, status, err := a.claimHubPoolEscrow(ctx, base, hub.Path, campaignID, txHash, orderJSON)
	if err != nil {
		if poolClaimTerminal(err) {
			a.markPoolOrderClaimFailed(ctx, campaignID, err)
		}
		writeAPIError(w, http.StatusBadGateway, "hub_claim_failed", err.Error(),
			map[string]any{"campaign_id": campaignID, "tx_hash": txHash, "hub_status": status,
				"note": "the payment is on chain; this node retries the claim, and the hub refunds it if the order cannot be created"})
		return
	}
	a.finishPoolOrderClaim(ctx, campaignID, res)
	delete(res, "orders_owner_secret")
	res["campaign_id"] = campaignID
	res["funding_tx_hash"] = txHash
	res["execution"] = "pool"
	res["report_url"] = base + "/api/fuzz/campaigns/" + url.PathEscape(campaignID) + "/report.html"
	res["gate_url"] = base + "/api/fuzz/campaigns/" + url.PathEscape(campaignID) + "/gate?max_critical=0&max_high=0"
	res["pulse_url"] = base + "/api/fuzz/campaigns/" + url.PathEscape(campaignID) + "/pulse"
	writeJSON(w, res)
}

// claimHubPoolEscrow sends the signed claim, retrying while the hub has not seen the block yet.
func (a *app) claimHubPoolEscrow(ctx context.Context, base, path, campaignID, txHash string, orderJSON []byte) (map[string]any, int, error) {
	from := a.poolOrderConcreteFrom(ctx, campaignID)
	var lastErr error
	lastStatus := 0
	for attempt := 0; attempt < 12; attempt++ {
		ts := time.Now().Unix()
		sig := a.signer.SignHex(ordersPoolEscrowSigningBytes(campaignID, txHash, from, ts, orderJSON))
		body, _ := json.Marshal(map[string]any{
			"campaign_id":          campaignID,
			"owner_address":        from,
			"owner_pubkey_ed25519": strings.TrimSpace(a.signer.PublicKeyHex()),
			"funding_tx_hash":      txHash,
			"timestamp_unix":       ts,
			"sig_ed25519":          sig,
			"order":                json.RawMessage(orderJSON),
		})
		cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
		req, _ := http.NewRequestWithContext(cctx, http.MethodPost, base+path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := netutil.HTTPClientNoRedirect(90 * time.Second).Do(req)
		if err != nil {
			cancel()
			lastErr = err
		} else {
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			resp.Body.Close()
			cancel()
			lastStatus = resp.StatusCode
			var m map[string]any
			_ = json.Unmarshal(raw, &m)
			if resp.StatusCode == http.StatusOK && m != nil {
				return m, resp.StatusCode, nil
			}
			code, _ := m["code"].(string)
			msg, _ := m["error"].(string)
			if msg == "" {
				msg = strings.TrimSpace(string(raw))
			}
			lastErr = fmt.Errorf("hub HTTP %d %s: %s", resp.StatusCode, code, msg)
			if code != "funding_not_found" && code != "funding_not_included" && code != "rate_limited" && resp.StatusCode < 500 {
				return nil, resp.StatusCode, lastErr
			}
		}
		select {
		case <-ctx.Done():
			return nil, lastStatus, lastErr
		case <-time.After(5 * time.Second):
		}
	}
	return nil, lastStatus, lastErr
}

// insertPoolOrderMirror keeps a local row so the dashboard lists the order; progress and
// findings come from the coordinator (owner secret), money lives on the hub.
func (a *app) insertPoolOrderMirror(ctx context.Context, campaignID string, audit securityAuditRequest, txHash string, hubRes map[string]any, orderJSON []byte) {
	_ = hubRes
	if err := a.savePoolOrderMirror(ctx, campaignID, audit, txHash, 0, orderJSON); err != nil {
		log.Printf("orders pool order: local mirror %s: %v", logsafe.ID(campaignID), err)
	}
}

// savePoolOrderMirror inserts the local intent, or updates a still-pending row so an
// empty funding hash recorded before payment can pick up the submitted tx.
func (a *app) savePoolOrderMirror(ctx context.Context, campaignID string, audit securityAuditRequest, txHash string, nonce uint64, orderJSON []byte) error {
	if a.db == nil {
		return fmt.Errorf("pool order store unavailable")
	}
	cfg := map[string]any{
		"pool_claim_pending": true,
		"pool_claim_order":   string(orderJSON),
		"pool_distributed":   true,
		"orders_pool_mirror": true, // NOT orders_pool_escrow: that marks the hub-side campaign
		"auto_runner":        "1",
		"dig_package":        audit.DigPackage,
		"guard_pack":         audit.GuardPack,
		"budget_hmc":         audit.BudgetHMC,
		"funding_tx_hash":    txHash,
		"funding_nonce":      nonce,
	}
	if fp, ok := poolOrderFingerprintFromRequest(strings.TrimSpace(a.signer.Address()), campaignID, orderJSON); ok {
		cfg["pool_order_fp"] = poolOrderFingerprintMap(fp)
		cfg["wasm_check_hex"] = fp.Wasm
		cfg["dig_preset"] = fp.Preset
		cfg["order_label"] = fp.Label
		cfg["seed_byte_corpus"] = poolOrderSeedsList(fp.Seeds)
		cfg["order_kind"] = fp.Kind
		cfg["order_target"] = fp.Target
	}
	if existingFrom := strings.TrimSpace(toString(a.poolOrderConfig(ctx, campaignID)["funding_from"])); existingFrom != "" {
		cfg["funding_from"] = existingFrom
	}
	sum := map[string]any{
		"execution":            "pool",
		"pool_register_status": "claim_pending",
		"payment":              "paid on chain to the hub escrow",
	}
	if strings.TrimSpace(txHash) == "" {
		sum["payment"] = "payment pending for this campaign"
	}
	now := time.Now().Unix()
	res, err := a.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO fuzz_campaigns
		 (id, campaign_type, status, title, description, owner_ref, task_id, target_ref, budget_runs, budget_seconds, config_json, summary_json, report_token_hash, report_token_issued_at, created_at, started_at, completed_at)
		 VALUES (?, 'property', 'planned', ?, '', ?, '', '', ?, ?, ?, ?, '', 0, ?, ?, 0)`,
		campaignID, audit.Title, strings.TrimSpace(a.signer.Address()), audit.BudgetRuns, audit.BudgetSeconds,
		marshalMapJSON(cfg), marshalMapJSON(sum), now, now)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	var cfgRaw, sumRaw string
	if err := a.db.QueryRowContext(ctx, `SELECT COALESCE(config_json,'{}'), COALESCE(summary_json,'{}') FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&cfgRaw, &sumRaw); err != nil {
		return err
	}
	existing, existingSum := parseMapJSON(cfgRaw), parseMapJSON(sumRaw)
	if !truthy(existing["pool_claim_pending"]) {
		return fmt.Errorf("pool order %s is no longer pending", campaignID)
	}
	for k, v := range cfg {
		if k == "funding_tx_hash" && strings.TrimSpace(txHash) == "" {
			continue
		}
		if k == "funding_nonce" && nonce == 0 && strings.TrimSpace(toString(existing["funding_nonce"])) != "" && toString(existing["funding_nonce"]) != "0" {
			continue
		}
		existing[k] = v
	}
	if strings.TrimSpace(txHash) != "" {
		existingSum["payment"] = "paid on chain to the hub escrow"
	}
	_, err = a.db.ExecContext(ctx, `UPDATE fuzz_campaigns SET config_json=?, summary_json=? WHERE id=? AND status IN ('planned','running')`,
		marshalMapJSON(existing), marshalMapJSON(existingSum), campaignID)
	return err
}

func (a *app) recordPoolOrderFundingHash(ctx context.Context, campaignID, txHash string) error {
	if a.db == nil || strings.TrimSpace(txHash) == "" {
		return fmt.Errorf("pool order funding hash missing")
	}
	var cfgRaw, sumRaw string
	if err := a.db.QueryRowContext(ctx, `SELECT COALESCE(config_json,'{}'), COALESCE(summary_json,'{}') FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&cfgRaw, &sumRaw); err != nil {
		return err
	}
	cfg, sum := parseMapJSON(cfgRaw), parseMapJSON(sumRaw)
	cfg["funding_tx_hash"] = strings.TrimSpace(txHash)
	sum["payment"] = "paid on chain to the hub escrow"
	_, err := a.db.ExecContext(ctx, `UPDATE fuzz_campaigns SET config_json=?, summary_json=? WHERE id=?`,
		marshalMapJSON(cfg), marshalMapJSON(sum), campaignID)
	return err
}

// poolEscrowMirrorCampaign is a customer-side row for a hub-funded pool order: never register
// it on the pool from here, never drain settles (the hub owns the escrow).
func poolEscrowMirrorCampaign(cfg map[string]any) bool {
	return truthy(cfg["orders_pool_mirror"])
}

// customerHubRegisteredMirror is a customer Orders row whose pool campaign was
// registered by the hub. The customer node must not republish it.
func customerHubRegisteredMirror(cfg map[string]any) bool {
	return poolEscrowMirrorCampaign(cfg) || hubPoolCampaign(cfg)
}

// syncPoolOrderMirror pulls coordinator progress for a paid pool order at most every 30 s.
func (a *app) syncPoolOrderMirror(ctx context.Context, campaignID string, now int64) {
	a.poolSyncMu.Lock()
	if a.poolMirrorSyncAt == nil {
		a.poolMirrorSyncAt = map[string]int64{}
	}
	if now-a.poolMirrorSyncAt[campaignID] < 30 {
		a.poolSyncMu.Unlock()
		return
	}
	a.poolMirrorSyncAt[campaignID] = now
	a.poolSyncMu.Unlock()
	var cfgRaw string
	_ = a.db.QueryRowContext(ctx, `SELECT COALESCE(config_json,'{}') FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&cfgRaw)
	if cfg := parseMapJSON(cfgRaw); truthy(cfg["pool_claim_pending"]) {
		a.poolSyncMu.Lock()
		a.poolMirrorSyncAt[campaignID] = now + 600 // one resume at a time (claim retries take minutes)
		a.poolSyncMu.Unlock()
		go a.resumePoolOrderClaim(campaignID, cfg)
		return
	}
	go func() {
		cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := a.syncPoolCampaignProgressFromCoordinator(cctx, campaignID); err != nil {
			log.Printf("orders pool order: progress %s: %v", logsafe.ID(campaignID), err)
		}
	}()
}

// resumePoolOrderClaim finishes a paid pool order whose claim did not complete in the request
// (payment not yet in a block, hub unreachable, node restarted).
func (a *app) resumePoolOrderClaim(campaignID string, cfg map[string]any) {
	defer func() {
		a.poolSyncMu.Lock()
		a.poolMirrorSyncAt[campaignID] = time.Now().Unix() // next try after the normal 30 s
		a.poolSyncMu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	base := strings.TrimRight(strings.TrimSpace(a.canonicalChainBaseURL()), "/")
	txHash := strings.TrimSpace(toString(cfg["funding_tx_hash"]))
	orderJSON := []byte(toString(cfg["pool_claim_order"]))
	if base == "" || len(orderJSON) == 0 {
		return
	}
	hub, err := a.fetchHubPoolEscrowInfo(ctx, base)
	if err != nil {
		return
	}
	if txHash == "" {
		from := a.poolOrderConcreteFrom(ctx, campaignID)
		hash, found, lookErr := a.lookupPoolOrderFundingToHub(ctx, base, from, asUint64(cfg["funding_nonce"]), hub.MemoPrefix+campaignID, hub, a.canonicalLongAddressesActive(ctx, base))
		if lookErr != nil || !found {
			return
		}
		txHash = hash
		_ = a.recordPoolOrderFundingHash(ctx, campaignID, txHash)
	}
	res, _, err := a.claimHubPoolEscrow(ctx, base, hub.Path, campaignID, txHash, orderJSON)
	if err != nil {
		if poolClaimTerminal(err) {
			a.markPoolOrderClaimFailed(ctx, campaignID, err)
		} else {
			log.Printf("orders pool order: claim %s still pending: %s", logsafe.ID(campaignID), logsafe.Err(err))
		}
		return
	}
	a.finishPoolOrderClaim(ctx, campaignID, res)
	log.Printf("orders pool order: %s claimed on the hub (resumed)", logsafe.ID(campaignID))
}

// poolClaimTerminal: the hub refused the order for good (its sweep / failure path refunds the
// funding). Transient answers (not yet included, rate limit, 5xx, network) are retried.
func poolClaimTerminal(err error) bool {
	if err == nil {
		return false
	}
	m := err.Error()
	for _, c := range []string{"funding_refunded", "funding_used", "funding_wrong_", "funding_too_small", "invalid_order",
		"invalid_campaign_id", "bad_signature", "invalid_request"} {
		if strings.Contains(m, c) {
			return true
		}
	}
	return false
}

func (a *app) finishPoolOrderClaim(ctx context.Context, campaignID string, res map[string]any) {
	if secret, _ := res["orders_owner_secret"].(string); strings.TrimSpace(secret) != "" {
		_ = poolsync.PersistOrdersOwnerSecret(campaignID, secret)
	}
	var cfgRaw, sumRaw string
	if err := a.db.QueryRowContext(ctx, `SELECT COALESCE(config_json,'{}'), COALESCE(summary_json,'{}') FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&cfgRaw, &sumRaw); err != nil {
		return
	}
	cfg, sum := parseMapJSON(cfgRaw), parseMapJSON(sumRaw)
	delete(cfg, "pool_claim_pending")
	// Keep pool_claim_order and pool_order_fp so a later retry with the same
	// campaign_id can compare the full request fingerprint.
	sum["pool_register_status"] = "ok"
	reportHash := ""
	if tok, ok := res["customer_report_token"].(string); ok {
		tok = strings.TrimSpace(tok)
		if tok != "" {
			reportHash = reportTokenHash(tok)
			a.persistHubPoolReportToken(campaignID, tok)
			if len(tok) > 6 {
				sum["hub_report_token_hint"] = tok[:6] + "…" // never the full token at rest
			}
		}
	}
	if reportHash != "" {
		_, _ = a.db.ExecContext(ctx, `UPDATE fuzz_campaigns SET status='running', config_json=?, summary_json=?, report_token_hash=?, report_token_issued_at=? WHERE id=? AND status IN ('planned','running')`,
			marshalMapJSON(cfg), marshalMapJSON(sum), reportHash, time.Now().Unix(), campaignID)
		return
	}
	_, _ = a.db.ExecContext(ctx, `UPDATE fuzz_campaigns SET status='running', config_json=?, summary_json=? WHERE id=? AND status IN ('planned','running')`,
		marshalMapJSON(cfg), marshalMapJSON(sum), campaignID)
}

func (a *app) markPoolOrderClaimFailed(ctx context.Context, campaignID string, cause error) {
	var cfgRaw, sumRaw string
	if err := a.db.QueryRowContext(ctx, `SELECT COALESCE(config_json,'{}'), COALESCE(summary_json,'{}') FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&cfgRaw, &sumRaw); err != nil {
		return
	}
	cfg, sum := parseMapJSON(cfgRaw), parseMapJSON(sumRaw)
	delete(cfg, "pool_claim_pending")
	sum["pool_register_status"] = "refused"
	sum["pool_register_error"] = logsafe.Err(cause)
	sum["payment"] = "the hub did not create this order; it refunds the payment on chain"
	_, _ = a.db.ExecContext(ctx, `UPDATE fuzz_campaigns SET status='cancelled', completed_at=?, config_json=?, summary_json=? WHERE id=?`,
		time.Now().Unix(), marshalMapJSON(cfg), marshalMapJSON(sum), campaignID)
	log.Printf("orders pool order: %s refused by the hub: %s", logsafe.ID(campaignID), logsafe.Err(cause))
}

// holdPoolMirrorSync defers the next mirror sync/claim resume of campaignID by d (0 = normal
// 30 s cadence from now).
func (a *app) holdPoolMirrorSync(campaignID string, d time.Duration) {
	a.poolSyncMu.Lock()
	defer a.poolSyncMu.Unlock()
	if a.poolMirrorSyncAt == nil {
		a.poolMirrorSyncAt = map[string]int64{}
	}
	a.poolMirrorSyncAt[campaignID] = time.Now().Add(d).Unix()
}

func poolOrderClientCampaignID(raw string) (string, error) {
	id := strings.TrimSpace(strings.ToLower(raw))
	if id == "" {
		return "", nil
	}
	if cleanFuzzID(id, "campaign") != id || len(id) > 96 {
		return "", fmt.Errorf("campaign_id must be lowercase [a-z0-9-]")
	}
	return id, nil
}

// replayExistingPoolOrder resumes or returns a client-stable pool order so a
// retry with the same campaign_id does not mint campaign-pool-* and pay again.
func (a *app) replayExistingPoolOrder(w http.ResponseWriter, ctx context.Context, base, owner, campaignID string, orderJSON []byte) bool {
	if a == nil || a.db == nil || campaignID == "" {
		return false
	}
	var status, ownerRef, title, targetRef, campaignType, cfgRaw, sumRaw string
	var budgetRuns, budgetSeconds int
	err := a.db.QueryRowContext(ctx, `SELECT status, COALESCE(owner_ref,''), COALESCE(title,''), COALESCE(target_ref,''), COALESCE(campaign_type,''), COALESCE(budget_runs,0), COALESCE(budget_seconds,0), COALESCE(config_json,'{}'), COALESCE(summary_json,'{}') FROM fuzz_campaigns WHERE id=?`, campaignID).
		Scan(&status, &ownerRef, &title, &targetRef, &campaignType, &budgetRuns, &budgetSeconds, &cfgRaw, &sumRaw)
	if err != nil {
		return false
	}
	if strings.TrimSpace(ownerRef) != "" && strings.TrimSpace(ownerRef) != strings.TrimSpace(owner) {
		writeAPIError(w, http.StatusConflict, "campaign_id_taken", "campaign_id is already bound to another owner", map[string]any{"campaign_id": campaignID})
		return true
	}
	cfg := parseMapJSON(cfgRaw)
	if !poolOrderReplayFingerprintMatch(owner, campaignID, campaignType, title, targetRef, budgetRuns, budgetSeconds, cfg, orderJSON) {
		writeAPIError(w, http.StatusConflict, "idempotency_conflict",
			"campaign_id is already bound to a different pool order",
			map[string]any{"campaign_id": campaignID})
		return true
	}
	if truthy(cfg["pool_claim_pending"]) {
		stored := []byte(toString(cfg["pool_claim_order"]))
		if len(stored) == 0 {
			stored = orderJSON
		}
		txHash := strings.TrimSpace(toString(cfg["funding_tx_hash"]))
		if txHash == "" {
			from := a.poolOrderConcreteFrom(ctx, campaignID)
			var order ordersPoolOrder
			_ = json.Unmarshal(stored, &order)
			built, berr := ciBuildAuditRequest(order.ciDigRequest, ciPolicy{AllowDeep: true, AllowPool: true})
			if berr != nil {
				writeAPIError(w, http.StatusConflict, "pool_order_in_flight", "stored pool order cannot be resumed", map[string]any{"campaign_id": campaignID})
				return true
			}
			paid, payErr := a.payOrRecoverPoolOrder(ctx, base, campaignID, from, stored, built)
			if payErr != nil {
				writeAPIError(w, http.StatusBadGateway, "payment_submit_failed", payErr.Error(), map[string]any{"campaign_id": campaignID})
				return true
			}
			txHash = paid
		}
		a.finishPaidPoolOrder(w, ctx, base, campaignID, txHash, stored)
		return true
	}
	sum := parseMapJSON(sumRaw)
	txHash := strings.TrimSpace(toString(cfg["funding_tx_hash"]))
	out := map[string]any{
		"ok":              true,
		"idempotent":      true,
		"campaign_id":     campaignID,
		"funding_tx_hash": txHash,
		"status":          status,
		"execution":       "pool",
		"payment":         toString(sum["payment"]),
		"report_url":      strings.TrimRight(base, "/") + "/api/fuzz/campaigns/" + campaignID + "/report.html",
		"gate_url":        strings.TrimRight(base, "/") + "/api/fuzz/campaigns/" + campaignID + "/gate?max_critical=0&max_high=0",
		"pulse_url":       strings.TrimRight(base, "/") + "/api/fuzz/campaigns/" + campaignID + "/pulse",
	}
	if tok := a.loadHubPoolReportToken(campaignID); tok != "" {
		out["customer_report_token"] = tok
	}
	writeJSON(w, out)
	return true
}

// poolOrderFingerprint is the order-defining identity of a paid pool Dig.
// Retries with the same campaign_id must match this, or the node refuses.
type poolOrderFingerprint struct {
	Payer         string
	CampaignID    string
	Kind          string
	Package       string
	GuardPack     string
	Preset        string
	Title         string
	Label         string
	Wasm          string
	Target        string
	BudgetHMC     string
	BudgetRuns    int
	BudgetSeconds int
	Seeds         string
	complete      bool
	hasWasm       bool
	hasPreset     bool
	hasLabel      bool
	hasSeeds      bool
	hasPackage    bool
	hasGuard      bool
	hasBudgetHMC  bool
}

func poolOrderBudgetKey(hmc float64) string {
	return fmt.Sprintf("%.8f", hmc)
}

func poolOrderSeedsKey(seeds []string) string {
	if len(seeds) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(seeds)
	return string(b)
}

func poolOrderSeedsList(key string) []string {
	if strings.TrimSpace(key) == "" || key == "[]" || key == "null" {
		return []string{}
	}
	var out []string
	if err := json.Unmarshal([]byte(key), &out); err != nil || out == nil {
		return []string{}
	}
	return out
}

func poolOrderNormalizeSeedsValue(v any) (string, bool) {
	if v == nil {
		return "[]", true
	}
	switch x := v.(type) {
	case []string:
		return poolOrderSeedsKey(x), true
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			out = append(out, strings.TrimSpace(toString(item)))
		}
		return poolOrderSeedsKey(out), true
	case string:
		s := strings.TrimSpace(x)
		if s == "" || s == "null" {
			return "[]", true
		}
		var parsed []string
		if err := json.Unmarshal([]byte(s), &parsed); err == nil {
			return poolOrderSeedsKey(parsed), true
		}
		return "", false
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return "", false
		}
		if string(raw) == "null" {
			return "[]", true
		}
		var parsed []string
		if err := json.Unmarshal(raw, &parsed); err != nil {
			return "", false
		}
		return poolOrderSeedsKey(parsed), true
	}
}

func poolOrderKindForCampaign(campaignType string) string {
	kind := strings.TrimSpace(strings.ToLower(campaignType))
	if kind == "" {
		return "property"
	}
	return kind
}

func poolOrderFingerprintMap(fp poolOrderFingerprint) map[string]any {
	return map[string]any{
		"payer":          fp.Payer,
		"campaign_id":    fp.CampaignID,
		"kind":           fp.Kind,
		"package":        fp.Package,
		"guard_pack":     fp.GuardPack,
		"preset":         fp.Preset,
		"title":          fp.Title,
		"label":          fp.Label,
		"wasm":           fp.Wasm,
		"target":         fp.Target,
		"budget_hmc":     fp.BudgetHMC,
		"budget_runs":    fp.BudgetRuns,
		"budget_seconds": fp.BudgetSeconds,
		"seeds":          fp.Seeds,
	}
}

func poolOrderFingerprintFromMap(raw any) (poolOrderFingerprint, bool) {
	m, ok := raw.(map[string]any)
	if !ok || m == nil {
		return poolOrderFingerprint{}, false
	}
	seeds, _ := poolOrderNormalizeSeedsValue(m["seeds"])
	fp := poolOrderFingerprint{
		Payer:         strings.TrimSpace(toString(m["payer"])),
		CampaignID:    strings.TrimSpace(toString(m["campaign_id"])),
		Kind:          poolOrderKindForCampaign(toString(m["kind"])),
		Package:       strings.TrimSpace(strings.ToLower(toString(m["package"]))),
		GuardPack:     strings.TrimSpace(toString(m["guard_pack"])),
		Preset:        strings.TrimSpace(toString(m["preset"])),
		Title:         strings.TrimSpace(toString(m["title"])),
		Label:         strings.TrimSpace(toString(m["label"])),
		Wasm:          strings.TrimSpace(strings.ToLower(toString(m["wasm"]))),
		Target:        strings.TrimSpace(toString(m["target"])),
		BudgetHMC:     strings.TrimSpace(toString(m["budget_hmc"])),
		BudgetRuns:    intFromAny(m["budget_runs"]),
		BudgetSeconds: intFromAny(m["budget_seconds"]),
		Seeds:         seeds,
		complete:      true,
		hasWasm:       true,
		hasPreset:     true,
		hasLabel:      true,
		hasSeeds:      true,
		hasPackage:    true,
		hasGuard:      true,
		hasBudgetHMC:  true,
	}
	if rawHMC := m["budget_hmc"]; rawHMC != nil && strings.TrimSpace(toString(rawHMC)) != "" {
		if s, ok := rawHMC.(string); ok && strings.Contains(s, ".") {
			fp.BudgetHMC = strings.TrimSpace(s)
		} else {
			fp.BudgetHMC = poolOrderBudgetKey(asFloat64(rawHMC))
		}
	}
	return fp, fp.CampaignID != "" || fp.Title != "" || fp.Package != ""
}

func poolOrderFingerprintFromRequest(owner, campaignID string, orderJSON []byte) (poolOrderFingerprint, bool) {
	var order ordersPoolOrder
	if err := json.Unmarshal(orderJSON, &order); err != nil {
		return poolOrderFingerprint{}, false
	}
	audit, err := ciBuildAuditRequest(order.ciDigRequest, ciPolicy{AllowDeep: true, AllowPool: true})
	if err != nil {
		return poolOrderFingerprint{}, false
	}
	id := strings.TrimSpace(campaignID)
	if id == "" {
		id = strings.TrimSpace(strings.ToLower(order.CampaignID))
	}
	label := strings.TrimSpace(order.Label)
	return poolOrderFingerprint{
		Payer:         strings.TrimSpace(owner),
		CampaignID:    id,
		Kind:          "property", // pool-order always creates a property Dig campaign
		Package:       strings.TrimSpace(strings.ToLower(audit.DigPackage)),
		GuardPack:     strings.TrimSpace(audit.GuardPack),
		Preset:        strings.TrimSpace(audit.DigPreset),
		Title:         strings.TrimSpace(audit.Title),
		Label:         label,
		Wasm:          strings.TrimSpace(strings.ToLower(audit.WasmCheckHex)),
		Target:        "",
		BudgetHMC:     poolOrderBudgetKey(audit.BudgetHMC),
		BudgetRuns:    audit.BudgetRuns,
		BudgetSeconds: audit.BudgetSeconds,
		Seeds:         poolOrderSeedsKey(order.SeedByteCorpus),
		complete:      true,
		hasWasm:       true,
		hasPreset:     true,
		hasLabel:      true,
		hasSeeds:      true,
		hasPackage:    true,
		hasGuard:      true,
		hasBudgetHMC:  true,
	}, true
}

func poolOrderFingerprintFromStored(owner, campaignID, campaignType, title, targetRef string, budgetRuns, budgetSeconds int, cfg map[string]any) poolOrderFingerprint {
	if cfg != nil {
		if fp, ok := poolOrderFingerprintFromMap(cfg["pool_order_fp"]); ok {
			if fp.Kind == "" {
				fp.Kind = poolOrderKindForCampaign(campaignType)
			}
			if strings.TrimSpace(fp.Target) == "" {
				fp.Target = strings.TrimSpace(targetRef)
			}
			if fp.Payer == "" {
				fp.Payer = strings.TrimSpace(owner)
			}
			if fp.CampaignID == "" {
				fp.CampaignID = strings.TrimSpace(campaignID)
			}
			fp.complete = true
			return fp
		}
		if raw := strings.TrimSpace(toString(cfg["pool_claim_order"])); raw != "" {
			if fp, ok := poolOrderFingerprintFromRequest(owner, campaignID, []byte(raw)); ok {
				fp.Kind = poolOrderKindForCampaign(campaignType)
				fp.Target = strings.TrimSpace(targetRef)
				return fp
			}
		}
	}
	stored := poolOrderFingerprint{
		Payer:      strings.TrimSpace(owner),
		CampaignID: strings.TrimSpace(campaignID),
		Kind:       poolOrderKindForCampaign(campaignType),
		Title:      strings.TrimSpace(title),
		Target:     strings.TrimSpace(targetRef),
	}
	if cfg == nil {
		poolOrderApplyLegacyCreationDefaults(&stored)
		return stored
	}
	if v, ok := cfg["order_kind"]; ok && strings.TrimSpace(toString(v)) != "" {
		stored.Kind = poolOrderKindForCampaign(toString(v))
	}
	if v, ok := cfg["order_target"]; ok {
		stored.Target = strings.TrimSpace(toString(v))
	} else if stored.Target == "" {
		stored.Target = strings.TrimSpace(targetRef)
	}
	if v, ok := cfg["dig_package"]; ok && strings.TrimSpace(toString(v)) != "" {
		stored.Package = strings.TrimSpace(strings.ToLower(toString(v)))
		stored.hasPackage = true
	}
	if v, ok := cfg["guard_pack"]; ok && strings.TrimSpace(toString(v)) != "" {
		stored.GuardPack = strings.TrimSpace(toString(v))
		stored.hasGuard = true
	}
	if v, ok := cfg["wasm_check_hex"]; ok && strings.TrimSpace(toString(v)) != "" {
		stored.Wasm = strings.TrimSpace(strings.ToLower(toString(v)))
		stored.hasWasm = true
	}
	if v, ok := cfg["dig_preset"]; ok && strings.TrimSpace(toString(v)) != "" {
		stored.Preset = strings.TrimSpace(toString(v))
		stored.hasPreset = true
	}
	if v, ok := cfg["order_label"]; ok {
		stored.Label = strings.TrimSpace(toString(v))
		stored.hasLabel = true
	} else if v, ok := cfg["label"]; ok {
		stored.Label = strings.TrimSpace(toString(v))
		stored.hasLabel = true
	}
	if v, ok := cfg["seed_byte_corpus"]; ok {
		if seeds, ok := poolOrderNormalizeSeedsValue(v); ok {
			stored.Seeds = seeds
			stored.hasSeeds = true
		}
	}
	if hmc, ok := cfg["budget_hmc"]; ok && strings.TrimSpace(toString(hmc)) != "" {
		stored.BudgetHMC = poolOrderBudgetKey(asFloat64(hmc))
		stored.hasBudgetHMC = true
		// Pool-order creation writes the normalized package budgets with budget_hmc.
		// Runtime campaign budgets on legacy rows are not the original client order.
		stored.BudgetRuns = budgetRuns
		stored.BudgetSeconds = budgetSeconds
	}
	poolOrderApplyLegacyCreationDefaults(&stored)
	return stored
}

// poolOrderApplyLegacyCreationDefaults fills absent wasm/preset/label/seeds on a
// row that never stored pool_order_fp. Missing values become the documented
// creation default for that kind/package. If a default cannot be determined,
// the corresponding has* flag stays false so replay fails closed.
func poolOrderApplyLegacyCreationDefaults(stored *poolOrderFingerprint) {
	if stored == nil || stored.complete {
		return
	}
	if !stored.hasPackage {
		if stored.Kind == "" || stored.Kind == "property" {
			stored.Package = "scan"
			stored.hasPackage = true
		}
	}
	if !stored.hasPreset {
		stored.Preset = ""
		stored.hasPreset = true
	}
	if !stored.hasLabel {
		stored.Label = ""
		stored.hasLabel = true
	}
	if !stored.hasSeeds {
		stored.Seeds = "[]"
		stored.hasSeeds = true
	}
	if !stored.hasGuard {
		stored.GuardPack = ""
		stored.hasGuard = true
	}
	if !stored.hasWasm {
		if wasm, ok := poolOrderDefaultCreationWasm(stored.Package, stored.Preset, stored.GuardPack); ok {
			stored.Wasm = wasm
			stored.hasWasm = true
		}
	}
}

// poolOrderDefaultCreationWasm is the shipped guard a Dig uses when the client
// omitted wasm_check_hex: scan_smoke / overflow_smoke for Scan, or the stored
// preset/pack when those are known. Audit and Deep have no single default wasm.
func poolOrderDefaultCreationWasm(pkg, preset, guard string) (string, bool) {
	preset = strings.TrimSpace(preset)
	guard = strings.TrimSpace(guard)
	pkg = strings.TrimSpace(strings.ToLower(pkg))
	if preset == "" && guard == "" {
		if pkg != "scan" {
			return "", false
		}
		preset = "scan_smoke"
	}
	_, wasm, _, err := fuzzingcli.ResolveDigGuardWasm(fuzzingcli.DiscoverRepoRoot(), preset, guard)
	if err != nil {
		return "", false
	}
	wasm = strings.TrimSpace(strings.ToLower(wasm))
	if wasm == "" {
		return "", false
	}
	return wasm, true
}

func poolOrderFingerprintsMatch(stored, incoming poolOrderFingerprint) bool {
	if stored.Payer != "" && incoming.Payer != "" && stored.Payer != incoming.Payer {
		return false
	}
	if stored.CampaignID != "" && incoming.CampaignID != "" && stored.CampaignID != incoming.CampaignID {
		return false
	}
	if stored.Kind != "" && incoming.Kind != "" && stored.Kind != incoming.Kind {
		return false
	}
	if stored.Title != "" && stored.Title != incoming.Title {
		return false
	}
	if stored.Target != incoming.Target {
		return false
	}
	if stored.complete {
		return stored.Package == incoming.Package &&
			stored.GuardPack == incoming.GuardPack &&
			stored.Preset == incoming.Preset &&
			stored.Label == incoming.Label &&
			stored.Wasm == incoming.Wasm &&
			stored.BudgetHMC == incoming.BudgetHMC &&
			stored.BudgetRuns == incoming.BudgetRuns &&
			stored.BudgetSeconds == incoming.BudgetSeconds &&
			stored.Seeds == incoming.Seeds
	}
	if stored.hasPackage && stored.Package != incoming.Package {
		return false
	}
	if stored.hasGuard && stored.GuardPack != incoming.GuardPack {
		return false
	}
	if stored.hasPreset && stored.Preset != incoming.Preset {
		return false
	}
	if stored.hasLabel && stored.Label != incoming.Label {
		return false
	}
	if stored.hasWasm && stored.Wasm != incoming.Wasm {
		return false
	}
	if stored.hasSeeds && stored.Seeds != incoming.Seeds {
		return false
	}
	if stored.hasBudgetHMC && stored.BudgetHMC != incoming.BudgetHMC {
		return false
	}
	if stored.hasBudgetHMC && stored.BudgetRuns > 0 && incoming.BudgetRuns > 0 && stored.BudgetRuns != incoming.BudgetRuns {
		return false
	}
	if stored.hasBudgetHMC && stored.BudgetSeconds > 0 && incoming.BudgetSeconds > 0 && stored.BudgetSeconds != incoming.BudgetSeconds {
		return false
	}
	return true
}

func poolOrderReplayFingerprintMatch(owner, campaignID, campaignType, title, targetRef string, budgetRuns, budgetSeconds int, cfg map[string]any, orderJSON []byte) bool {
	incoming, ok := poolOrderFingerprintFromRequest(owner, campaignID, orderJSON)
	if !ok {
		return false
	}
	stored := poolOrderFingerprintFromStored(owner, campaignID, campaignType, title, targetRef, budgetRuns, budgetSeconds, cfg)
	if !stored.complete && !stored.hasWasm {
		// Original wasm could not be recovered from the row or from a documented default.
		return false
	}
	return poolOrderFingerprintsMatch(stored, incoming)
}
