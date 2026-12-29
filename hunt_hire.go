package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"hackme/internal/hunt"
	"hackme/internal/poolsync"
)

func (a *app) handleOrdersPoolHuntHarness(w http.ResponseWriter, r *http.Request) {
	if !a.allowRate("orders_pool_hunt_harness:"+clientIP(r), 10) {
		writeAPIError(w, http.StatusTooManyRequests, "rate_limited", "rate limited", nil)
		return
	}
	owner, ok := a.requireOrdersPoolPublishAuth(w, r)
	if !ok {
		return
	}
	if !a.requireOrdersPoolOwnerProof(w, r, owner) {
		return
	}
	if !a.ordersPoolHubCapable() {
		writeAPIError(w, http.StatusServiceUnavailable, "pool_unavailable",
			"hub pool Hunt requires minting hub + prepaid secret", nil)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, hunt.CoordinatorHarnessUploadMaxBytes)
	defer r.Body.Close()
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeAPIError(w, http.StatusRequestEntityTooLarge, poolsync.CodeHarnessTooLarge,
				"harness exceeds coordinator max", map[string]any{
					"max_bytes": hunt.CoordinatorHarnessUploadMaxBytes,
				})
			return
		}
		writeAPIError(w, http.StatusBadRequest, "invalid_harness", "could not read harness body", nil)
		return
	}
	if len(data) == 0 {
		writeAPIError(w, http.StatusBadRequest, "invalid_harness", "harness body required", nil)
		return
	}
	sum := sha256.Sum256(data)
	content := hex.EncodeToString(sum[:])
	hash := content
	if err := hunt.PutHarnessArtifact(r.Context(), a.db, hash, data, "hire"); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "exceeds") {
			writeAPIError(w, http.StatusRequestEntityTooLarge, poolsync.CodeHarnessTooLarge, err.Error(), nil)
			return
		}
		writeAPIError(w, http.StatusConflict, "harness_publish_failed", err.Error(), nil)
		return
	}
	if cache, cerr := hunt.SafeCacheFile(a.repoRoot(), "hunt-harness", hash, "bin"); cerr == nil {
		_ = os.MkdirAll(filepath.Dir(cache), 0o755)
		_ = hunt.SafeWriteFileUnder(a.repoRoot(), cache, data, 0o755)
	}
	coord := poolsync.ResolveCoordinatorURL()
	token := poolsync.AdminToken()
	if coord == "" || token == "" {
		writeAPIError(w, http.StatusBadGateway, "harness_sync_failed", "coordinator url/token not configured", nil)
		return
	}
	if err := poolsync.UploadHuntHarness(r.Context(), coord, token, hash, data, "hire"); err != nil {
		if poolsync.IsHarnessAlreadyBound(err) {
			ok, remote := poolsync.CoordinatorHarnessProbe(r.Context(), coord, token, hash)
			if !ok || !strings.EqualFold(strings.TrimSpace(remote), content) {
				writeAPIError(w, http.StatusConflict, "harness_content_mismatch", "published harness content mismatch", nil)
				return
			}
		} else {
			writeHarnessSyncAPIError(w, err, map[string]any{"harness_hash": hash})
			return
		}
	}
	if err := hunt.BindHireHarnessOwner(a.repoRoot(), hash, owner); err != nil {
		writeAPIError(w, http.StatusConflict, "harness_owner_mismatch", "harness_hash is bound to another owner", nil)
		return
	}
	writeJSON(w, map[string]any{
		"ok":                     true,
		"harness_hash":           hash,
		"harness_content_sha256": content,
		"byte_size":              len(data),
		"max_bytes":              hunt.CoordinatorHarnessUploadMaxBytes,
		"note":                   "Harness stored for hunt_harness attach. Workers fetch only under an active lease. Tree and corpus are not published.",
	})
}
