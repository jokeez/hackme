package main

// Isolated pool coordinator→campaign path with a long Owner-Ref.
// The hub and coordinator run on loopback with temp databases. No live hub,
// no treasury seed, and no escrow close/settle v2 height.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"hackme/internal/chain"
	"hackme/internal/hunt"
	"hackme/internal/poolsync"

	_ "modernc.org/sqlite"
)

func TestOrdersPoolCoordinatorLongAddressLocalE2E(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the coordinator binary")
	}
	t.Setenv("HACKME_ESCROW_OPEN_V2_ACTIVATION_HEIGHT", "")
	t.Setenv("HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT", "")
	t.Setenv("HACKME_ESCROW_OPEN_V2_HTTP", "")
	t.Setenv("HACKME_ESCROW_OPEN_V2_DISPATCH", "")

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
	if digResp["pool_sync"] != "ok" {
		t.Fatalf("pool_sync=%v body=%s", digResp["pool_sync"], dig.Body.String())
	}
	campaignID, _ := digResp["campaign_id"].(string)
	if campaignID == "" {
		t.Fatal("missing campaign_id")
	}
	if strings.Contains(dig.Body.String(), "escrow_v2_dispatch_key") {
		t.Fatal("customer dig response leaked escrow_v2_dispatch_key")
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
	if cancel.Code != http.StatusOK {
		t.Fatalf("cancel: %d %s", cancel.Code, cancel.Body.String())
	}
	// Economy-in-block queues the refund; a local tip advance applies it.
	if row, err := a.chain.GetFuzzEscrow(context.Background(), campaignID); err == nil && row != nil && strings.EqualFold(row.Status, "open") {
		appendLocalPoH(t, a)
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
	afterCancelLong := prepaidHMC(t, a, long)
	afterCancelShort := prepaidHMC(t, a, short)
	if afterCancelLong != afterCancelShort {
		t.Fatalf("short and long prepaid diverged: long=%.4f short=%.4f", afterCancelLong, afterCancelShort)
	}
	if afterCancelLong+1e-9 < beforeLong-0.01 {
		t.Fatalf("cancel did not restore prepaid: before=%.4f after=%.4f", beforeLong, afterCancelLong)
	}
	assertDistinctChainAccounts(t, db, short, long)

	shortPrepaid := getPrepaid(short)
	longPrepaid := getPrepaid(long)
	if shortPrepaid.Code != http.StatusOK || longPrepaid.Code != http.StatusOK {
		t.Fatalf("prepaid short=%d %s long=%d %s", shortPrepaid.Code, shortPrepaid.Body.String(), longPrepaid.Code, longPrepaid.Body.String())
	}
}

func startLocalCoordinator(t *testing.T, hubURL, publishTok, hubSecret, adminTok, workerTok, hubAdmin string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "coordinator")
	build := exec.Command("go", "build", "-o", bin, "./cmd/coordinator")
	build.Env = isolatedProcessEnv()
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build coordinator: %v\n%s", err, out)
	}
	// Restricted CI/desk hosts cannot cage. Skip the long-address coordinator
	// path only after proving the process itself refuses to start uncaged.
	if !hunt.BubblewrapWorking() {
		assertCoordinatorRefusesUncagedStart(t, bin)
		t.Skip("coordinator Hunt isolate requires a working bwrap cage")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	fuzzDB := filepath.Join(dir, "coordinator_fuzz.db")
	cmd := exec.Command(bin)
	cmd.Env = append(isolatedProcessEnv(),
		"HACKME_COORDINATOR_ADDR="+addr,
		"HACKME_COORDINATOR_DB="+filepath.Join(dir, "coordinator.db"),
		"HACKME_COORDINATOR_FUZZ_DB="+fuzzDB,
		"HACKME_COORDINATOR_ADMIN_TOKEN="+adminTok,
		"HACKME_COORDINATOR_WORKER_TOKEN="+workerTok,
		"HACKME_COORDINATOR_ORDERS_PUBLISH_TOKEN="+publishTok,
		"HACKME_COORDINATOR_ORDERS_ADMIN_TOKEN="+hubAdmin,
		"HACKME_ORDERS_PREPAID_HUB_SECRET="+hubSecret,
		"HACKME_CHAIN_MINTING_HUB=1",
		"HACKME_COORDINATOR_ORDERS_URL="+hubURL,
		"HACKME_ORDERS_PREPAID_ALLOW_ALGEBRAIC_MINT=",
		"HACKME_COORDINATOR_REQUIRE_ADMIN_TOKEN=1",
	)
	logPath := filepath.Join(dir, "coordinator.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		_ = logFile.Close()
	})

	base := "http://" + addr
	deadline := time.Now().Add(15 * time.Second)
	for {
		res, err := http.Get(base + "/health")
		if err == nil {
			_ = res.Body.Close()
			if res.StatusCode == http.StatusOK {
				return base, fuzzDB
			}
		}
		if time.Now().After(deadline) {
			raw, _ := os.ReadFile(logPath)
			t.Fatalf("coordinator did not become healthy: %v\n%s", err, raw)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func assertCoordinatorRefusesUncagedStart(t *testing.T, bin string) {
	t.Helper()
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin)
	cmd.Env = append(isolatedProcessEnv(),
		"HACKME_COORDINATOR_ADDR=127.0.0.1:0",
		"HACKME_COORDINATOR_DB="+filepath.Join(dir, "coordinator.db"),
		"HACKME_COORDINATOR_ALLOW_INSECURE=1",
		"HACKME_COORDINATOR_REQUIRE_ADMIN_TOKEN=0",
		"HACKME_HUNT_ISOLATE_STRICT=0",
		"HACKME_HUNT_ISOLATE_REQUIRE=0",
		"HACKME_HUNT_BUILD_SANDBOX=0",
	)
	out, err := cmd.CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		t.Fatalf("coordinator stayed up without a working Hunt cage:\n%s", out)
	}
	if err == nil {
		t.Fatalf("coordinator exited 0 without a working Hunt cage:\n%s", out)
	}
	if !strings.Contains(string(out), "working bwrap cage") {
		t.Fatalf("coordinator must refuse uncaged Hunt start even with desk opt-out, got:\n%s", out)
	}
}

func isolatedProcessEnv() []string {
	out := make([]string, 0, len(os.Environ()))
	for _, item := range os.Environ() {
		key, _, _ := strings.Cut(item, "=")
		if strings.HasPrefix(key, "HACKME_") {
			continue
		}
		out = append(out, item)
	}
	return out
}

func assertDistinctChainAccounts(t *testing.T, db *sql.DB, short, long string) {
	t.Helper()
	if short == long || !chain.IsLongAddress(long) || chain.IsLongAddress(short) {
		t.Fatalf("short %q long %q", short, long)
	}
	var shortBal, longBal uint64
	if err := db.QueryRow(`SELECT COALESCE(balance_units,0) FROM accounts WHERE address=?`, short).Scan(&shortBal); err != nil {
		t.Fatalf("short account %s: %v", short, err)
	}
	err := db.QueryRow(`SELECT COALESCE(balance_units,0) FROM accounts WHERE address=?`, long).Scan(&longBal)
	if err != nil && err != sql.ErrNoRows {
		t.Fatalf("long account %s: %v", long, err)
	}
	var merged int
	if err := db.QueryRow(`SELECT COUNT(*) FROM accounts WHERE address=? OR address=?`, short, long).Scan(&merged); err != nil {
		t.Fatal(err)
	}
	if merged > 2 {
		t.Fatal("short and long accounts were merged")
	}
}

func coordinatorOwnerRef(t *testing.T, fuzzDB, campaignID string) string {
	t.Helper()
	db, err := sql.Open("sqlite", fuzzDB)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	deadline := time.Now().Add(8 * time.Second)
	for {
		var owner string
		err := db.QueryRow(`SELECT owner_ref FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&owner)
		if err == nil {
			return strings.TrimSpace(owner)
		}
		if time.Now().After(deadline) {
			t.Fatalf("coordinator campaign %s: %v", campaignID, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func appendLocalPoH(t *testing.T, a *app) {
	t.Helper()
	ctx := context.Background()
	mod, err := a.chain.PoHTargetMod(ctx)
	if err != nil {
		t.Fatal(err)
	}
	height, _, err := a.chain.Tip(ctx)
	if err != nil {
		t.Fatal(err)
	}
	nonce, eval := firstLocalPoHHit(t, mod)
	miner, _, err := a.chain.Wallet(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.chain.AppendPoHBlock(ctx, miner, nonce, eval, chain.BaseRewardForBlockIndex(height+1), mod, ""); err != nil {
		t.Fatal(err)
	}
}

func firstLocalPoHHit(t *testing.T, mod uint64) (uint64, uint64) {
	t.Helper()
	for n := uint64(0); n < 50_000_000; n++ {
		ev := chain.PohEval(n)
		if mod > 0 && ev%mod == 0 {
			return n, ev
		}
	}
	t.Fatal("no poh hit")
	return 0, 0
}

func TestOrdersPoolCoordinatorRefusesPrefixOnlyLongDig(t *testing.T) {
	a, _ := newWalletTestApp(t)
	t.Setenv("HACKME_ORDERS_PUBLISH_TOKEN", "local-long-publish-token-aaaaaaaa")
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "1")
	t.Setenv("HACKME_ORDERS_PREPAID_HUB_SECRET", "local-long-prepaid-hub-secret-bbbb")
	long := a.signer.LongAddress()
	seedPrepaid(t, a, long, 20)
	flip := "0"
	if long[len(long)-1] == '0' {
		flip = "1"
	}
	near := long[:len(long)-1] + flip
	raw, _ := json.Marshal(map[string]any{
		"title": "forged-long", "dig_preset": "scan_smoke", "budget_hmc": 1.0, "budget_runs": 64,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/orders/pool/dig", bytes.NewReader(raw))
	req.Header.Set("X-Hackme-Admin-Token", "local-long-publish-token-aaaaaaaa")
	req.Header.Set("X-Hackme-Orders-Owner-Ref", near)
	pub, sig, nonce, ts, err := a.signOrdersPoolOwnerProofV2(near, http.MethodPost, "/api/orders/pool/dig")
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Hackme-Orders-Owner-PubKey", pub)
	req.Header.Set("X-Hackme-Orders-Owner-Sig", sig)
	req.Header.Set("X-Hackme-Orders-Owner-Ts", strconv.FormatInt(ts, 10))
	req.Header.Set(ordersPoolOwnerNonceHeader, nonce)
	rec := httptest.NewRecorder()
	a.handleOrdersPoolAPI(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("prefix-only dig: want 401, got %d %s", rec.Code, rec.Body.String())
	}
	if prepaidHMC(t, a, long) < 19.9 {
		t.Fatal("forged dig spent prepaid")
	}
}
