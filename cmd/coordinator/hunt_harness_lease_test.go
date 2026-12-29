package main

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"hackme/internal/hunt"
	"hackme/internal/poolfuzz"
	"hackme/internal/store"
)

var huntHarnessTestPub ed25519.PublicKey
var huntHarnessTestPriv ed25519.PrivateKey

func huntLeaseMux(t *testing.T) (*http.ServeMux, *poolfuzz.Service) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "hunt-lease.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	pf := &poolfuzz.Service{DB: db}
	if huntHarnessTestPriv == nil {
		huntHarnessTestPub, huntHarnessTestPriv, err = ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	wm := &workManager{
		hybridSignerEnabled:  true,
		hybridSignerStrict:   true,
		claimRequirePubKey:   true,
		claimPerMin:          60,
		submitPerMin:         60,
		acceptedSubmitNonces: make(map[string]struct{}),
		signedSubmitNonceMax: make(map[string]uint64),
		abuse:                make(map[string]workerAbuseState),
		ipAbuse:              make(map[string]workerAbuseState),
		worker:               map[string]workerPayoutStat{},
		dropReasonCount:      make(map[string]uint64),
	}
	wm.notePayoutLock("lease-worker", signerAddr(huntHarnessTestPub))
	mux := http.NewServeMux()
	addFuzzPoolRoutes(mux, "admin-tok", "worker-tok", "publish-tok", false, wm, pf)
	return mux, pf
}

func signHuntHarnessGET(t *testing.T, req *http.Request, workerID, campaignID string, itemID int64, hash string) {
	t.Helper()
	if huntHarnessTestPriv == nil {
		t.Fatal("harness test key missing")
	}
	nonce := uint64(time.Now().UnixNano())
	signBody := poolfuzz.CanonicalCorpusBytes(poolfuzz.CorpusSignPayload{
		Route: "hunt_harness", WorkerID: workerID, CampaignID: campaignID, ItemID: itemID,
		CorpusNonce: nonce, PayloadSHA256: poolfuzz.CorpusPayloadSHA256(poolfuzz.HarnessFetchSignBody{
			HarnessHash: strings.ToLower(strings.TrimSpace(hash)),
		}),
	})
	req.Header.Set("X-Hackme-Miner-Pubkey", hex.EncodeToString(huntHarnessTestPub))
	req.Header.Set("X-Hackme-Miner-Address", signerAddr(huntHarnessTestPub))
	req.Header.Set("X-Hackme-Miner-Sig", hex.EncodeToString(ed25519.Sign(huntHarnessTestPriv, signBody)))
	req.Header.Set("X-Hackme-Miner-Sig-Alg", "ed25519")
	req.Header.Set("X-Hackme-Harness-Nonce", strconv.FormatUint(nonce, 10))
}

func seedLeasedHuntHarness(t *testing.T, pf *poolfuzz.Service, campaignID, workerID, hash string, blob []byte) poolfuzz.ClaimedWork {
	t.Helper()
	ctx := context.Background()
	hunt.SetHarnessObjectDir("")
	t.Cleanup(func() { hunt.SetHarnessObjectDir("") })
	cfg := map[string]any{
		"pool_distributed":     true,
		"work_kind":            "hunt_shard",
		"campaign_type":        "hunt",
		"hunt_source":          "catalog",
		"upstream_target_id":   "jsmn",
		"harness_hash":         hash,
		"iterations_per_shard": 2,
		"max_input_bytes":      256,
		"depth_tier":           "oss_cve",
		"check_semantics":      "native_crash",
		"hunt_pin_path":        "/var/lib/hackme/hunt-repos/should-not-claim",
		"hunt_git_url":         "https://git.example.invalid/should-not-claim.git",
		"hunt_source_rel":      "fuzz/should-not-claim.c",
	}
	if err := pf.RegisterCampaign(ctx, poolfuzz.Campaign{
		ID: campaignID, CampaignType: "hunt", Status: "running", BudgetRuns: 1, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	if err := hunt.PutHarnessArtifact(ctx, pf.DB, hash, blob, "catalog"); err != nil {
		t.Fatal(err)
	}
	_ = pf.EnsureWorkItems(ctx, campaignID, time.Now().Unix())
	work, ok, err := pf.Claim(ctx, workerID, time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("expected hunt claim")
	}
	return work
}

func TestHuntHarnessGetRequiresActiveLease(t *testing.T) {
	mux, pf := huntLeaseMux(t)
	hash := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	blob := []byte("leased-catalog-harness")
	work := seedLeasedHuntHarness(t, pf, "hunt-lease-camp", "lease-worker", hash, blob)

	unauth := httptest.NewRequest(http.MethodGet, "/api/fuzz/pool/hunt/harness/"+hash, nil)
	unauthRec := httptest.NewRecorder()
	mux.ServeHTTP(unauthRec, unauth)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth want 401 got %d", unauthRec.Code)
	}

	noLease := httptest.NewRequest(http.MethodGet, "/api/fuzz/pool/hunt/harness/"+hash, nil)
	noLease.Header.Set("X-Hackme-Worker-Token", "worker-tok")
	noLeaseRec := httptest.NewRecorder()
	mux.ServeHTTP(noLeaseRec, noLease)
	if noLeaseRec.Code != http.StatusForbidden {
		t.Fatalf("worker GET without lease want 403 got %d %s", noLeaseRec.Code, noLeaseRec.Body.String())
	}

	okURL := poolfuzz.LeaseBoundHarnessFetchURL("/api/fuzz/pool/hunt/harness/"+hash, work.CampaignID, "lease-worker", work.ItemID)
	unsigned := httptest.NewRequest(http.MethodGet, okURL, nil)
	unsigned.Header.Set("X-Hackme-Worker-Token", "worker-tok")
	unsignedRec := httptest.NewRecorder()
	mux.ServeHTTP(unsignedRec, unsigned)
	if unsignedRec.Code != http.StatusForbidden {
		t.Fatalf("unsigned worker-token lease URL want 403 got %d %s", unsignedRec.Code, unsignedRec.Body.String())
	}
	if unsignedRec.Body.String() == string(blob) {
		t.Fatal("unsigned worker-token lease URL must not return harness bytes")
	}

	okReq := httptest.NewRequest(http.MethodGet, okURL, nil)
	okReq.Header.Set("X-Hackme-Worker-Token", "worker-tok")
	signHuntHarnessGET(t, okReq, "lease-worker", work.CampaignID, work.ItemID, hash)
	okRec := httptest.NewRecorder()
	mux.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK || okRec.Body.String() != string(blob) {
		t.Fatalf("leased worker GET want 200 body, got %d %s", okRec.Code, okRec.Body.String())
	}
	if cc := okRec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("leased harness Cache-Control=%q", cc)
	}

	wrongHash := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if err := hunt.PutHarnessArtifact(context.Background(), pf.DB, wrongHash, []byte("other-harness"), "catalog"); err != nil {
		t.Fatal(err)
	}
	wrongURL := poolfuzz.LeaseBoundHarnessFetchURL("/api/fuzz/pool/hunt/harness/"+wrongHash, work.CampaignID, "lease-worker", work.ItemID)
	wrongReq := httptest.NewRequest(http.MethodGet, wrongURL, nil)
	wrongReq.Header.Set("X-Hackme-Worker-Token", "worker-tok")
	signHuntHarnessGET(t, wrongReq, "lease-worker", work.CampaignID, work.ItemID, wrongHash)
	wrongRec := httptest.NewRecorder()
	mux.ServeHTTP(wrongRec, wrongReq)
	if wrongRec.Code != http.StatusForbidden {
		t.Fatalf("wrong hash want 403 got %d %s", wrongRec.Code, wrongRec.Body.String())
	}

	if _, err := pf.DB.Exec(`UPDATE fuzz_work_items SET lease_until=? WHERE campaign_id=? AND id=?`,
		time.Now().Unix()-5, work.CampaignID, work.ItemID); err != nil {
		t.Fatal(err)
	}
	expReq := httptest.NewRequest(http.MethodGet, okURL, nil)
	expReq.Header.Set("X-Hackme-Worker-Token", "worker-tok")
	signHuntHarnessGET(t, expReq, "lease-worker", work.CampaignID, work.ItemID, hash)
	expRec := httptest.NewRecorder()
	mux.ServeHTTP(expRec, expReq)
	if expRec.Code != http.StatusForbidden {
		t.Fatalf("expired lease want 403 got %d", expRec.Code)
	}

	admin := httptest.NewRequest(http.MethodGet, "/api/fuzz/pool/hunt/harness/"+hash, nil)
	admin.Header.Set("X-Hackme-Admin-Token", "admin-tok")
	adminRec := httptest.NewRecorder()
	mux.ServeHTTP(adminRec, admin)
	if adminRec.Code != http.StatusOK || adminRec.Body.String() != string(blob) {
		t.Fatalf("admin operator read want 200, got %d", adminRec.Code)
	}

	trav := httptest.NewRequest(http.MethodGet, "/api/fuzz/pool/hunt/harness/../../etc/passwd", nil)
	trav.Header.Set("X-Hackme-Worker-Token", "worker-tok")
	travRec := httptest.NewRecorder()
	mux.ServeHTTP(travRec, trav)
	if travRec.Code == http.StatusOK {
		t.Fatalf("hash traversal must not return bytes")
	}
}

func TestHuntHarnessGetRejectsForeignKey(t *testing.T) {
	mux, pf := huntLeaseMux(t)
	hash := "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
	blob := []byte("leased-foreign-key")
	work := seedLeasedHuntHarness(t, pf, "hunt-lease-foreign", "lease-worker", hash, blob)
	otherPub, otherPriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	okURL := poolfuzz.LeaseBoundHarnessFetchURL("/api/fuzz/pool/hunt/harness/"+hash, work.CampaignID, "lease-worker", work.ItemID)
	req := httptest.NewRequest(http.MethodGet, okURL, nil)
	req.Header.Set("X-Hackme-Worker-Token", "worker-tok")
	nonce := uint64(time.Now().UnixNano())
	signBody := poolfuzz.CanonicalCorpusBytes(poolfuzz.CorpusSignPayload{
		Route: "hunt_harness", WorkerID: "lease-worker", CampaignID: work.CampaignID, ItemID: work.ItemID,
		CorpusNonce: nonce, PayloadSHA256: poolfuzz.CorpusPayloadSHA256(poolfuzz.HarnessFetchSignBody{HarnessHash: hash}),
	})
	req.Header.Set("X-Hackme-Miner-Pubkey", hex.EncodeToString(otherPub))
	req.Header.Set("X-Hackme-Miner-Address", signerAddr(otherPub))
	req.Header.Set("X-Hackme-Miner-Sig", hex.EncodeToString(ed25519.Sign(otherPriv, signBody)))
	req.Header.Set("X-Hackme-Miner-Sig-Alg", "ed25519")
	req.Header.Set("X-Hackme-Harness-Nonce", strconv.FormatUint(nonce, 10))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("foreign key want 403 got %d %s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() == string(blob) {
		t.Fatal("foreign key must not return harness bytes")
	}
}

func TestHuntClaimJSONOmitsRepoPaths(t *testing.T) {
	_, pf := huntLeaseMux(t)
	hash := "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	work := seedLeasedHuntHarness(t, pf, "hunt-claim-json", "claim-worker", hash, []byte("claim-harness"))
	payload := fuzzClaimPayload("claim-worker", work)
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	for _, leak := range []string{"hunt_pin_path", "hunt_git_url", "hunt_source_rel", "hunt_inventory_root", "hunt_inventory_path", "should-not-claim", "git.example.invalid"} {
		if strings.Contains(body, leak) {
			t.Fatalf("claim JSON leaked %q: %s", leak, body)
		}
	}
	fetch, _ := payload["harness_fetch_url"].(string)
	if !strings.Contains(fetch, "campaign_id=hunt-claim-json") || !strings.Contains(fetch, "worker_id=claim-worker") {
		t.Fatalf("claim fetch URL missing lease bind: %q", fetch)
	}
	if payload["harness_hash"] != hash {
		t.Fatalf("harness_hash=%v", payload["harness_hash"])
	}
}
