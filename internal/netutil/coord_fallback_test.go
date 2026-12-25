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

func TestCanonicalPublicCoordinatorURLIgnoresCallerPathAndPort(t *testing.T) {
	if got := canonicalPublicCoordinatorURL("https://hackme.tech:8443/evil?x=1"); got != "https://hackme.tech/pool/coordinator" {
		t.Fatalf("apex probe = %q", got)
	}
	if got := canonicalPublicCoordinatorURL("http://www.hackme.tech/other"); got != "https://www.hackme.tech/pool/coordinator" {
		t.Fatalf("www probe = %q", got)
	}
	if canonicalPublicCoordinatorURL("https://hackme.tech.example/pool/coordinator") != "" {
		t.Fatal("lookalike host must not become a probe target")
	}
	if _, ok := claimProbeBase("https://169.254.169.254/"); ok {
		t.Fatal("metadata host must not be probed")
	}
	if base, ok := claimProbeBase("http://127.0.0.1:18081/coord"); !ok || base != "http://127.0.0.1:18081" {
		t.Fatalf("loopback probe = %q ok=%v", base, ok)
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

func TestClaimErrorShouldFallback(t *testing.T) {
	if ClaimErrorShouldFallback(nil) {
		t.Fatal("nil error must stay")
	}
	if ClaimErrorShouldFallback(errString("HTTP 429 no_fuzz_work")) {
		t.Fatal("429 must stay on the current coordinator")
	}
	if ClaimErrorShouldFallback(errString("HTTP 401 unauthorized")) {
		t.Fatal("401 must stay on the current coordinator")
	}
	if ClaimErrorShouldFallback(errString("HTTP 403 claim_pubkey_required")) {
		t.Fatal("coordinator 403 must stay on the current coordinator")
	}
	if !ClaimErrorShouldFallback(errString("HTTP 403 error code: 1010")) {
		t.Fatal("cloudflare 1010 must fall back")
	}
	if !ClaimErrorShouldFallback(errString("HTTP 403 403 Forbidden")) {
		t.Fatal("nginx 403 Forbidden must fall back")
	}
	if !ClaimErrorShouldFallback(errString("HTTP 403 HTML error page")) {
		t.Fatal("an HTML claim deny page must fall back")
	}
	if !ClaimErrorShouldFallback(errString("HTTP 403 <html><head><title>403 Forbidden</title></head></html>")) {
		t.Fatal("nginx HTML 403 must fall back")
	}
	if ClaimErrorShouldFallback(errString("HTTP 500 poolfuzz: hunt_engine_wall_too_short server_wall_ms=4000")) {
		t.Fatal("a coordinator Hunt reject must stay on the current coordinator")
	}
	if !ClaimErrorShouldFallback(errString("HTTP 500 Internal Server Error")) {
		t.Fatal("an unexplained 500 must fall back")
	}
	if !ClaimErrorShouldFallback(errString("HTTP 520 cloudflare")) {
		t.Fatal("520 must fall back")
	}
	if !ClaimErrorShouldFallback(errString("HTTP 521 origin down")) {
		t.Fatal("521 must fall back")
	}
	if !ClaimErrorShouldFallback(&timeoutError{}) {
		t.Fatal("transport timeout must fall back")
	}
	if ClaimErrorShouldFallback(errString("no_fuzz_work")) {
		t.Fatal("no_fuzz_work must stay on the current coordinator")
	}
	if ClaimErrorShouldFallback(errString("hunt_capability_required")) {
		t.Fatal("hunt_capability_required must stay on the current coordinator")
	}
	if ClaimErrorShouldFallback(errString("ghs_priority_defer")) {
		t.Fatal("ghs_priority_defer must stay on the current coordinator")
	}
	if ClaimErrorShouldFallback(errString("hybrid signer required but no key loaded")) {
		t.Fatal("a local signer error must not move the coordinator")
	}
}

type errString string

func (e errString) Error() string { return string(e) }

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

func TestClaimPathFinishesCloudflareBlock(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("error code: 1010\n"))
	}))
	defer srv.Close()
	if ClaimPathFinishes(srv.URL, 2*time.Second) {
		t.Fatal("cloudflare 1010 counted as a finished claim path")
	}
}

func TestClaimPathFinishesNginxHTML403(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("<html>\n<head><title>403 Forbidden</title></head>\n<body>\n<center><h1>403 Forbidden</h1></center>\n<hr><center>nginx</center>\n</body>\n</html>\n"))
	}))
	defer srv.Close()
	if ClaimPathFinishes(srv.URL, 2*time.Second) {
		t.Fatal("nginx HTML 403 counted as a finished claim path")
	}
}

func TestClaimPathFinishesTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
		http.Error(w, "late", http.StatusUnauthorized)
	}))
	defer srv.Close()
	if ClaimPathFinishes(srv.URL, 200*time.Millisecond) {
		t.Fatal("stalled claim path counted as finished")
	}
}
