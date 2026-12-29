package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"

	"hackme/api/escrowv2"
	"hackme/internal/chain"
	"hackme/internal/nodecrypto"
	"hackme/internal/store"
)

func TestFuzzEscrowV2HTTPDefaultHidden(t *testing.T) {
	t.Setenv("HACKME_ESCROW_OPEN_V2_HTTP", "")
	a := &app{}
	rec := httptest.NewRecorder()
	a.handleFuzzEscrowV2(rec, httptest.NewRequest(http.MethodPost, "/api/fuzz/escrow/v2/pending", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("default HTTP status %d, want 404", rec.Code)
	}
}

func TestFuzzEscrowV2DrainPlanAvailableWhileHTTPOff(t *testing.T) {
	t.Setenv("HACKME_ESCROW_OPEN_V2_HTTP", "")
	t.Setenv("HACKME_ADMIN_TOKEN", "admin-drain-plan")
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := chain.New(db)
	if _, _, err := svc.InitGenesis(context.Background(), "HMC-1111111111111111"); err != nil {
		t.Fatal(err)
	}
	a := &app{chain: svc, db: db}

	denied := httptest.NewRecorder()
	a.handleFuzzEscrowV2(denied, httptest.NewRequest(http.MethodGet, "/api/fuzz/escrow/v2/legacy-drain-plan", nil))
	if denied.Code != http.StatusUnauthorized {
		t.Fatalf("drain plan without admin status %d", denied.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/escrow/v2/legacy-drain-plan", nil)
	req.Header.Set("X-Hackme-Admin-Token", "admin-drain-plan")
	rec := httptest.NewRecorder()
	a.handleFuzzEscrowV2(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("drain plan status %d body %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["drain"] != "read_only" {
		t.Fatalf("drain plan %#v", resp)
	}

	pending := httptest.NewRecorder()
	a.handleFuzzEscrowV2(pending, httptest.NewRequest(http.MethodPost, "/api/fuzz/escrow/v2/pending", nil))
	if pending.Code != http.StatusNotFound {
		t.Fatalf("pending HTTP still hidden status %d", pending.Code)
	}

	invDenied := httptest.NewRecorder()
	a.handleFuzzEscrowV2(invDenied, httptest.NewRequest(http.MethodGet, "/api/fuzz/escrow/v2/open-inventory", nil))
	if invDenied.Code != http.StatusUnauthorized {
		t.Fatalf("v2 open inventory without admin status %d", invDenied.Code)
	}
	invReq := httptest.NewRequest(http.MethodGet, "/api/fuzz/escrow/v2/open-inventory", nil)
	invReq.Header.Set("X-Hackme-Admin-Token", "admin-drain-plan")
	invRec := httptest.NewRecorder()
	a.handleFuzzEscrowV2(invRec, invReq)
	if invRec.Code != http.StatusOK {
		t.Fatalf("v2 open inventory status %d body %s", invRec.Code, invRec.Body.String())
	}
	var inv map[string]any
	if err := json.Unmarshal(invRec.Body.Bytes(), &inv); err != nil {
		t.Fatal(err)
	}
	if inv["drain"] != "read_only" {
		t.Fatalf("v2 open inventory %#v", inv)
	}

	planDenied := httptest.NewRecorder()
	a.handleFuzzEscrowV2(planDenied, httptest.NewRequest(http.MethodGet, "/api/fuzz/escrow/v2/open-drain-plan", nil))
	if planDenied.Code != http.StatusUnauthorized {
		t.Fatalf("v2 open drain plan without admin status %d", planDenied.Code)
	}
	planReq := httptest.NewRequest(http.MethodGet, "/api/fuzz/escrow/v2/open-drain-plan", nil)
	planReq.Header.Set("X-Hackme-Admin-Token", "admin-drain-plan")
	planRec := httptest.NewRecorder()
	a.handleFuzzEscrowV2(planRec, planReq)
	if planRec.Code != http.StatusOK {
		t.Fatalf("v2 open drain plan status %d body %s", planRec.Code, planRec.Body.String())
	}
	var plan map[string]any
	if err := json.Unmarshal(planRec.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	if plan["drain"] != "read_only" {
		t.Fatalf("v2 open drain plan %#v", plan)
	}
}

func TestFuzzEscrowV2HTTPAdmitRefusedWhileInactive(t *testing.T) {
	t.Setenv("HACKME_ESCROW_OPEN_V2_HTTP", "1")
	t.Setenv("HACKME_ESCROW_OPEN_V2_ACTIVATION_HEIGHT", "")
	chain.ResetEscrowOpenV2ActivationHeightForTest()
	t.Cleanup(chain.ResetEscrowOpenV2ActivationHeightForTest)

	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := chain.New(db)
	if _, _, err := svc.InitGenesis(context.Background(), "HMC-1111111111111111"); err != nil {
		t.Fatal(err)
	}
	a := &app{chain: svc, db: db}
	rec := httptest.NewRecorder()
	a.handleFuzzEscrowV2(rec, httptest.NewRequest(http.MethodPost, "/api/fuzz/escrow/v2/pending", bytes.NewReader([]byte(`{}`))))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("inactive admit status %d body %s", rec.Code, rec.Body.String())
	}
	var pending int
	if err := db.QueryRow(`SELECT COUNT(*) FROM local_fuzz_escrow_pending_owners`).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("inactive admit reserved pending rows %d %v", pending, err)
	}
}

func TestFuzzEscrowV2HTTPAdmitRefusedWithoutDispatch(t *testing.T) {
	t.Setenv("HACKME_ESCROW_OPEN_V2_HTTP", "1")
	t.Setenv("HACKME_TXSET_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ESCROW_OPEN_V2_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ESCROW_OPEN_V2_DISPATCH", "")
	chain.ResetTxSetActivationHeightForTest()
	chain.ResetEconomyInBlockActivationHeightForTest()
	chain.ResetEscrowOpenV2ActivationHeightForTest()
	t.Cleanup(func() {
		chain.ResetTxSetActivationHeightForTest()
		chain.ResetEconomyInBlockActivationHeightForTest()
		chain.ResetEscrowOpenV2ActivationHeightForTest()
	})

	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := chain.New(db)
	if _, _, err := svc.InitGenesis(context.Background(), "HMC-1111111111111111"); err != nil {
		t.Fatal(err)
	}
	a := &app{chain: svc, db: db}
	rec := httptest.NewRecorder()
	a.handleFuzzEscrowV2(rec, httptest.NewRequest(http.MethodPost, "/api/fuzz/escrow/v2/pending", bytes.NewReader([]byte(`{}`))))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("dispatch-off admit status %d body %s", rec.Code, rec.Body.String())
	}
	var pending int
	if err := db.QueryRow(`SELECT COUNT(*) FROM local_fuzz_escrow_pending_owners`).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("dispatch-off admit reserved pending rows %d %v", pending, err)
	}
}

func TestFuzzEscrowV2HTTPAdmitPendingNotSpendable(t *testing.T) {
	t.Setenv("HACKME_ESCROW_OPEN_V2_HTTP", "1")
	t.Setenv("HACKME_TXSET_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ESCROW_OPEN_V2_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ESCROW_OPEN_V2_DISPATCH", "1")
	chain.ResetTxSetActivationHeightForTest()
	chain.ResetEconomyInBlockActivationHeightForTest()
	chain.ResetEscrowOpenV2ActivationHeightForTest()
	t.Cleanup(func() {
		chain.ResetTxSetActivationHeightForTest()
		chain.ResetEconomyInBlockActivationHeightForTest()
		chain.ResetEscrowOpenV2ActivationHeightForTest()
	})
	t.Setenv("HACKME_POOL_ORDERS_PUBLISH_TOKEN", "pool-publish-v2-token")

	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	signer, err := nodecrypto.LoadOrCreate(filepath.Join(dir, "signer"))
	if err != nil {
		t.Fatal(err)
	}
	svc := chain.New(db)
	owner := signer.Address()
	if _, _, err := svc.InitGenesis(context.Background(), owner); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO accounts (address, balance_units, next_nonce, updated_at) VALUES (?, ?, 0, 1)
		ON CONFLICT(address) DO UPDATE SET balance_units=excluded.balance_units`, owner, 20*chain.UnitsPerHMC); err != nil {
		t.Fatal(err)
	}
	a := &app{chain: svc, db: db, signer: signer}

	body := escrowv2.Body{OperationID: "http-op", Open: escrowv2.Open{
		CampaignID: "http-camp", DebitAddress: owner, DebitUnits: 10 * chain.UnitsPerHMC,
		BudgetUnits: 10 * chain.UnitsPerHMC, RunsPoolUnits: 2 * chain.UnitsPerHMC, BountyPoolUnits: 8 * chain.UnitsPerHMC,
		BudgetRuns: 100, PerRunUnits: 2 * chain.UnitsPerHMC / 100, EscrowSplit: "20_80", FeeAsset: "HMC",
	}}
	payload, _ := json.Marshal(map[string]any{
		"body": body,
		"work": map[string]any{
			"campaign_type": "property",
			"title":         "http-camp",
			"target_ref":    "target/unit",
			"task_id":       "",
			"config":        map[string]any{"harness": "unit", "auto_runner": "0"},
		},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/fuzz/escrow/v2/pending", bytes.NewReader(payload))
	req.Header.Set("X-Hackme-Admin-Token", "pool-publish-v2-token")
	req.Header.Set("X-Hackme-Orders-Owner-Ref", owner)
	bodyHash, err := body.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	pub, sig, nonce, ts, err := a.signEscrowV2OwnerProof(owner, http.MethodPost, "/api/fuzz/escrow/v2/pending", bodyHash)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Hackme-Orders-Owner-PubKey", pub)
	req.Header.Set("X-Hackme-Orders-Owner-Sig", sig)
	req.Header.Set("X-Hackme-Orders-Owner-Ts", strconv.FormatInt(ts, 10))
	req.Header.Set("X-Hackme-Orders-Owner-Nonce", nonce)
	rec := httptest.NewRecorder()
	a.handleFuzzEscrowV2(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("admit status %d body %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["spendable"] != false || resp["pending"] != true || resp["state"] != "queued" {
		t.Fatalf("admit response %#v", resp)
	}
	legacy := httptest.NewRequest(http.MethodPost, "/api/fuzz/escrow/v2/pending", bytes.NewReader(payload))
	legacy.Header.Set("X-Hackme-Admin-Token", "pool-publish-v2-token")
	legacy.Header.Set("X-Hackme-Orders-Owner-Ref", owner)
	legacyPub, legacySig, legacyTS, err := a.signOrdersPoolOwnerProof(owner)
	if err != nil {
		t.Fatal(err)
	}
	legacy.Header.Set("X-Hackme-Orders-Owner-PubKey", legacyPub)
	legacy.Header.Set("X-Hackme-Orders-Owner-Sig", legacySig)
	legacy.Header.Set("X-Hackme-Orders-Owner-Ts", strconv.FormatInt(legacyTS, 10))
	legacyRec := httptest.NewRecorder()
	a.handleFuzzEscrowV2(legacyRec, legacy)
	if legacyRec.Code != http.StatusUnauthorized {
		t.Fatalf("unbound owner proof status %d body %s", legacyRec.Code, legacyRec.Body.String())
	}
	var escrowRows int
	if err := db.QueryRow(`SELECT COUNT(*) FROM fuzz_campaign_escrow WHERE campaign_id='http-camp'`).Scan(&escrowRows); err != nil || escrowRows != 0 {
		t.Fatalf("HTTP admit booked canonical escrow %d %v", escrowRows, err)
	}
}

func TestFuzzEscrowV2HTTPRejectsZeroFeeWhenEconomicsV2(t *testing.T) {
	t.Setenv("HACKME_ESCROW_OPEN_V2_HTTP", "1")
	t.Setenv("HACKME_TXSET_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ESCROW_OPEN_V2_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ECONOMICS_V2_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ESCROW_OPEN_V2_DISPATCH", "1")
	chain.ResetTxSetActivationHeightForTest()
	chain.ResetEconomyInBlockActivationHeightForTest()
	chain.ResetEscrowOpenV2ActivationHeightForTest()
	chain.ResetEconomicsV2ActivationHeightForTest()
	t.Cleanup(func() {
		chain.ResetTxSetActivationHeightForTest()
		chain.ResetEconomyInBlockActivationHeightForTest()
		chain.ResetEscrowOpenV2ActivationHeightForTest()
		chain.ResetEconomicsV2ActivationHeightForTest()
	})
	t.Setenv("HACKME_POOL_ORDERS_PUBLISH_TOKEN", "pool-publish-v2-token")

	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	signer, err := nodecrypto.LoadOrCreate(filepath.Join(dir, "signer"))
	if err != nil {
		t.Fatal(err)
	}
	svc := chain.New(db)
	owner := signer.Address()
	if _, _, err := svc.InitGenesis(context.Background(), owner); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO accounts (address, balance_units, next_nonce, updated_at) VALUES (?, ?, 0, 1)
		ON CONFLICT(address) DO UPDATE SET balance_units=excluded.balance_units`, owner, 20*chain.UnitsPerHMC); err != nil {
		t.Fatal(err)
	}
	a := &app{chain: svc, db: db, signer: signer}
	body := escrowv2.Body{OperationID: "http-fee-op", Open: escrowv2.Open{
		CampaignID: "http-fee-camp", DebitAddress: owner, DebitUnits: 10 * chain.UnitsPerHMC,
		BudgetUnits: 10 * chain.UnitsPerHMC, RunsPoolUnits: 2 * chain.UnitsPerHMC, BountyPoolUnits: 8 * chain.UnitsPerHMC,
		BudgetRuns: 100, PerRunUnits: 2 * chain.UnitsPerHMC / 100, EscrowSplit: "20_80", FeeAsset: "HMC",
	}}
	payload, _ := json.Marshal(map[string]any{
		"body": body,
		"work": map[string]any{
			"campaign_type": "property",
			"title":         "http-fee-camp",
			"target_ref":    "target/unit",
			"task_id":       "",
			"config":        map[string]any{"harness": "unit", "escrow_v2_poh_manifest": map[string]any{"id": "unsigned"}},
		},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/fuzz/escrow/v2/pending", bytes.NewReader(payload))
	req.Header.Set("X-Hackme-Admin-Token", "pool-publish-v2-token")
	req.Header.Set("X-Hackme-Orders-Owner-Ref", owner)
	bodyHash, err := body.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	pub, sig, nonce, ts, err := a.signEscrowV2OwnerProof(owner, http.MethodPost, "/api/fuzz/escrow/v2/pending", bodyHash)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Hackme-Orders-Owner-PubKey", pub)
	req.Header.Set("X-Hackme-Orders-Owner-Sig", sig)
	req.Header.Set("X-Hackme-Orders-Owner-Ts", strconv.FormatInt(ts, 10))
	req.Header.Set("X-Hackme-Orders-Owner-Nonce", nonce)
	rec := httptest.NewRecorder()
	a.handleFuzzEscrowV2(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("zero-fee admit status %d body %s", rec.Code, rec.Body.String())
	}
}

func TestFuzzEscrowV2HTTPRejectsHuntBelowFloor(t *testing.T) {
	t.Setenv("HACKME_ESCROW_OPEN_V2_HTTP", "1")
	t.Setenv("HACKME_TXSET_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ESCROW_OPEN_V2_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ESCROW_OPEN_V2_DISPATCH", "1")
	chain.ResetTxSetActivationHeightForTest()
	chain.ResetEconomyInBlockActivationHeightForTest()
	chain.ResetEscrowOpenV2ActivationHeightForTest()
	t.Cleanup(func() {
		chain.ResetTxSetActivationHeightForTest()
		chain.ResetEconomyInBlockActivationHeightForTest()
		chain.ResetEscrowOpenV2ActivationHeightForTest()
	})
	t.Setenv("HACKME_POOL_ORDERS_PUBLISH_TOKEN", "pool-publish-v2-token")

	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	signer, err := nodecrypto.LoadOrCreate(filepath.Join(dir, "signer"))
	if err != nil {
		t.Fatal(err)
	}
	svc := chain.New(db)
	owner := signer.Address()
	if _, _, err := svc.InitGenesis(context.Background(), owner); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO accounts (address, balance_units, next_nonce, updated_at) VALUES (?, ?, 0, 1)
		ON CONFLICT(address) DO UPDATE SET balance_units=excluded.balance_units`, owner, 20*chain.UnitsPerHMC); err != nil {
		t.Fatal(err)
	}
	a := &app{chain: svc, db: db, signer: signer}
	body := escrowv2.Body{OperationID: "http-hunt-floor-op", Open: escrowv2.Open{
		CampaignID: "http-hunt-floor", DebitAddress: owner, DebitUnits: 10 * chain.UnitsPerHMC,
		BudgetUnits: 10 * chain.UnitsPerHMC, RunsPoolUnits: 5 * chain.UnitsPerHMC, BountyPoolUnits: 5 * chain.UnitsPerHMC,
		BudgetRuns: 100, PerRunUnits: 5 * chain.UnitsPerHMC / 100, EscrowSplit: "50_50", FeeAsset: "HMC",
	}}
	payload, _ := json.Marshal(map[string]any{
		"body": body,
		"work": map[string]any{
			"campaign_type": "hunt",
			"title":         "http-hunt-floor",
			"target_ref":    "target/unit",
			"task_id":       "",
			"config":        map[string]any{"hunt_package": "hunt_lite"},
		},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/fuzz/escrow/v2/pending", bytes.NewReader(payload))
	req.Header.Set("X-Hackme-Admin-Token", "pool-publish-v2-token")
	req.Header.Set("X-Hackme-Orders-Owner-Ref", owner)
	bodyHash, err := body.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	pub, sig, nonce, ts, err := a.signEscrowV2OwnerProof(owner, http.MethodPost, "/api/fuzz/escrow/v2/pending", bodyHash)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Hackme-Orders-Owner-PubKey", pub)
	req.Header.Set("X-Hackme-Orders-Owner-Sig", sig)
	req.Header.Set("X-Hackme-Orders-Owner-Ts", strconv.FormatInt(ts, 10))
	req.Header.Set("X-Hackme-Orders-Owner-Nonce", nonce)
	rec := httptest.NewRecorder()
	a.handleFuzzEscrowV2(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("hunt floor status %d body %s", rec.Code, rec.Body.String())
	}
}

func TestFuzzEscrowV2HTTPPrepaidLongOwnerCollapses(t *testing.T) {
	t.Setenv("HACKME_ESCROW_OPEN_V2_HTTP", "1")
	t.Setenv("HACKME_TXSET_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ESCROW_OPEN_V2_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_ESCROW_OPEN_V2_DISPATCH", "1")
	chain.ResetTxSetActivationHeightForTest()
	chain.ResetEconomyInBlockActivationHeightForTest()
	chain.ResetEscrowOpenV2ActivationHeightForTest()
	t.Cleanup(func() {
		chain.ResetTxSetActivationHeightForTest()
		chain.ResetEconomyInBlockActivationHeightForTest()
		chain.ResetEscrowOpenV2ActivationHeightForTest()
	})
	t.Setenv("HACKME_POOL_ORDERS_PUBLISH_TOKEN", "pool-publish-v2-token")

	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "node.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	signer, err := nodecrypto.LoadOrCreate(filepath.Join(dir, "signer"))
	if err != nil {
		t.Fatal(err)
	}
	svc := chain.New(db)
	owner := signer.Address()
	longOwner := signer.LongAddress()
	if _, _, err := svc.InitGenesis(context.Background(), owner); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO orders_prepaid(address,balance_units,updated_at) VALUES(?,?,1)`, owner, 20*chain.UnitsPerHMC); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO accounts (address, balance_units, next_nonce, updated_at) VALUES (?, ?, 0, 1)
		ON CONFLICT(address) DO UPDATE SET balance_units=excluded.balance_units`, chain.DevFeeAddress, 20*chain.UnitsPerHMC); err != nil {
		t.Fatal(err)
	}
	a := &app{chain: svc, db: db, signer: signer}
	body := escrowv2.Body{OperationID: "http-long-op", Open: escrowv2.Open{
		CampaignID: "http-long-camp", PayerAddress: owner, DebitAddress: chain.DevFeeAddress,
		DebitUnits: 10 * chain.UnitsPerHMC, BudgetUnits: 10 * chain.UnitsPerHMC,
		RunsPoolUnits: 2 * chain.UnitsPerHMC, BountyPoolUnits: 8 * chain.UnitsPerHMC,
		BudgetRuns: 100, PerRunUnits: 2 * chain.UnitsPerHMC / 100, EscrowSplit: "20_80", FeeAsset: "HMC",
	}}
	payload, _ := json.Marshal(map[string]any{
		"body": body,
		"work": map[string]any{
			"campaign_type": "property",
			"title":         "http-long-camp",
			"target_ref":    "target/unit",
			"task_id":       "",
			"config":        map[string]any{"harness": "unit", "auto_runner": "0"},
		},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/fuzz/escrow/v2/pending", bytes.NewReader(payload))
	req.Header.Set("X-Hackme-Admin-Token", "pool-publish-v2-token")
	req.Header.Set("X-Hackme-Orders-Owner-Ref", longOwner)
	bodyHash, err := body.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	pub, sig, nonce, ts, err := a.signEscrowV2OwnerProof(longOwner, http.MethodPost, "/api/fuzz/escrow/v2/pending", bodyHash)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Hackme-Orders-Owner-PubKey", pub)
	req.Header.Set("X-Hackme-Orders-Owner-Sig", sig)
	req.Header.Set("X-Hackme-Orders-Owner-Ts", strconv.FormatInt(ts, 10))
	req.Header.Set("X-Hackme-Orders-Owner-Nonce", nonce)
	rec := httptest.NewRecorder()
	a.handleFuzzEscrowV2(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("long prepaid admit status %d body %s", rec.Code, rec.Body.String())
	}
	st, err := svc.EscrowPendingStatusV2(context.Background(), owner, body.OperationID)
	if err != nil || st.State != "queued" {
		t.Fatalf("collapsed prepaid owner status %+v %v", st, err)
	}
}
