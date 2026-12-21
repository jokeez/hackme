package netutil

import (
	"bytes"
	"crypto/tls"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// PoolDirectCoordinatorURL is the DNS-only TLS coordinator. Stock clients can
// verify this name. Fleet cleartext stays on :18083 until a canary TLS rollout.
const PoolDirectCoordinatorURL = "https://pool-direct.hackme.tech:18443"

// PublicCFCoordinatorURL reports the proxied public coordinator fronts whose
// /health can finish while a claim POST stalls.
func PublicCFCoordinatorURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "hackme.tech" || host == "www.hackme.tech"
}

func coordinatorFallbackDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("HACKME_POOL_COORD_FALLBACK"))) {
	case "0", "off", "false", "none", "-":
		return true
	}
	return false
}

func claimPathHTTPClient(timeout time.Duration) *http.Client {
	base, ok := http.DefaultTransport.(*http.Transport)
	var tr *http.Transport
	if ok && base != nil {
		tr = base.Clone()
	} else {
		tr = &http.Transport{}
	}
	tr.ForceAttemptHTTP2 = false
	tr.TLSNextProto = map[string]func(authority string, c *tls.Conn) http.RoundTripper{}
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	} else {
		tr.TLSClientConfig = tr.TLSClientConfig.Clone()
	}
	tr.TLSClientConfig.NextProtos = []string{"http/1.1"}
	return &http.Client{
		Timeout:       timeout,
		CheckRedirect: DenyAdminTokenRedirect,
		Transport:     tr,
	}
}

// ClaimPathFinishes reports whether an unauthenticated claim POST gets any HTTP
// response. A stalled CDN accepts TCP and then returns nothing. 401 counts.
func ClaimPathFinishes(base string, timeout time.Duration) bool {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" || timeout <= 0 {
		return false
	}
	req, err := http.NewRequest(http.MethodPost, base+"/api/fuzz/work/claim_batch", bytes.NewReader([]byte(`{"worker_id":"path-probe"}`)))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := claimPathHTTPClient(timeout).Do(req)
	if err != nil {
		return false
	}
	_ = res.Body.Close()
	return res.StatusCode > 0
}

func coordinatorHealthFinishes(base string, timeout time.Duration) bool {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return false
	}
	req, err := http.NewRequest(http.MethodGet, base+"/health", nil)
	if err != nil {
		return false
	}
	res, err := claimPathHTTPClient(timeout).Do(req)
	if err != nil {
		return false
	}
	_ = res.Body.Close()
	return res.StatusCode >= 200 && res.StatusCode < 300
}

// ResolveClaimCoordinatorURL keeps a working public coordinator URL. When that
// front's claim POST does not finish and pool-direct health does, the worker
// uses pool-direct. Custom, loopback, and already-direct URLs stay unchanged.
func ResolveClaimCoordinatorURL(raw string) string {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	if raw == "" || coordinatorFallbackDisabled() || !PublicCFCoordinatorURL(raw) {
		return raw
	}
	if ClaimPathFinishes(raw, 8*time.Second) {
		return raw
	}
	if coordinatorHealthFinishes(PoolDirectCoordinatorURL, 8*time.Second) {
		return PoolDirectCoordinatorURL
	}
	return raw
}

// FallbackAfterClaimError moves a public Cloudflare coordinator to pool-direct
// after a transport failure. HTTP rejects are not transport failures.
func FallbackAfterClaimError(current string, err error) string {
	current = strings.TrimRight(strings.TrimSpace(current), "/")
	if err == nil || coordinatorFallbackDisabled() || !PublicCFCoordinatorURL(current) {
		return current
	}
	if coordinatorHealthFinishes(PoolDirectCoordinatorURL, 5*time.Second) {
		return PoolDirectCoordinatorURL
	}
	return current
}
