package main

// Isolated long-owner Orders admission through real open/close-v2 block application
// and a real loopback coordinator. Prepaid/account balances are fixtures; worker
// execution and paid settle are not covered by this test. Witness imports the
// actual produced blocks from an independent copy of the initial fixture.
import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"hackme/internal/block"
	"hackme/internal/chain"
	"hackme/internal/poolsync"
	"hackme/internal/store"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestOrdersPoolCoordinatorLongAddressV2LocalE2E(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the coordinator binary")
	}
	activateEscrowV2ClientForTest(t)
	t.Setenv("HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT", "1")
	chain.ResetEscrowCloseV2ActivationHeightForTest()
	t.Cleanup(chain.ResetEscrowCloseV2ActivationHeightForTest)

	const (
		publishTok = "local-long-publish-token-aaaaaaaa"
		hubSecret  = "local-long-prepaid-hub-secret-bbbb"
		adminTok   = "local-long-hub-admin-token-cccc"
		coordAdmin = "local-long-coord-admin-token-dddd"
		workerTok  = "local-long-coord-worker-token-eeee"
	)

	a, db := newWalletTestApp(t)
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	addr, _, err := a.chain.Wallet(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	units := chain.HMCToUnits(50)
	if _, err := db.Exec(`UPDATE wallet SET balance_hmc=50, balance_units=? WHERE id=1`, units); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE accounts SET balance_units=? WHERE address=?`, units, addr); err != nil {
		t.Fatal(err)
	}

	long := a.signer.LongAddress()
	short := a.signer.Address()
	if !chain.IsLongAddress(long) || long == short {
		t.Fatalf("long %q short %q", long, short)
	}
	seedPrepaid(t, a, long, 20)

	// Clone only the initial fixture, before any order/receipt exists. The witness
	// then receives actual blocks, never copied hub receipts or ledger mutations.
	witnessPath := filepath.Join(t.TempDir(), "witness.db")
	if _, err := db.Exec(`VACUUM INTO ?`, witnessPath); err != nil {
		t.Fatal(err)
	}
	witnessDB, err := store.Open(witnessPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = witnessDB.Close() })
	witness := chain.New(witnessDB)
	importLatest := func() {
		t.Helper()
		blocks, err := a.chain.ListBlocks(context.Background(), 1)
		if err != nil || len(blocks) != 1 {
			t.Fatalf("latest block: %v", err)
		}
		var b block.Block
		if err := json.Unmarshal(blocks[0], &b); err != nil {
			t.Fatal(err)
		}
		if err := witness.ImportPoHBlock(context.Background(), &b); err != nil {
			t.Fatalf("witness import: %v", err)
		}
		for _, table := range []string{"fuzz_escrow_open_receipts", "fuzz_escrow_close_receipts"} {
			snapshot := func(database *sql.DB) string {
				t.Helper()
				rows, err := database.Query(`SELECT operation_id,body_hash,outcome,block_index FROM ` + table + ` ORDER BY operation_id`)
				if err != nil {
					t.Fatal(err)
				}
				defer rows.Close()
				var values []any
				for rows.Next() {
					var op, hash, outcome string
					var height int64
					if err := rows.Scan(&op, &hash, &outcome, &height); err != nil {
						t.Fatal(err)
					}
					values = append(values, []any{op, hash, outcome, height})
				}
				if err := rows.Err(); err != nil {
					t.Fatal(err)
				}
				raw, err := json.Marshal(values)
				if err != nil {
					t.Fatal(err)
				}
				return string(raw)
			}
			if snapshot(db) != snapshot(witnessDB) {
				t.Fatalf("hub/witness %s differ", table)
			}
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/orders/pool", a.handleOrdersPoolAPI)
	mux.HandleFunc("/api/orders/pool/", a.handleOrdersPoolAPI)
	mux.HandleFunc("/api/fuzz/campaigns", a.handleFuzzCampaigns)
	mux.HandleFunc("/api/fuzz/campaigns/", a.handleFuzzCampaigns)
	hub := httptest.NewServer(mux)
	t.Cleanup(hub.Close)

	coordURL, fuzzDB := startLocalCoordinator(t, hub.URL, publishTok, hubSecret, coordAdmin, workerTok, adminTok)

	t.Setenv("HACKME_ORDERS_PUBLISH_TOKEN", publishTok)
	t.Setenv("HACKME_POOL_ORDERS_PUBLISH_TOKEN", publishTok)
	t.Setenv("HACKME_ORDERS_PREPAID_HUB_SECRET", hubSecret)
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "1")
	t.Setenv("HACKME_ADMIN_TOKEN", adminTok)
	t.Setenv("HACKME_REPO_ROOT", root)
	secretDir := t.TempDir()
	t.Setenv("HACKME_DATA_DIR", secretDir)
	t.Setenv("HACKME_ORDERS_OWNER_SECRET_DIR", filepath.Join(secretDir, "orders_owner_secrets"))
	poolsync.SetSettleOwnerRefLookup(func(campaignID string) string {
		var owner string
		_ = db.QueryRow(`SELECT COALESCE(owner_ref,'') FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&owner)
		return strings.TrimSpace(owner)
	})
	poolsync.SetSettleOwnerSecretLookup(poolsync.LoadOrdersOwnerSecret)
	t.Cleanup(func() {
		poolsync.SetSettleOwnerRefLookup(nil)
		poolsync.SetSettleOwnerSecretLookup(nil)
	})
	t.Setenv("HACKME_POOL_COORDINATOR_URL", coordURL)
	t.Setenv("HACKME_COORDINATOR_URL", coordURL)
	t.Setenv("HACKME_COORDINATOR_ADMIN_TOKEN", coordAdmin)
	t.Setenv("HACKME_POOL_SYNC_PREFER_LOOPBACK", "0")
	t.Setenv("HACKME_FROM_CODE", "0")

	post := func(path, owner string, body any) *httptest.ResponseRecorder {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Hackme-Admin-Token", publishTok)
		req.Header.Set("X-Hackme-Orders-Owner-Ref", owner)
		pub, sig, nonce, ts, err := a.signOrdersPoolOwnerProofV2(owner, http.MethodPost, path)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Hackme-Orders-Owner-PubKey", pub)
		req.Header.Set("X-Hackme-Orders-Owner-Sig", sig)
		req.Header.Set("X-Hackme-Orders-Owner-Ts", strconv.FormatInt(ts, 10))
		req.Header.Set(ordersPoolOwnerNonceHeader, nonce)
		rec := httptest.NewRecorder()
		a.handleOrdersPoolAPI(rec, req)
		return rec
	}
	getPrepaid := func(owner string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/orders/pool/prepaid", nil)
		req.Header.Set("X-Hackme-Admin-Token", publishTok)
		req.Header.Set("X-Hackme-Orders-Owner-Ref", owner)
		pub, sig, nonce, ts, err := a.signOrdersPoolOwnerProofV2(owner, http.MethodGet, "/api/orders/pool/prepaid")
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Hackme-Orders-Owner-PubKey", pub)
		req.Header.Set("X-Hackme-Orders-Owner-Sig", sig)
		req.Header.Set("X-Hackme-Orders-Owner-Ts", strconv.FormatInt(ts, 10))
		req.Header.Set(ordersPoolOwnerNonceHeader, nonce)
		rec := httptest.NewRecorder()
		a.handleOrdersPoolAPI(rec, req)
		return rec
	}

	flip := "0"
	if long[len(long)-1] == '0' {
		flip = "1"
	}
	near := long[:len(long)-1] + flip
	if rec := getPrepaid(near); rec.Code != http.StatusUnauthorized {
		t.Fatalf("prefix-only prepaid: want 401, got %d %s", rec.Code, rec.Body.String())
	}

	beforeLong := prepaidHMC(t, a, long)
	beforeShort := prepaidHMC(t, a, short)
	if beforeLong != beforeShort || beforeLong < 19.9 {
		t.Fatalf("prepaid long=%.4f short=%.4f", beforeLong, beforeShort)
	}

	dig := post("/api/orders/pool/dig", long, map[string]any{
		"title":       "local-long-pool",
		"campaign_id": "campaign-local-long-pool",
		"order_id":    "order-local-long-pool",
		"dig_preset":  "scan_smoke",
		"dig_package": "scan",
		"budget_hmc":  1.0,
		"budget_runs": 64,
	})
	if dig.Code != http.StatusOK {
		t.Fatalf("dig: %d %s", dig.Code, dig.Body.String())
	}
	var digResp map[string]any
	if err := json.Unmarshal(dig.Body.Bytes(), &digResp); err != nil {
		t.Fatal(err)
	}
	if digResp["pending"] != true || digResp["spendable"] != false {
		t.Fatalf("expected non-spendable pending order: %s", dig.Body.String())
	}
	campaignID, _ := digResp["campaign_id"].(string)
	if campaignID == "" {
		t.Fatal("missing campaign_id")
	}
	if strings.Contains(dig.Body.String(), "escrow_v2_dispatch_key") {
		t.Fatal("customer dig response leaked escrow_v2_dispatch_key")
	}

	// Admission must not publish coordinator work before canonical inclusion.
	a.dispatchEscrowV2Once(context.Background())
	coordDB, err := sql.Open("sqlite", fuzzDB)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = coordDB.Close() })
	var registered int
	if err := coordDB.QueryRow(`SELECT COUNT(*) FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&registered); err != nil {
		t.Fatal(err)
	}
	if registered != 0 {
		t.Fatal("pending order registered coordinator work")
	}
	var receipts int
	if err := db.QueryRow(`SELECT COUNT(*) FROM fuzz_escrow_open_receipts WHERE campaign_id=? AND outcome='accepted'`, campaignID).Scan(&receipts); err != nil {
		t.Fatal(err)
	}
	if receipts != 0 {
		t.Fatal("admission fabricated an accepted receipt")
	}
	appendAppPoH(t, a)
	importLatest()
	if err := db.QueryRow(`SELECT COUNT(*) FROM fuzz_escrow_open_receipts WHERE campaign_id=? AND outcome='accepted'`, campaignID).Scan(&receipts); err != nil || receipts != 1 {
		t.Fatalf("accepted open receipts=%d err=%v", receipts, err)
	}
	a.dispatchEscrowV2Once(context.Background())
	a.dispatchEscrowV2Once(context.Background())
	if err := coordDB.QueryRow(`SELECT COUNT(*) FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&registered); err != nil || registered != 1 {
		t.Fatalf("registered=%d err=%v", registered, err)
	}

	var hubOwner string
	if err := db.QueryRow(`SELECT owner_ref FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&hubOwner); err != nil {
		t.Fatal(err)
	}
	if hubOwner != short {
		t.Fatalf("hub owner_ref %q want short prepaid key %q", hubOwner, short)
	}
	coordOwner := coordinatorOwnerRef(t, fuzzDB, campaignID)
	if coordOwner != short {
		t.Fatalf("coordinator owner_ref %q want short prepaid key %q", coordOwner, short)
	}
	var payer, debit string
	if err := db.QueryRow(`SELECT COALESCE(payer_address,''), COALESCE(debit_address,'') FROM fuzz_campaign_escrow WHERE campaign_id=?`, campaignID).Scan(&payer, &debit); err != nil {
		t.Fatal(err)
	}
	if payer != short {
		t.Fatalf("escrow payer %q want short prepaid key %q", payer, short)
	}
	if debit != chain.DevFeeAddress {
		t.Fatalf("escrow debit %q want treasury %q", debit, chain.DevFeeAddress)
	}
	assertDistinctChainAccounts(t, db, short, long)

	var operationID, bodyHash, dispatchKey, dispatchState string
	var receiptHeight, launched int64
	if err := db.QueryRow(`SELECT operation_id, body_hash, block_index FROM fuzz_escrow_open_receipts WHERE campaign_id=? AND outcome='accepted'`, campaignID).Scan(&operationID, &bodyHash, &receiptHeight); err != nil {
		t.Fatal(err)
	}
	if operationID == "" || len(bodyHash) != 64 || receiptHeight <= 0 {
		t.Fatal("missing canonical receipt identity")
	}
	if err := db.QueryRow(`SELECT dispatch_key,status,launched_at FROM local_fuzz_escrow_dispatch_outbox WHERE operation_id=? AND body_hash=?`, operationID, bodyHash).Scan(&dispatchKey, &dispatchState, &launched); err != nil {
		t.Fatal(err)
	}
	if dispatchKey == "" || dispatchState != "acked" || launched <= 0 {
		t.Fatalf("dispatch state=%s launched=%d", dispatchState, launched)
	}
	var coordConfig string
	if err := coordDB.QueryRow(`SELECT config_json FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&coordConfig); err != nil {
		t.Fatal(err)
	}
	var registeredConfig map[string]any
	if err := json.Unmarshal([]byte(coordConfig), &registeredConfig); err != nil {
		t.Fatal(err)
	}
	if registeredConfig["escrow_v2_dispatch_key"] != dispatchKey || registeredConfig["escrow_v2_operation_id"] != operationID || registeredConfig["escrow_v2_body_hash"] != bodyHash {
		t.Fatal("coordinator dispatch identity differs from canonical receipt")
	}
	balance := func(address string) uint64 {
		t.Helper()
		var units uint64
		err := db.QueryRow(`SELECT balance_units FROM accounts WHERE address=?`, address).Scan(&units)
		if err == sql.ErrNoRows {
			return 0
		}
		if err != nil {
			t.Fatal(err)
		}
		return units
	}
	longBeforeClose := balance(long)
	debitBeforeClose := balance(debit)

	afterDig := prepaidHMC(t, a, long)
	if afterDig >= beforeLong {
		t.Fatalf("dig did not debit prepaid: before=%.4f after=%.4f", beforeLong, afterDig)
	}

	if rec := post("/api/orders/pool/cancel", near, map[string]any{"campaign_id": campaignID}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("prefix-only cancel: want 401, got %d %s", rec.Code, rec.Body.String())
	}
	if row, err := a.chain.GetFuzzEscrow(context.Background(), campaignID); err != nil || row == nil || !strings.EqualFold(row.Status, "open") {
		t.Fatalf("prefix-only cancel moved escrow: %+v %v", row, err)
	}

	cancel := post("/api/orders/pool/cancel", long, map[string]any{"campaign_id": campaignID})
	// Close-v2 queues the refund. The first cancel can return escrow_close_pending
	// until a block applies that close. Retry with the same long Owner-Ref.
	if cancel.Code == http.StatusConflict && strings.Contains(cancel.Body.String(), "escrow_close_pending") {
		appendLocalPoH(t, a)
		importLatest()
		cancel = post("/api/orders/pool/cancel", long, map[string]any{"campaign_id": campaignID})
	}
	if cancel.Code != http.StatusOK {
		t.Fatalf("cancel: %d %s", cancel.Code, cancel.Body.String())
	}
	// Economy-in-block queues the refund; a local tip advance applies it.
	if row, err := a.chain.GetFuzzEscrow(context.Background(), campaignID); err == nil && row != nil && strings.EqualFold(row.Status, "open") {
		appendLocalPoH(t, a)
		importLatest()
	}
	deadline := time.Now().Add(8 * time.Second)
	for {
		row, err := a.chain.GetFuzzEscrow(context.Background(), campaignID)
		if err == nil && row != nil && strings.EqualFold(row.Status, "closed") {
			if chain.OrdersPrepaidNormalizeAddr(row.PayerAddress) != short {
				t.Fatalf("refund payer %q want %q", row.PayerAddress, short)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("escrow not closed after cancel: %+v %v body=%s", row, err, cancel.Body.String())
		}
		time.Sleep(100 * time.Millisecond)
	}

	var closeCount int
	var refund uint64
	var refundAddress string
	if err := db.QueryRow(`SELECT COUNT(*) FROM fuzz_escrow_close_receipts WHERE campaign_id=? AND outcome='accepted'`, campaignID).Scan(&closeCount); err != nil || closeCount != 1 {
		t.Fatalf("close-v2 receipts=%d err=%v", closeCount, err)
	}
	if err := db.QueryRow(`SELECT refund_units,payer_address FROM fuzz_escrow_close_receipts WHERE campaign_id=? AND outcome='accepted'`, campaignID).Scan(&refund, &refundAddress); err != nil {
		t.Fatal(err)
	}
	if refundAddress != payer || balance(debit) != debitBeforeClose+refund {
		t.Fatalf("canonical refund mismatch: payer=%s want=%s balance=%d before=%d refund=%d", refundAddress, payer, balance(debit), debitBeforeClose, refund)
	}
	if balance(long) != longBeforeClose {
		t.Fatal("prepaid refund unexpectedly changed the distinct long chain account")
	}
	prepaidAfterClose := prepaidHMC(t, a, long)
	if again := post("/api/orders/pool/cancel", long, map[string]any{"campaign_id": campaignID}); again.Code != http.StatusOK {
		t.Fatalf("repeat cancel: %d %s", again.Code, again.Body.String())
	}
	a.dispatchEscrowV2Once(context.Background())
	appendAppPoH(t, a)
	importLatest()
	if prepaidHMC(t, a, long) != prepaidAfterClose || balance(debit) != debitBeforeClose+refund {
		t.Fatal("repeat cancellation changed the refund")
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM fuzz_escrow_close_receipts WHERE campaign_id=? AND outcome='accepted'`, campaignID).Scan(&closeCount); err != nil || closeCount != 1 {
		t.Fatalf("duplicate close-v2 receipts=%d err=%v", closeCount, err)
	}

	afterCancelLong := prepaidHMC(t, a, long)
	afterCancelShort := prepaidHMC(t, a, short)
	if afterCancelLong != afterCancelShort {
		t.Fatalf("short and long prepaid diverged: long=%.4f short=%.4f", afterCancelLong, afterCancelShort)
	}
	if afterCancelLong+1e-9 < beforeLong-0.01 {
		t.Fatalf("cancel did not restore prepaid: before=%.4f after=%.4f", beforeLong, afterCancelLong)
	}
	assertDistinctChainAccounts(t, db, short, long)

	hubEscrow, err := a.chain.GetFuzzEscrow(context.Background(), campaignID)
	if err != nil {
		t.Fatal(err)
	}
	witnessEscrow, err := witness.GetFuzzEscrow(context.Background(), campaignID)
	if err != nil {
		t.Fatal(err)
	}
	hubJSON, _ := json.Marshal(hubEscrow)
	witnessJSON, _ := json.Marshal(witnessEscrow)
	if !bytes.Equal(hubJSON, witnessJSON) {
		t.Fatalf("hub/witness escrow differ: hub=%s witness=%s", hubJSON, witnessJSON)
	}
	for _, address := range []string{short, long, debit} {
		var units uint64
		err := witnessDB.QueryRow(`SELECT balance_units FROM accounts WHERE address=?`, address).Scan(&units)
		if err != nil && err != sql.ErrNoRows {
			t.Fatal(err)
		}
		if units != balance(address) {
			t.Fatalf("hub/witness account mismatch for %s", address)
		}
	}

	shortPrepaid := getPrepaid(short)
	longPrepaid := getPrepaid(long)
	if shortPrepaid.Code != http.StatusOK || longPrepaid.Code != http.StatusOK {
		t.Fatalf("prepaid short=%d %s long=%d %s", shortPrepaid.Code, shortPrepaid.Body.String(), longPrepaid.Code, longPrepaid.Body.String())
	}
}
