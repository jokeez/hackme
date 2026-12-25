package netutil

import (
	"bytes"
	"crypto/tls"
	"errors"
	"io"
	"net"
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
	return canonicalPublicCoordinatorURL(raw) != ""
}

// canonicalPublicCoordinatorURL maps a public Cloudflare coordinator URL to the
// fixed probe target for that host. Scheme, port, path, and query from the
// caller are not reused, so a worker-start body cannot choose the request URL.
func canonicalPublicCoordinatorURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil {
		return ""
	}
	switch strings.ToLower(u.Hostname()) {
	case "hackme.tech":
		return "https://hackme.tech/pool/coordinator"
	case "www.hackme.tech":
		return "https://www.hackme.tech/pool/coordinator"
	default:
		return ""
	}
}

// claimProbeBase returns the URL ClaimPathFinishes may request. Public fronts
// become a fixed coordinator URL. Loopback stays available for local tests.
// Any other host is refused.
func claimProbeBase(raw string) (string, bool) {
	if canon := canonicalPublicCoordinatorURL(raw); canon != "" {
		return canon, true
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return "", false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", false
	}
	return strings.TrimRight(u.Scheme+"://"+u.Host, "/"), true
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
	base, ok := claimProbeBase(base)
	if !ok || timeout <= 0 {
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
	body, _ := io.ReadAll(io.LimitReader(res.Body, 512))
	_ = res.Body.Close()
	if claimPathDenied(res.StatusCode, body) {
		return false
	}
	return res.StatusCode > 0
}

// claimPathDenied reports a CDN or origin HTML deny page. That is not a
// coordinator answer, even though the HTTP status arrived quickly.
// Public claim POSTs can return nginx "403 Forbidden" HTML with neither
// "cloudflare" nor "error code: 10" in the body.
func claimPathDenied(status int, body []byte) bool {
	if status != http.StatusForbidden {
		return false
	}
	return claimDenyPage(string(body))
}

func claimDenyPage(text string) bool {
	low := strings.ToLower(text)
	if strings.Contains(low, "error code: 10") || strings.Contains(low, "cloudflare") {
		return true
	}
	if strings.Contains(low, "<html") || strings.Contains(low, "<!doctype") || strings.Contains(low, "<head>") {
		return true
	}
	return strings.Contains(low, "403 forbidden") || strings.Contains(low, "html error page")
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
	probe := canonicalPublicCoordinatorURL(raw)
	if raw == "" || coordinatorFallbackDisabled() || probe == "" {
		return raw
	}
	if ClaimPathFinishes(probe, 8*time.Second) {
		return raw
	}
	if coordinatorHealthFinishes(PoolDirectCoordinatorURL, 8*time.Second) {
		return PoolDirectCoordinatorURL
	}
	return raw
}

// ClaimErrorShouldFallback reports a stalled or gateway-failed claim. A finished
// coordinator answer stays on the current URL: 401, no_fuzz_work, and
// hunt_capability_required are not transport failures.
func ClaimErrorShouldFallback(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.TrimSpace(err.Error())
	if strings.HasPrefix(msg, "HTTP ") {
		fields := strings.Fields(msg)
		if len(fields) >= 2 {
			code := 0
			for _, ch := range fields[1] {
				if ch < '0' || ch > '9' {
					return false
				}
				code = code*10 + int(ch-'0')
			}
			if code >= 500 {
				// A coordinator application reject can be HTTP 500. That is not a
				// stalled gateway. 502/503/504 and Cloudflare 52x still fall back.
				if code == 500 && coordinatorApplicationReject(msg) {
					return false
				}
				return true
			}
			return code == 403 && claimDenyPage(msg)
		}
		return false
	}
	lower := strings.ToLower(msg)
	for _, stay := range []string{
		"no_fuzz_work",
		"hunt_capability_required",
		"hunt_engine_soft_skip",
		"ghs_priority_defer",
		"unauthorized",
		"coordinator authentication required",
		"worker_version",
		"banned",
	} {
		if strings.Contains(lower, stay) {
			return false
		}
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return true
	}
	for _, transport := range []string{
		"timeout",
		"deadline exceeded",
		"connection refused",
		"connection reset",
		"broken pipe",
		"network is unreachable",
		"no such host",
		"tls:",
		"unexpected eof",
		"i/o timeout",
		"server closed",
	} {
		if strings.Contains(lower, transport) {
			return true
		}
	}
	return false
}

func coordinatorApplicationReject(msg string) bool {
	low := strings.ToLower(msg)
	if claimDenyPage(msg) || strings.Contains(low, "<html") {
		return false
	}
	for _, mark := range []string{"poolfuzz:", "hunt_engine_", "no_fuzz_work", "lease_", "reason"} {
		if strings.Contains(low, mark) {
			return true
		}
	}
	return false
}

// FallbackAfterClaimError moves a public Cloudflare coordinator to pool-direct
// after a transport failure. HTTP rejects are not transport failures.
func FallbackAfterClaimError(current string, err error) string {
	current = strings.TrimRight(strings.TrimSpace(current), "/")
	if !ClaimErrorShouldFallback(err) || coordinatorFallbackDisabled() || !PublicCFCoordinatorURL(current) {
		return current
	}
	if coordinatorHealthFinishes(PoolDirectCoordinatorURL, 5*time.Second) {
		return PoolDirectCoordinatorURL
	}
	return current
}
