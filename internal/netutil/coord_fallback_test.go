package netutil

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestPublicCFCoordinatorURL(t *testing.T) {
	if !PublicCFCoordinatorURL("https://hackme.tech/pool/coordinator") {
		t.Fatal("apex coordinator must count as the public front")
	}
	if !PublicCFCoordinatorURL("https://www.hackme.tech/pool/coordinator") {
		t.Fatal("www coordinator must count as the public front")
	}
	if PublicCFCoordinatorURL(PoolDirectCoordinatorURL) {
		t.Fatal("pool-direct must stay direct")
	}
	if PublicCFCoordinatorURL("http://127.0.0.1:18081") {
		t.Fatal("loopback must stay unchanged")
	}
}

func TestResolveClaimCoordinatorURLLeavesCustomAndDirect(t *testing.T) {
	t.Setenv("HACKME_POOL_COORD_FALLBACK", "")
	if got := ResolveClaimCoordinatorURL("http://127.0.0.1:18081"); got != "http://127.0.0.1:18081" {
		t.Fatalf("loopback rewritten to %q", got)
	}
	if got := ResolveClaimCoordinatorURL(PoolDirectCoordinatorURL); got != PoolDirectCoordinatorURL {
		t.Fatalf("pool-direct rewritten to %q", got)
	}
	t.Setenv("HACKME_POOL_COORD_FALLBACK", "0")
	if got := ResolveClaimCoordinatorURL("https://hackme.tech/pool/coordinator"); got != "https://hackme.tech/pool/coordinator" {
		t.Fatalf("disabled fallback rewritten to %q", got)
	}
}

func TestFallbackAfterClaimErrorIgnoresDirectURL(t *testing.T) {
	err := &timeoutError{}
	if got := FallbackAfterClaimError(PoolDirectCoordinatorURL, err); got != PoolDirectCoordinatorURL {
		t.Fatalf("direct URL changed to %q", got)
	}
	if got := FallbackAfterClaimError("https://hackme.tech/pool/coordinator", nil); got != "https://hackme.tech/pool/coordinator" {
		t.Fatalf("nil error changed URL to %q", got)
	}
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

func TestClaimPathFinishesOnHTTPResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/fuzz/work/claim_batch" {
			t.Errorf("path=%s", r.URL.Path)
		}
		http.Error(w, "coordinator authentication required", http.StatusUnauthorized)
	}))
	defer srv.Close()
	if !ClaimPathFinishes(srv.URL, 2*time.Second) {
		t.Fatal("401 must count as a finished claim path")
	}
}
