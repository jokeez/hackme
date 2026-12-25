package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientIPFromRemoteAddrWhenNotTrusted(t *testing.T) {
	trustClientForwardedFor = false
	req := httptest.NewRequest(http.MethodPost, "/api/work/claim", nil)
	req.RemoteAddr = "10.10.10.10:9999"
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	if got := clientIP(req); got != "10.10.10.10" {
		t.Fatalf("clientIP=%q want 10.10.10.10", got)
	}
}

func TestClientIPFromXForwardedForWhenTrusted(t *testing.T) {
	trustClientForwardedFor = true
	req := httptest.NewRequest(http.MethodPost, "/api/work/claim", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Set("X-Forwarded-For", "203.0.113.9, 10.0.0.1")
	if got := clientIP(req); got != "203.0.113.9" {
		t.Fatalf("clientIP=%q want 203.0.113.9", got)
	}
}

func TestPeerRemoteAddrUsesForwardedClient(t *testing.T) {
	trustClientForwardedFor = true
	req := httptest.NewRequest(http.MethodPost, "/api/push_work", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Set("X-Real-IP", "203.0.113.9")
	if got := peerRemoteAddr(req); got != "203.0.113.9:0" {
		t.Fatalf("peerRemoteAddr=%q", got)
	}
	if bindableWorkerIP("127.0.0.1") != "" {
		t.Fatal("loopback must not bind a worker")
	}
}

func TestClientIPPrefersXRealIPOverForgedCF(t *testing.T) {
	trustClientForwardedFor = true
	req := httptest.NewRequest(http.MethodPost, "/api/work/claim", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Set("CF-Connecting-IP", "45.142.32.81")
	req.Header.Set("X-Real-IP", "198.51.100.1")
	req.Header.Set("X-Forwarded-For", "198.51.100.1")
	if got := clientIP(req); got != "198.51.100.1" {
		t.Fatalf("clientIP=%q want 198.51.100.1 (ignore forged CF from non-CF peer)", got)
	}
}

func TestClientIPIgnoresCFConnectingIPFromLoopbackPeer(t *testing.T) {
	trustClientForwardedFor = true
	req := httptest.NewRequest(http.MethodPost, "/api/work/claim", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Set("CF-Connecting-IP", "45.142.32.81")
	// No XFF/XRI — fall back to RemoteAddr, not forged CF.
	if got := clientIP(req); got != "127.0.0.1" {
		t.Fatalf("clientIP=%q want 127.0.0.1", got)
	}
}

func TestInitClientIPTrustLoopbackAuto(t *testing.T) {
	t.Setenv("HACKME_COORDINATOR_TRUST_X_FORWARDED_FOR", "")
	t.Setenv("HACKME_TRUST_X_FORWARDED_FOR", "")
	initClientIPTrust("127.0.0.1:18081")
	if !trustClientForwardedFor {
		t.Fatal("expected auto-trust on loopback bind")
	}
	initClientIPTrust("0.0.0.0:18081")
	if trustClientForwardedFor {
		t.Fatal("expected no auto-trust on 0.0.0.0 bind")
	}
}
