package poolsync

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"hackme/internal/netutil"
)

// UploadHuntHarness POSTs a published harness blob to the coordinator pool API.
// Prefers raw application/octet-stream (issue #8 Phase 1); falls back to JSON binary_b64
// when HACKME_HUNT_HARNESS_JSON_UPLOAD=1 or octet-stream is rejected with 415/400.
func UploadHuntHarness(ctx context.Context, coordURL, token, hash string, data []byte, sourceRel string) error {
	coordURL = strings.TrimRight(strings.TrimSpace(coordURL), "/")
	hash = strings.TrimSpace(hash)
	if coordURL == "" || hash == "" {
		return fmt.Errorf("pool harness sync: coordinator url and hash required")
	}
	if token == "" {
		return fmt.Errorf("pool harness sync: coordinator admin token not set")
	}
	if len(data) == 0 {
		return fmt.Errorf("pool harness sync: empty harness")
	}
	if int64(len(data)) > CoordinatorHarnessUploadMaxBytes {
		return ErrHarnessTooLarge(int64(len(data)), CoordinatorHarnessUploadMaxBytes)
	}
	forceJSON := strings.TrimSpace(os.Getenv("HACKME_HUNT_HARNESS_JSON_UPLOAD")) == "1"
	if !forceJSON {
		if err := uploadHuntHarnessOctet(ctx, coordURL, token, hash, data, sourceRel); err == nil {
			return nil
		}
		// Fall through to legacy JSON for older coordinators.
	}
	return uploadHuntHarnessJSON(ctx, coordURL, token, hash, data, sourceRel)
}

func uploadHuntHarnessOctet(ctx context.Context, coordURL, token, hash string, data []byte, sourceRel string) error {
	reqCtx, cancel := context.WithTimeout(ctx, timeoutDuration())
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, coordURL+"/api/fuzz/pool/hunt/harness", bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-Hackme-Harness-Hash", hash)
	sum := sha256.Sum256(data)
	req.Header.Set("X-Hackme-Harness-Content-SHA256", hex.EncodeToString(sum[:]))
	if strings.TrimSpace(sourceRel) != "" {
		req.Header.Set("X-Hackme-Source-Rel", sourceRel)
	}
	req.Header.Set("X-Hackme-Admin-Token", token)
	res, err := netutil.HTTPClientPoolOriginDial(timeoutDuration()).Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 1024))
		return fmt.Errorf("pool harness sync HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

func uploadHuntHarnessJSON(ctx context.Context, coordURL, token, hash string, data []byte, sourceRel string) error {
	sum := sha256.Sum256(data)
	body, err := json.Marshal(map[string]any{
		"harness_hash":           hash,
		"source_rel":             strings.TrimSpace(sourceRel),
		"binary_b64":             base64.StdEncoding.EncodeToString(data),
		"harness_content_sha256": hex.EncodeToString(sum[:]),
	})
	if err != nil {
		return err
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeoutDuration())
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, coordURL+"/api/fuzz/pool/hunt/harness", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", token)
	res, err := netutil.HTTPClientPoolOriginDial(timeoutDuration()).Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 1024))
		return fmt.Errorf("pool harness sync HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

// IsHarnessAlreadyBound reports coordinator rejecting overwrite of an existing hash.
func IsHarnessAlreadyBound(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "already bound") || strings.Contains(msg, "already exists")
}

// CoordinatorHarnessAvailable GETs the published harness (admin/worker/publish token).
func CoordinatorHarnessAvailable(ctx context.Context, coordURL, token, hash string) bool {
	ok, _ := CoordinatorHarnessProbe(ctx, coordURL, token, hash)
	return ok
}

// CoordinatorHarnessProbe HEADs (then GETs) a published harness and returns content SHA when present.
// HEAD is preferred so Orders publish tokens can probe without HUNT-02 content attestation
// required for publish-token GET body download.
func CoordinatorHarnessProbe(ctx context.Context, coordURL, token, hash string) (ok bool, contentSHA256 string) {
	coordURL = strings.TrimRight(strings.TrimSpace(coordURL), "/")
	hash = strings.TrimSpace(hash)
	if coordURL == "" || hash == "" {
		return false, ""
	}
	tokens := []string{}
	add := func(t string) {
		t = strings.TrimSpace(t)
		if t == "" {
			return
		}
		for _, e := range tokens {
			if e == t {
				return
			}
		}
		tokens = append(tokens, t)
	}
	add(token)
	add(CoordinatorAdminToken())
	add(OrdersPublishToken())
	add(strings.TrimSpace(os.Getenv("HACKME_POOL_COORDINATOR_TOKEN")))
	add(strings.TrimSpace(os.Getenv("HACKME_COORDINATOR_WORKER_TOKEN")))
	if len(tokens) == 0 {
		tokens = []string{""}
	}
	methods := []string{http.MethodHead, http.MethodGet}
	for _, tok := range tokens {
		for _, method := range methods {
			reqCtx, cancel := context.WithTimeout(ctx, timeoutDuration())
			req, err := http.NewRequestWithContext(reqCtx, method, coordURL+"/api/fuzz/pool/hunt/harness/"+hash, nil)
			if err != nil {
				cancel()
				continue
			}
			if tok != "" {
				// Prefer Admin-Token / Bearer shape; Worker-Token kept as fallback for
				// true worker credentials only (publish routes ignore Worker-Token — AUTH-01).
				req.Header.Set("X-Hackme-Admin-Token", tok)
				req.Header.Set("X-Hackme-Worker-Token", tok)
			}
			res, err := netutil.HTTPClientPoolOriginDial(timeoutDuration()).Do(req)
			if err != nil {
				cancel()
				continue
			}
			sha := strings.TrimSpace(res.Header.Get("X-Hackme-Content-SHA256"))
			var body []byte
			var n int64
			if method == http.MethodGet {
				body, _ = io.ReadAll(io.LimitReader(res.Body, 64<<20))
				n = int64(len(body))
			} else {
				n, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<20))
			}
			_ = res.Body.Close()
			cancel()
			if res.StatusCode != http.StatusOK {
				continue
			}
			// HEAD without a content hash is not enough to adopt the blob.
			// Fall through to GET and hash the bytes.
			if method == http.MethodHead {
				if sha != "" {
					return true, sha
				}
				continue
			}
			if n > 0 {
				sum := sha256.Sum256(body)
				got := hex.EncodeToString(sum[:])
				// A header that disagrees with the bytes is not an attestation.
				if sha != "" && !strings.EqualFold(sha, got) {
					continue
				}
				return true, got
			}
		}
	}
	return false, ""
}

// CoordinatorHarnessProbeAttested GETs a harness with the expected content SHA.
// Orders publish tokens cannot HEAD metadata; GET requires this attestation (HUNT-02).
func CoordinatorHarnessProbeAttested(ctx context.Context, coordURL, token, hash, contentSHA256 string) (ok bool, gotSHA string) {
	coordURL = strings.TrimRight(strings.TrimSpace(coordURL), "/")
	hash = strings.TrimSpace(hash)
	contentSHA256 = strings.ToLower(strings.TrimSpace(contentSHA256))
	if coordURL == "" || hash == "" || contentSHA256 == "" {
		return false, ""
	}
	tokens := []string{}
	add := func(t string) {
		t = strings.TrimSpace(t)
		if t == "" {
			return
		}
		for _, e := range tokens {
			if e == t {
				return
			}
		}
		tokens = append(tokens, t)
	}
	add(token)
	add(CoordinatorAdminToken())
	add(OrdersPublishToken())
	if len(tokens) == 0 {
		tokens = []string{""}
	}
	for _, tok := range tokens {
		reqCtx, cancel := context.WithTimeout(ctx, timeoutDuration())
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, coordURL+"/api/fuzz/pool/hunt/harness/"+hash, nil)
		if err != nil {
			cancel()
			continue
		}
		if tok != "" {
			req.Header.Set("X-Hackme-Admin-Token", tok)
			req.Header.Set("X-Hackme-Worker-Token", tok)
		}
		req.Header.Set("X-Hackme-Harness-Content-SHA256", contentSHA256)
		res, err := netutil.HTTPClientPoolOriginDial(timeoutDuration()).Do(req)
		if err != nil {
			cancel()
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(res.Body, 64<<20))
		sha := strings.TrimSpace(res.Header.Get("X-Hackme-Content-SHA256"))
		_ = res.Body.Close()
		cancel()
		if res.StatusCode != http.StatusOK || len(body) == 0 {
			continue
		}
		sum := sha256.Sum256(body)
		got := hex.EncodeToString(sum[:])
		if sha != "" && !strings.EqualFold(sha, got) {
			continue
		}
		if !strings.EqualFold(got, contentSHA256) {
			continue
		}
		return true, got
	}
	return false, ""
}
