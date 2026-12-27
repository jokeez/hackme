package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hackme/internal/poolfuzz"
	"hackme/internal/store"
)

var corpusTestPriv ed25519.PrivateKey
var corpusTestPub ed25519.PublicKey

func signCorpusTestBody(route string, body map[string]any, payload any) {
	if corpusTestPriv == nil {
		corpusTestPub, corpusTestPriv, _ = ed25519.GenerateKey(nil)
	}
	nonce := uint64(time.Now().UnixNano())
	workerID, _ := body["worker_id"].(string)
	campaignID, _ := body["campaign_id"].(string)
	var itemID int64
	switch x := body["item_id"].(type) {
	case int64:
		itemID = x
	case int:
		itemID = int64(x)
	case float64:
		itemID = int64(x)
	}
	signBody := poolfuzz.CanonicalCorpusBytes(poolfuzz.CorpusSignPayload{
		Route: route, WorkerID: workerID, CampaignID: campaignID, ItemID: itemID,
		CorpusNonce: nonce, PayloadSHA256: poolfuzz.CorpusPayloadSHA256(payload),
	})
	body["miner_pubkey"] = hex.EncodeToString(corpusTestPub)
	body["miner_address"] = signerAddr(corpusTestPub)
	body["miner_sig"] = hex.EncodeToString(ed25519.Sign(corpusTestPriv, signBody))
	body["miner_sig_alg"] = "ed25519"
	body["corpus_nonce"] = nonce
}

func corpusDeltaMux(t *testing.T) (*http.ServeMux, *poolfuzz.Service, string, int64) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "corpus-delta.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	pf := &poolfuzz.Service{DB: db}
	ctx := context.Background()
	cfg := map[string]any{
		"pool_distributed": true, "work_kind": "hunt_shard", "campaign_type": "hunt",
		"upstream_target_id": "jsmn", "harness_hash": "abcdef0123456789",
		"iterations_per_shard": 2, "max_input_bytes": 256,
	}
	id := "cd-camp"
	if err := pf.RegisterCampaign(ctx, poolfuzz.Campaign{
		ID: id, CampaignType: "hunt", Status: "running", BudgetRuns: 2, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	_ = pf.EnsureWorkItems(ctx, id, time.Now().Unix())
	var itemID int64
	if err := db.QueryRowContext(ctx, `SELECT id FROM fuzz_work_items WHERE campaign_id=? LIMIT 1`, id).Scan(&itemID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	_, _ = db.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='leased', lease_owner=?, lease_until=?, updated_at=? WHERE id=?`,
		"w1", now+120, now, itemID)

	if corpusTestPriv == nil {
		corpusTestPub, corpusTestPriv, _ = ed25519.GenerateKey(nil)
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
	wm.notePayoutLock("w1", signerAddr(corpusTestPub))
	mux := http.NewServeMux()
	addFuzzPoolRoutes(mux, "admin-tok", "worker-tok", "", false, wm, pf)
	addCorpusDeltaRoute(mux, "admin-tok", "worker-tok", false, wm, pf)
	return mux, pf, id, itemID
}

func TestCatalogSeedsRequireAuthAndLease(t *testing.T) {
	mux, _, id, itemID := corpusDeltaMux(t)
	body, _ := json.Marshal(map[string]any{
		"worker_id": "w1", "campaign_id": id, "item_id": itemID,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/fuzz/work/catalog_seeds", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", rec.Code)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/fuzz/work/catalog_seeds", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", "worker-tok")
	foreign := map[string]any{
		"worker_id": "w2", "campaign_id": id, "item_id": itemID,
	}
	signCorpusTestBody("catalog_seeds", foreign, poolfuzz.CatalogSeedsSignBody{})
	body, _ = json.Marshal(foreign)
	req = httptest.NewRequest(http.MethodPost, "/api/fuzz/work/catalog_seeds", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", "worker-tok")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("want 403, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestCatalogPublishRequiresAuthAndLease(t *testing.T) {
	mux, _, id, itemID := corpusDeltaMux(t)
	body, _ := json.Marshal(map[string]any{
		"worker_id": "w1", "campaign_id": id, "item_id": itemID,
		"seeds": []map[string]string{
			{"input_bytes": base64.StdEncoding.EncodeToString([]byte("grown-mid-wall"))},
		},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/fuzz/work/catalog_publish", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", rec.Code)
	}
	foreign := map[string]any{
		"worker_id": "w2", "campaign_id": id, "item_id": itemID,
		"seeds": []map[string]string{
			{"input_bytes": base64.StdEncoding.EncodeToString([]byte("grown-mid-wall"))},
		},
	}
	signCorpusTestBody("catalog_publish", foreign, poolfuzz.CatalogPublishSignBody{
		Seeds: []poolfuzz.CatalogPublishSeedSign{{InputBytes: base64.StdEncoding.EncodeToString([]byte("grown-mid-wall"))}},
	})
	body, _ = json.Marshal(foreign)
	req = httptest.NewRequest(http.MethodPost, "/api/fuzz/work/catalog_publish", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", "worker-tok")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("want 403, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestCorpusDeltaUnauthenticatedRejected(t *testing.T) {
	mux, _, id, itemID := corpusDeltaMux(t)
	body, _ := json.Marshal(map[string]any{
		"worker_id": "w1", "campaign_id": id, "item_id": itemID,
		"namespace": "research:jsmn",
		"seeds":     []map[string]any{{"input_bytes": base64.StdEncoding.EncodeToString([]byte("x"))}},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/fuzz/work/corpus_delta", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", rec.Code)
	}
}

func TestCorpusDeltaWorkerTokenAcceptedWithLease(t *testing.T) {
	mux, pf, id, itemID := corpusDeltaMux(t)
	seedB64 := base64.StdEncoding.EncodeToString([]byte("new-seed"))
	payload := map[string]any{
		"worker_id": "w1", "campaign_id": id, "item_id": itemID,
		"namespace": "research:jsmn",
		"seeds": []map[string]any{{
			"input_bytes": seedB64,
			"energy":      2,
		}},
	}
	signCorpusTestBody("corpus_delta", payload, poolfuzz.CorpusDeltaSignBody{
		Namespace: "research:jsmn",
		Seeds:     []poolfuzz.CorpusDeltaSeedSign{{InputBytes: seedB64, Energy: 2}},
		Crashes:   []string{},
	})
	body, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, "/api/fuzz/work/corpus_delta", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", "worker-tok")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	seeds, err := pf.ListNamespaceCorpus(context.Background(), "research:jsmn", 16)
	if err != nil || len(seeds) < 1 {
		t.Fatalf("seeds=%d err=%v", len(seeds), err)
	}
}

func TestCorpusDeltaRejectsPackNamespaceInject(t *testing.T) {
	mux, _, id, itemID := corpusDeltaMux(t)
	seedB64 := base64.StdEncoding.EncodeToString([]byte("evil"))
	payload := map[string]any{
		"worker_id": "w1", "campaign_id": id, "item_id": itemID,
		"namespace": "pack:secrets",
		"seeds":     []map[string]any{{"input_bytes": seedB64}},
	}
	signCorpusTestBody("corpus_delta", payload, poolfuzz.CorpusDeltaSignBody{
		Namespace: "pack:secrets",
		Seeds:     []poolfuzz.CorpusDeltaSeedSign{{InputBytes: seedB64}},
		Crashes:   []string{},
	})
	body, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, "/api/fuzz/work/corpus_delta", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", "worker-tok")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code == http.StatusOK {
		t.Fatal("pack namespace inject must fail")
	}
}

func TestCorpusDeltaOversizedBodyRejectedAsTooLarge(t *testing.T) {
	mux, _, _, _ := corpusDeltaMux(t)
	body := append([]byte(`{"worker_id":"w1","pad":"`), bytes.Repeat([]byte("a"), poolfuzz.MaxCorpusDeltaBodyBytes)...)
	body = append(body, '"', '}')
	req := httptest.NewRequest(http.MethodPost, "/api/fuzz/work/corpus_delta", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", "worker-tok")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized corpus_delta want 413, got %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "corpus_delta_too_large") {
		t.Fatalf("body=%s", rec.Body.String())
	}
}

func TestCorpusDeltaDecodeClassOmitsRequestLiteral(t *testing.T) {
	err := json.Unmarshal([]byte(`{"n":18446744073709551616}`), &struct {
		N uint64 `json:"n"`
	}{})
	if err == nil {
		t.Fatal("expected type error")
	}
	if strings.Contains(err.Error(), "18446744073709551616") && corpusDeltaDecodeClass(err) != "type" {
		t.Fatalf("class=%s err=%v", corpusDeltaDecodeClass(err), err)
	}
	if corpusDeltaDecodeClass(err) != "type" {
		t.Fatalf("class=%s", corpusDeltaDecodeClass(err))
	}
	if strings.Contains(corpusDeltaDecodeClass(err), "18446744073709551616") {
		t.Fatal("decode class echoed the request literal")
	}
}

func TestCorpusDeltaTruncatedJSONStaysBadRequest(t *testing.T) {
	mux, _, _, _ := corpusDeltaMux(t)
	req := httptest.NewRequest(http.MethodPost, "/api/fuzz/work/corpus_delta", bytes.NewReader([]byte(`{"worker_id":"w1"`)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", "worker-tok")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("truncated corpus_delta want 400, got %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "invalid json") {
		t.Fatalf("body=%s", rec.Body.String())
	}
}

func TestCorpusDeltaForeignLeaseForbidden(t *testing.T) {
	mux, _, id, itemID := corpusDeltaMux(t)
	seedB64 := base64.StdEncoding.EncodeToString([]byte("x"))
	payload := map[string]any{
		"worker_id": "attacker", "campaign_id": id, "item_id": itemID,
		"namespace": "research:jsmn",
		"seeds":     []map[string]any{{"input_bytes": seedB64}},
	}
	signCorpusTestBody("corpus_delta", payload, poolfuzz.CorpusDeltaSignBody{
		Namespace: "research:jsmn",
		Seeds:     []poolfuzz.CorpusDeltaSeedSign{{InputBytes: seedB64}},
		Crashes:   []string{},
	})
	body, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, "/api/fuzz/work/corpus_delta", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", "worker-tok")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("want 403, got %d body=%s", rec.Code, rec.Body.String())
	}
}
