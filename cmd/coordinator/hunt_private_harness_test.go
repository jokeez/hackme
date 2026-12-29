package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"hackme/internal/poolfuzz"
	"hackme/internal/store"
)

func TestPrivateRepoHarnessGetUnauthAndTraversal(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "priv-harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	pf := &poolfuzz.Service{DB: db}
	wm := &workManager{
		hybridSignerEnabled: true,
		claimRequirePubKey:  true,
		claimPerMin:         60,
		submitPerMin:        60,
		abuse:               make(map[string]workerAbuseState),
		ipAbuse:             make(map[string]workerAbuseState),
		worker:              map[string]workerPayoutStat{},
		dropReasonCount:     make(map[string]uint64),
	}
	mux := http.NewServeMux()
	addFuzzPoolRoutes(mux, "admin-tok", "worker-tok", "", false, wm, pf)

	unauth := httptest.NewRequest(http.MethodGet, "/api/fuzz/pool/hunt/harness/dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd", nil)
	unauthRec := httptest.NewRecorder()
	mux.ServeHTTP(unauthRec, unauth)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth harness GET want 401 got %d %s", unauthRec.Code, unauthRec.Body.String())
	}

	trav := httptest.NewRequest(http.MethodGet, "/api/fuzz/pool/hunt/harness/../../etc/passwd", nil)
	trav.Header.Set("X-Hackme-Worker-Token", "worker-tok")
	travRec := httptest.NewRecorder()
	mux.ServeHTTP(travRec, trav)
	if travRec.Code == http.StatusOK {
		t.Fatalf("traversal harness GET must not return bytes")
	}

	worker := httptest.NewRequest(http.MethodGet, "/api/fuzz/pool/hunt/harness/dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd", nil)
	worker.Header.Set("X-Hackme-Worker-Token", "worker-tok")
	workerRec := httptest.NewRecorder()
	mux.ServeHTTP(workerRec, worker)
	if workerRec.Code != http.StatusNotFound {
		t.Fatalf("authenticated worker missing harness want 404 got %d", workerRec.Code)
	}
}
