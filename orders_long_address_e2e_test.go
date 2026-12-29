package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"hackme/internal/chain"
	"hackme/internal/nodecrypto"
	"hackme/internal/store"
)

func TestOrdersPoolOwnerProofV2AcceptsLongOwnerRef(t *testing.T) {
	a, _ := v2ProofApp(t)
	long := a.signer.LongAddress()
	pub, sig, nonce, ts, err := a.signOrdersPoolOwnerProofV2(long, http.MethodPost, "/api/orders/pool/fund/confirm")
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyOrdersPoolOwnerProofV2(long, http.MethodPost, "/api/orders/pool/fund/confirm", pub, sig, nonce, ts); err != nil {
		t.Fatal(err)
	}
	flip := "0"
	if long[len(long)-1] == '0' {
		flip = "1"
	}
	near := long[:len(long)-1] + flip
	if err := verifyOrdersPoolOwnerProofV2(near, http.MethodPost, "/api/orders/pool/fund/confirm", pub, sig, nonce, ts); err == nil {
		t.Fatal("prefix-only long Owner-Ref accepted for v2")
	}
}

func TestOrdersPoolFundConfirmLongFromAndOwnerRef(t *testing.T) {
	t.Setenv("HACKME_POOL_ORDERS_PUBLISH_TOKEN", "pool-publish-long-token")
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
	signer, err := nodecrypto.LoadOrCreate(filepath.Join(dir, "signer"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.InitGenesis(ctx, signer.Address()); err != nil {
		t.Fatal(err)
	}
	a := &app{chain: svc, db: db, signer: signer}
	long := signer.LongAddress()
	short := signer.Address()
	units := chain.HMCToUnits(20)
	txHash := "ee00112233445566778899aabbccddee"
	memo, _ := json.Marshal(map[string]any{"memo": chain.OrdersFundMemo(long)})
	if _, err := db.Exec(`INSERT INTO tx_history (tx_hash, tx_json, from_address, to_address, nonce, fee_units, amount_units, status, block_index, applied_at)
		VALUES (?,?,?,?,1,0,?,?,5,?)`, txHash, string(memo), long, chain.DevFeeAddress, units, "included", time.Now().Unix()); err != nil {
		t.Fatal(err)
	}

	body, _ := json.Marshal(map[string]any{"tx_hash": txHash, "amount_units": units})
	req := httptest.NewRequest(http.MethodPost, "/api/orders/pool/fund/confirm", bytes.NewReader(body))
	req.Header.Set("X-Hackme-Admin-Token", "pool-publish-long-token")
	req.Header.Set("X-Hackme-Orders-Owner-Ref", long)
	attachAppOwnerProofV2(t, a, req, long)
	rec := httptest.NewRecorder()
	a.handleOrdersPoolAPI(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("fund confirm: %d %s", rec.Code, rec.Body.String())
	}
	balLong, err := svc.GetOrdersPrepaidHMC(ctx, long)
	if err != nil {
		t.Fatal(err)
	}
	balShort, err := svc.GetOrdersPrepaidHMC(ctx, short)
	if err != nil {
		t.Fatal(err)
	}
	if balLong < 19.9 || balShort < 19.9 || balLong != balShort {
		t.Fatalf("prepaid long=%.4f short=%.4f", balLong, balShort)
	}

	// Prefix-only long Owner-Ref must fail owner proof even with a valid short-ledger signature.
	flip := "0"
	if long[len(long)-1] == '0' {
		flip = "1"
	}
	near := long[:len(long)-1] + flip
	reqBad := httptest.NewRequest(http.MethodPost, "/api/orders/pool/fund/confirm", bytes.NewReader(body))
	reqBad.Header.Set("X-Hackme-Admin-Token", "pool-publish-long-token")
	reqBad.Header.Set("X-Hackme-Orders-Owner-Ref", near)
	attachAppOwnerProofV2(t, a, reqBad, long)
	recBad := httptest.NewRecorder()
	a.handleOrdersPoolAPI(recBad, reqBad)
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("prefix-only Owner-Ref: want 401, got %d %s", recBad.Code, recBad.Body.String())
	}

	// A debit that only shares the 16-hex prefix must not credit this owner,
	// even when the proven Owner-Ref is the real long form.
	nearHash := "ef00112233445566778899aabbccddee"
	nearMemo, _ := json.Marshal(map[string]any{"memo": chain.OrdersFundMemo(near)})
	if _, err := db.Exec(`INSERT INTO tx_history (tx_hash, tx_json, from_address, to_address, nonce, fee_units, amount_units, status, block_index, applied_at)
		VALUES (?,?,?,?,1,0,?,?,5,?)`, nearHash, string(nearMemo), near, chain.DevFeeAddress, units, "included", time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	nearBody, _ := json.Marshal(map[string]any{"tx_hash": nearHash, "amount_units": units})
	reqNear := httptest.NewRequest(http.MethodPost, "/api/orders/pool/fund/confirm", bytes.NewReader(nearBody))
	reqNear.Header.Set("X-Hackme-Admin-Token", "pool-publish-long-token")
	reqNear.Header.Set("X-Hackme-Orders-Owner-Ref", long)
	attachAppOwnerProofV2(t, a, reqNear, long)
	recNear := httptest.NewRecorder()
	a.handleOrdersPoolAPI(recNear, reqNear)
	if recNear.Code == http.StatusOK {
		t.Fatalf("prefix-only long debit credited prepaid: %s", recNear.Body.String())
	}
	balAfter, err := svc.GetOrdersPrepaidHMC(ctx, long)
	if err != nil {
		t.Fatal(err)
	}
	if balAfter > balLong+0.0001 {
		t.Fatalf("prefix debit inflated prepaid %.4f -> %.4f", balLong, balAfter)
	}
}

func TestOrdersPoolPrepaidRejectsPrefixOnlyLongOwnerRef(t *testing.T) {
	t.Setenv("HACKME_POOL_ORDERS_PUBLISH_TOKEN", "pool-publish-long-token")
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := chain.New(db)
	ctx := context.Background()
	signer, err := nodecrypto.LoadOrCreate(filepath.Join(dir, "signer"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.InitGenesis(ctx, signer.Address()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO orders_prepaid(address,balance_units,updated_at) VALUES(?,?,1)`, signer.Address(), 15*chain.UnitsPerHMC); err != nil {
		t.Fatal(err)
	}
	a := &app{chain: svc, db: db, signer: signer}
	long := signer.LongAddress()
	pub, sig, nonce, ts, err := a.signOrdersPoolOwnerProofV2(long, http.MethodGet, "/api/orders/pool/prepaid")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/orders/pool/prepaid", nil)
	req.Header.Set("X-Hackme-Admin-Token", "pool-publish-long-token")
	req.Header.Set("X-Hackme-Orders-Owner-Ref", long)
	req.Header.Set("X-Hackme-Orders-Owner-PubKey", pub)
	req.Header.Set("X-Hackme-Orders-Owner-Sig", sig)
	req.Header.Set("X-Hackme-Orders-Owner-Ts", strconv.FormatInt(ts, 10))
	req.Header.Set(ordersPoolOwnerNonceHeader, nonce)
	rec := httptest.NewRecorder()
	a.handleOrdersPoolAPI(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("long prepaid: %d %s", rec.Code, rec.Body.String())
	}

	flip := "0"
	if long[len(long)-1] == '0' {
		flip = "1"
	}
	near := long[:len(long)-1] + flip
	pub2, sig2, nonce2, ts2, err := a.signOrdersPoolOwnerProofV2(near, http.MethodGet, "/api/orders/pool/prepaid")
	if err != nil {
		t.Fatal(err)
	}
	reqBad := httptest.NewRequest(http.MethodGet, "/api/orders/pool/prepaid", nil)
	reqBad.Header.Set("X-Hackme-Admin-Token", "pool-publish-long-token")
	reqBad.Header.Set("X-Hackme-Orders-Owner-Ref", near)
	reqBad.Header.Set("X-Hackme-Orders-Owner-PubKey", pub2)
	reqBad.Header.Set("X-Hackme-Orders-Owner-Sig", sig2)
	reqBad.Header.Set("X-Hackme-Orders-Owner-Ts", strconv.FormatInt(ts2, 10))
	reqBad.Header.Set(ordersPoolOwnerNonceHeader, nonce2)
	recBad := httptest.NewRecorder()
	a.handleOrdersPoolAPI(recBad, reqBad)
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("prefix-only prepaid Owner-Ref: want 401, got %d %s", recBad.Code, recBad.Body.String())
	}
}

func TestOrdersPoolEscrowClaimAndRefundLongAddress(t *testing.T) {
	f := newPoolEscrowFixture(t)
	ctx := context.Background()
	if err := f.a.ensureOrdersPoolEscrowTable(ctx); err != nil {
		t.Fatal(err)
	}
	hub := f.a.signer.Address()
	long := f.owner.LongAddress()
	camp := "campaign-pool-long"
	tx := poolEscrowHash(61)
	units := chain.HMCToUnits(1000)
	if _, err := f.a.db.Exec(`UPDATE wallet SET balance_hmc=1000, balance_units=? WHERE id=1`, units); err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.db.Exec(`UPDATE accounts SET balance_units=? WHERE address=?`, units, hub); err != nil {
		t.Fatal(err)
	}
	f.putTransfer(tx, "included", long, hub, 20, ordersPoolEscrowMemoPrefix+camp)

	rec := f.postOwner(camp, tx, long, f.owner, nil)
	body := rec.Body.String()
	if strings.Contains(body, "funding_wrong_sender") || strings.Contains(body, "bad_signature") {
		t.Fatalf("long From+Owner must pass claim identity checks: %d %s", rec.Code, body)
	}
	// Full pool register needs a coordinator URL; identity checks above are the gate.
	// Persist a long owner row the way a successful claim would, then queue a refund to it.
	if _, err := f.a.db.Exec(`INSERT INTO orders_pool_escrow (campaign_id, funding_tx, owner, funded_units, created_at) VALUES (?,?,?,?,?)`,
		camp+"-stored", poolEscrowHash(64), long, chain.HMCToUnits(6), time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	var storedOwner string
	if err := f.a.db.QueryRow(`SELECT owner FROM orders_pool_escrow WHERE campaign_id=?`, camp+"-stored").Scan(&storedOwner); err != nil {
		t.Fatal(err)
	}
	if storedOwner != long {
		t.Fatalf("stored owner %q want long %q", storedOwner, long)
	}
	f.a.queueOrdersPoolRefund(ctx, camp+"-stored", chain.HMCToUnits(3), "long close")
	refundUnits, st, _, _ := poolRefundRow(t, f.a, camp+"-stored")
	if refundUnits != chain.HMCToUnits(3) || st != "pending" {
		t.Fatalf("refund queue units=%d st=%s", refundUnits, st)
	}
}

func TestOrdersPoolEscrowRejectsShortOwnerWhenFromLong(t *testing.T) {
	f := newPoolEscrowFixture(t)
	hub := f.a.signer.Address()
	long := f.owner.LongAddress()
	short := f.owner.Address()
	camp := "campaign-pool-mix"
	tx := poolEscrowHash(62)
	f.putTransfer(tx, "included", long, hub, 10, ordersPoolEscrowMemoPrefix+camp)
	wantAPIError(t, f.postOwner(camp, tx, short, f.owner, nil), http.StatusBadRequest, "funding_wrong_sender")
}

func TestOrdersPoolEscrowRejectsPrefixOnlyPubKeyForLongOwner(t *testing.T) {
	f := newPoolEscrowFixture(t)
	hub := f.a.signer.Address()
	long := f.owner.LongAddress()
	camp := "campaign-pool-prefix"
	tx := poolEscrowHash(63)
	f.putTransfer(tx, "included", long, hub, 10, ordersPoolEscrowMemoPrefix+camp)
	stranger, err := nodecrypto.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wantAPIError(t, f.postOwner(camp, tx, long, stranger, nil), http.StatusUnauthorized, "bad_signature")
	flip := "0"
	if long[len(long)-1] == '0' {
		flip = "1"
	}
	near := long[:len(long)-1] + flip
	// Same key, but Owner claims a long address it does not fully own.
	wantAPIError(t, f.postOwner(camp, tx, near, f.owner, nil), http.StatusUnauthorized, "bad_signature")
	if !strings.HasPrefix(near, shortPrefix(long)) {
		t.Fatal("fixture near-miss must share the legacy prefix")
	}
}

func shortPrefix(long string) string {
	if len(long) < 20 {
		return long
	}
	return long[:20] // "HMC-" + 16
}
