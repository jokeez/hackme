package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"hackme/internal/chain"
	"hackme/internal/poolfuzz"
)

func chainLongFromPub(pub ed25519.PublicKey) (string, error) {
	return chain.LongAddressFromPubKeyHex(hex.EncodeToString(pub))
}

func TestCorpusRoutesRequireProofOfPossession(t *testing.T) {
	mux, _, id, itemID := corpusDeltaMux(t)
	unsigned := []struct {
		path string
		body map[string]any
	}{
		{"/api/fuzz/work/corpus_delta", map[string]any{
			"worker_id": "w1", "campaign_id": id, "item_id": itemID, "namespace": "research:jsmn",
		}},
		{"/api/fuzz/work/catalog_publish", map[string]any{
			"worker_id": "w1", "campaign_id": id, "item_id": itemID,
		}},
		{"/api/fuzz/work/catalog_seeds", map[string]any{
			"worker_id": "w1", "campaign_id": id, "item_id": itemID,
		}},
		{"/api/fuzz/work/corpus_snapshot", map[string]any{
			"worker_id": "w1", "campaign_id": id, "item_id": itemID,
		}},
	}
	for _, tc := range unsigned {
		body, _ := json.Marshal(tc.body)
		req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Hackme-Admin-Token", "worker-tok")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s unsigned want 403, got %d %s", tc.path, rec.Code, rec.Body.String())
		}
		if bytes.Contains(rec.Body.Bytes(), []byte("active lease")) || bytes.Contains(rec.Body.Bytes(), []byte("requires active lease")) {
			t.Fatalf("%s unsigned must not reveal lease state: %s", tc.path, rec.Body.String())
		}
	}

	signedOK := []struct {
		path    string
		route   string
		body    map[string]any
		payload any
	}{
		{"/api/fuzz/work/corpus_snapshot", "corpus_snapshot", map[string]any{
			"worker_id": "w1", "campaign_id": id, "item_id": itemID,
		}, poolfuzz.CorpusSnapshotSignBody{}},
		{"/api/fuzz/work/catalog_seeds", "catalog_seeds", map[string]any{
			"worker_id": "w1", "campaign_id": id, "item_id": itemID,
		}, poolfuzz.CatalogSeedsSignBody{}},
		{"/api/fuzz/work/catalog_publish", "catalog_publish", map[string]any{
			"worker_id": "w1", "campaign_id": id, "item_id": itemID,
			"seeds": []map[string]string{},
		}, poolfuzz.CatalogPublishSignBody{Seeds: []poolfuzz.CatalogPublishSeedSign{}}},
	}
	for _, tc := range signedOK {
		signCorpusTestBody(tc.route, tc.body, tc.payload)
		body, _ := json.Marshal(tc.body)
		req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Hackme-Admin-Token", "worker-tok")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s signed lease want 200, got %d %s", tc.path, rec.Code, rec.Body.String())
		}
	}
}

func TestCorpusPoPBindsPayloadAndRejectsReplay(t *testing.T) {
	mux, _, id, itemID := corpusDeltaMux(t)
	snap := map[string]any{"worker_id": "w1", "campaign_id": id, "item_id": itemID}
	signCorpusTestBody("corpus_snapshot", snap, poolfuzz.CorpusSnapshotSignBody{})
	body, _ := json.Marshal(snap)
	req := httptest.NewRequest(http.MethodPost, "/api/fuzz/work/corpus_snapshot", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", "worker-tok")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("first signed snapshot want 200, got %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "/api/fuzz/work/corpus_snapshot", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", "worker-tok")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("replayed corpus nonce want 403, got %d %s", rec.Code, rec.Body.String())
	}

	tampered := map[string]any{"worker_id": "w1", "campaign_id": id, "item_id": itemID, "have_gen": "g1"}
	signCorpusTestBody("catalog_seeds", tampered, poolfuzz.CatalogSeedsSignBody{})
	tampered["have_gen"] = "g2"
	body, _ = json.Marshal(tampered)
	req = httptest.NewRequest(http.MethodPost, "/api/fuzz/work/catalog_seeds", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", "worker-tok")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("payload-tampered catalog_seeds want 403, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestCorpusPoPRejectsForeignKeyForLockedWorker(t *testing.T) {
	mux, _, id, itemID := corpusDeltaMux(t)
	otherPub, otherPriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	nonce := uint64(99)
	signBody := poolfuzz.CanonicalCorpusBytes(poolfuzz.CorpusSignPayload{
		Route: "corpus_snapshot", WorkerID: "w1", CampaignID: id, ItemID: itemID,
		CorpusNonce: nonce, PayloadSHA256: poolfuzz.CorpusPayloadSHA256(poolfuzz.CorpusSnapshotSignBody{}),
	})
	body, _ := json.Marshal(map[string]any{
		"worker_id": "w1", "campaign_id": id, "item_id": itemID,
		"miner_pubkey":  hex.EncodeToString(otherPub),
		"miner_address": signerAddr(otherPub),
		"miner_sig":     hex.EncodeToString(ed25519.Sign(otherPriv, signBody)),
		"miner_sig_alg": "ed25519",
		"corpus_nonce":  nonce,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/fuzz/work/corpus_snapshot", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", "worker-tok")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("foreign key for locked worker want 403, got %d %s", rec.Code, rec.Body.String())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("active lease")) {
		t.Fatalf("foreign key must fail before lease lookup: %s", rec.Body.String())
	}
}

func TestCorpusNonceReservedBeforeSideEffect(t *testing.T) {
	mux, _, id, itemID := corpusDeltaMux(t)
	snap := map[string]any{"worker_id": "w1", "campaign_id": id, "item_id": itemID}
	signCorpusTestBody("corpus_snapshot", snap, poolfuzz.CorpusSnapshotSignBody{})
	body, _ := json.Marshal(snap)

	var okCount, forbidCount atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, "/api/fuzz/work/corpus_snapshot", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Hackme-Admin-Token", "worker-tok")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			switch rec.Code {
			case http.StatusOK:
				okCount.Add(1)
			case http.StatusForbidden:
				forbidCount.Add(1)
			default:
				t.Errorf("unexpected status %d %s", rec.Code, rec.Body.String())
			}
		}()
	}
	wg.Wait()
	if okCount.Load() != 1 {
		t.Fatalf("in-flight copies of one signed corpus request: ok=%d forbidden=%d, want exactly one success", okCount.Load(), forbidCount.Load())
	}
}

func TestCorpusHybridOffFailsClosedWithoutMinerAddress(t *testing.T) {
	_, pf, id, itemID := corpusDeltaMux(t)
	wm := &workManager{
		hybridSignerEnabled:  false,
		claimRequirePubKey:   false,
		acceptedSubmitNonces: make(map[string]struct{}),
		signedSubmitNonceMax: make(map[string]uint64),
		abuse:                make(map[string]workerAbuseState),
		ipAbuse:              make(map[string]workerAbuseState),
		worker:               map[string]workerPayoutStat{},
		dropReasonCount:      make(map[string]uint64),
	}
	off := http.NewServeMux()
	addFuzzPoolRoutes(off, "admin-tok", "worker-tok", "", false, wm, pf)
	addCorpusDeltaRoute(off, "admin-tok", "worker-tok", false, wm, pf)

	body, _ := json.Marshal(map[string]any{"worker_id": "w1", "campaign_id": id, "item_id": itemID})
	req := httptest.NewRequest(http.MethodPost, "/api/fuzz/work/corpus_snapshot", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", "worker-tok")
	rec := httptest.NewRecorder()
	off.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("hybrid-off unsigned corpus want 403, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestCorpusPoPAcceptsSameKeyLongSibling(t *testing.T) {
	mux, _, id, itemID := corpusDeltaMux(t)
	longAddr, err := chainLongFromPub(corpusTestPub)
	if err != nil {
		t.Fatal(err)
	}
	snap := map[string]any{
		"worker_id": "w1", "campaign_id": id, "item_id": itemID,
		"miner_address": longAddr,
	}
	signCorpusTestBody("corpus_snapshot", snap, poolfuzz.CorpusSnapshotSignBody{})
	snap["miner_address"] = longAddr
	body, _ := json.Marshal(snap)
	req := httptest.NewRequest(http.MethodPost, "/api/fuzz/work/corpus_snapshot", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", "worker-tok")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("same-key long sibling must not lock out corpus snapshot: %d %s", rec.Code, rec.Body.String())
	}
}

func TestCorpusAdminTokenMaySkipPoPWorkerTokenMayNot(t *testing.T) {
	mux, _, id, itemID := corpusDeltaMux(t)
	body, _ := json.Marshal(map[string]any{"worker_id": "w1", "campaign_id": id, "item_id": itemID})

	worker := httptest.NewRequest(http.MethodPost, "/api/fuzz/work/corpus_snapshot", bytes.NewReader(body))
	worker.Header.Set("Content-Type", "application/json")
	worker.Header.Set("X-Hackme-Admin-Token", "worker-tok")
	workerRec := httptest.NewRecorder()
	mux.ServeHTTP(workerRec, worker)
	if workerRec.Code != http.StatusForbidden {
		t.Fatalf("worker token must not skip corpus PoP, got %d %s", workerRec.Code, workerRec.Body.String())
	}

	admin := httptest.NewRequest(http.MethodPost, "/api/fuzz/work/corpus_snapshot", bytes.NewReader(body))
	admin.Header.Set("Content-Type", "application/json")
	admin.Header.Set("X-Hackme-Admin-Token", "admin-tok")
	adminRec := httptest.NewRecorder()
	mux.ServeHTTP(adminRec, admin)
	if adminRec.Code != http.StatusOK {
		t.Fatalf("admin token corpus skip want 200, got %d %s", adminRec.Code, adminRec.Body.String())
	}
}
