package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"hackme/internal/poolfuzz"
)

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
