package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"hackme/internal/fuzzreport"
	"hackme/internal/hunt"
	"hackme/internal/netutil"
	"hackme/internal/poolfuzz"
	"hackme/internal/poolsync"
)

var errCoordinatorCorpusUnavailable = errors.New("coordinator corpus unavailable")

func (a *app) handleFuzzCampaignCorpusExport(w http.ResponseWriter, r *http.Request, campaignID string) {
	// Customer auth already ran. Pool Hunt corpus is coordinator-stored; sealed
	// campaigns still withhold the payload on this handler.
	c, err := a.getFuzzCampaign(r.Context(), campaignID)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "campaign_not_found", "campaign not found", nil)
		return
	}
	units, truncated, err := a.loadCampaignCorpusUnits(r.Context(), campaignID)
	if err != nil {
		writeCorpusLoadError(w, err, "corpus_export_failed", "corpus export failed")
		return
	}
	if fuzzreport.Pub(c.Config) != nil {
		writeSealedCorpusExport(w, campaignID, len(units), truncated)
		return
	}
	cov := a.proveCampaignCoverage(r.Context(), campaignID, units)
	kept := units
	minimized := false
	if cov.Proven {
		kept = cov.Kept
		minimized = cov.Minimized
	}
	items := make([]map[string]any, 0, len(kept))
	for _, u := range kept {
		items = append(items, map[string]any{
			"sha256":    u.SHA256,
			"size":      u.Size,
			"crash":     u.Crash,
			"input_hex": hex.EncodeToString(u.Bytes),
		})
	}
	writeJSON(w, map[string]any{
		"ok":          true,
		"campaign_id": campaignID,
		"count":       len(items),
		"truncated":   truncated,
		"minimized":   minimized,
		"corpus":      items,
		"note":        hunt.DeliverableCorpusNote(minimized),
	})
}

// writeSealedCorpusExport keeps the sealed-report withhold: counts stay, and
// nothing a reader could use to reconstruct the uploaded input is returned.
func writeSealedCorpusExport(w http.ResponseWriter, campaignID string, count int, truncated bool) {
	writeJSON(w, map[string]any{
		"ok":          true,
		"campaign_id": campaignID,
		"count":       count,
		"truncated":   truncated,
		"minimized":   false,
		"corpus":      []any{},
		"report_seal": "nacl-box-v1",
		"withheld":    true,
		"note":        "Corpus payload is withheld on a sealed campaign.",
	})
}

func (a *app) handleFuzzCampaignCoverageExport(w http.ResponseWriter, r *http.Request, campaignID string) {
	units, _, err := a.loadCampaignCorpusUnits(r.Context(), campaignID)
	if err != nil {
		writeCorpusLoadError(w, err, "coverage_export_failed", "coverage export failed")
		return
	}
	cov := a.proveCampaignCoverage(r.Context(), campaignID, units)
	writeJSON(w, map[string]any{
		"ok":                   true,
		"campaign_id":          campaignID,
		"proven":               cov.Proven,
		"proven_edges":         cov.ProvenEdges,
		"seeds_checked":        cov.SeedsChecked,
		"seeds_with_signal":    cov.SeedsWithSignal,
		"bitmap_sha256":        cov.BitmapSHA256,
		"minimized":            cov.Minimized,
		"worker_edges_trusted": false,
		"note":                 cov.Note,
	})
}

func writeCorpusLoadError(w http.ResponseWriter, err error, code, msg string) {
	if errors.Is(err, errCoordinatorCorpusUnavailable) {
		writeAPIError(w, http.StatusBadGateway, code, msg, nil)
		return
	}
	writeAPIError(w, http.StatusInternalServerError, code, msg, nil)
}

func (a *app) campaignUsesCoordinatorCorpus(ctx context.Context, campaignID string) bool {
	c, err := a.getFuzzCampaign(ctx, campaignID)
	if err != nil {
		return false
	}
	return poolDistributedCampaign(c.Config) || hubPoolCampaign(c.Config)
}

func (a *app) loadCampaignCorpusUnits(ctx context.Context, campaignID string) ([]hunt.CorpusUnit, bool, error) {
	if a.campaignUsesCoordinatorCorpus(ctx, campaignID) {
		return a.loadCoordinatorCampaignCorpusUnits(ctx, campaignID)
	}
	return poolfuzz.LoadDeliverableCorpus(ctx, a.db, campaignID)
}

func (a *app) loadCoordinatorCampaignCorpusUnits(ctx context.Context, campaignID string) ([]hunt.CorpusUnit, bool, error) {
	payload, err := a.fetchCoordinatorHuntJSON(ctx, "/api/fuzz/pool/campaigns/corpus?id="+url.QueryEscape(campaignID), 8<<20)
	if err != nil {
		return nil, false, err
	}
	gotID := strings.TrimSpace(toString(payload["campaign_id"]))
	if gotID != campaignID {
		return nil, false, fmt.Errorf("%w: campaign mismatch", errCoordinatorCorpusUnavailable)
	}
	rawItems, _ := payload["corpus"].([]any)
	var raw []hunt.CorpusUnit
	for _, item := range rawItems {
		row, _ := item.(map[string]any)
		hexIn := strings.TrimSpace(toString(row["input_hex"]))
		if hexIn == "" {
			return nil, false, fmt.Errorf("%w: empty corpus unit", errCoordinatorCorpusUnavailable)
		}
		b, decErr := hex.DecodeString(hexIn)
		if decErr != nil || len(b) == 0 {
			return nil, false, fmt.Errorf("%w: invalid corpus unit", errCoordinatorCorpusUnavailable)
		}
		if poolfuzz.IsCorpusObjectMarker(b) || strings.HasPrefix(string(b), "@obj:") {
			return nil, false, fmt.Errorf("%w: coordinator returned object marker", errCoordinatorCorpusUnavailable)
		}
		sum := sha256.Sum256(b)
		gotSHA := hex.EncodeToString(sum[:])
		wantSHA := strings.ToLower(strings.TrimSpace(toString(row["sha256"])))
		if wantSHA != "" && wantSHA != gotSHA {
			return nil, false, fmt.Errorf("%w: corpus hash mismatch", errCoordinatorCorpusUnavailable)
		}
		crash := false
		switch v := row["crash"].(type) {
		case bool:
			crash = v
		}
		raw = append(raw, hunt.CorpusUnit{Bytes: b, Crash: crash, SHA256: gotSHA, Size: len(b)})
	}
	units, truncated := hunt.UniqueCorpusUnits(raw)
	if payload["truncated"] == true {
		truncated = true
	}
	return units, truncated, nil
}

func (a *app) proveCampaignCoverage(ctx context.Context, campaignID string, units []hunt.CorpusUnit) hunt.CoverageDeliverable {
	if c, err := a.getFuzzCampaign(ctx, campaignID); err == nil && hunt.IsMSANHunt(c.Config) {
		unproven := hunt.ProveCorpusCoverage(ctx, "", units)
		unproven.Proven = false
		unproven.ProvenEdges = 0
		unproven.Note = "MSAN is not a coverage proof. ASAN showmap remains the coverage deliverable."
		return unproven
	}
	if a.campaignUsesCoordinatorCorpus(ctx, campaignID) {
		if cov, err := a.fetchCoordinatorCampaignCoverage(ctx, campaignID, units); err == nil {
			// Pool Hunt coverage is the coordinator re-check, including an
			// honest unproven result with seeds_checked. Local prove runs
			// only when the coordinator fetch itself fails.
			return cov
		}
		local := a.proveLocalCampaignCoverage(ctx, campaignID, units)
		if local.Proven {
			return local
		}
		return hunt.ProveCorpusCoverage(ctx, "", units)
	}
	return a.proveLocalCampaignCoverage(ctx, campaignID, units)
}

func (a *app) proveLocalCampaignCoverage(ctx context.Context, campaignID string, units []hunt.CorpusUnit) hunt.CoverageDeliverable {
	c, err := a.getFuzzCampaign(ctx, campaignID)
	if err != nil {
		return hunt.ProveCorpusCoverage(ctx, "", units)
	}
	target := strings.TrimSpace(toString(c.Config["upstream_target_id"]))
	pctx, cancel := context.WithTimeout(ctx, hunt.DeliverableProveBudget+5*time.Second)
	defer cancel()
	harness := hunt.CoverageHarnessForDeliverable(pctx, a.repoRoot(), target, hunt.CoverageHarnessOpts{
		HarnessHash:          strings.TrimSpace(toString(c.Config["harness_hash"])),
		CoverageHarnessHash:  strings.TrimSpace(toString(c.Config["coverage_harness_hash"])),
		HarnessContentSHA256: strings.TrimSpace(toString(c.Config["harness_content_sha256"])),
		PinPath:              strings.TrimSpace(toString(c.Config["hunt_pin_path"])),
		SourceRel:            strings.TrimSpace(toString(c.Config["hunt_source_rel"])),
		TemplateAccept:       true,
		ArtifactDB:           a.db,
	})
	return hunt.CachedProveCorpusCoverage(pctx, harness, units)
}

func (a *app) fetchCoordinatorCampaignCoverage(ctx context.Context, campaignID string, units []hunt.CorpusUnit) (hunt.CoverageDeliverable, error) {
	unproven := hunt.ProveCorpusCoverage(ctx, "", units)
	payload, err := a.fetchCoordinatorHuntJSON(ctx, "/api/fuzz/pool/campaigns/coverage?id="+url.QueryEscape(campaignID), 1<<20)
	if err != nil {
		return unproven, err
	}
	if strings.TrimSpace(toString(payload["campaign_id"])) != campaignID {
		return unproven, fmt.Errorf("%w: campaign mismatch", errCoordinatorCorpusUnavailable)
	}
	if payload["worker_edges_trusted"] == true {
		return unproven, nil
	}
	cov := hunt.CoverageDeliverable{
		WorkerEdgesTrusted: false,
		Note:               strings.TrimSpace(toString(payload["note"])),
		Kept:               units,
		ProvenEdges:        intFromAny(payload["proven_edges"]),
		SeedsChecked:       intFromAny(payload["seeds_checked"]),
		SeedsWithSignal:    intFromAny(payload["seeds_with_signal"]),
		BitmapSHA256:       strings.TrimSpace(toString(payload["bitmap_sha256"])),
		Minimized:          payload["minimized"] == true,
		Proven:             payload["proven"] == true,
	}
	if cov.Note == "" {
		cov.Note = unproven.Note
	}
	if !cov.Proven || cov.ProvenEdges <= 0 || cov.BitmapSHA256 == "" {
		cov.Proven = false
		cov.Minimized = false
		cov.ProvenEdges = 0
		cov.BitmapSHA256 = ""
		cov.Kept = units
		if cov.Note == "" {
			cov.Note = unproven.Note
		}
		return cov, nil
	}
	keptSet := map[string]struct{}{}
	if raw, ok := payload["kept_sha256"].([]any); ok {
		for _, item := range raw {
			if sha := strings.ToLower(strings.TrimSpace(toString(item))); sha != "" {
				keptSet[sha] = struct{}{}
			}
		}
	}
	if cov.Minimized && len(keptSet) > 0 {
		var kept []hunt.CorpusUnit
		for _, u := range units {
			if _, ok := keptSet[strings.ToLower(u.SHA256)]; ok {
				kept = append(kept, u)
			}
		}
		if len(kept) == 0 {
			cov.Proven = false
			cov.Minimized = false
			cov.Kept = units
			return cov, nil
		}
		cov.Kept = kept
	} else {
		cov.Minimized = false
		cov.Kept = units
	}
	return cov, nil
}

// coordinatorHuntAdminURL is the loopback-preferring admin coordinator base
// used by hub corpus/coverage fetches. Public nginx fronts (:18083, :18443,
// hackme.tech, /pool/coordinator) 403 these admin routes.
func coordinatorHuntAdminURL() string {
	return strings.TrimRight(strings.TrimSpace(poolsync.ResolveCoordinatorURL()), "/")
}

func coordinatorHuntAdminProxyFront(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		low := strings.ToLower(raw)
		return strings.Contains(low, "hackme.tech") ||
			strings.Contains(low, "/pool/coordinator") ||
			strings.Contains(low, ":18083") ||
			strings.Contains(low, ":18443")
	}
	host := strings.ToLower(u.Hostname())
	if host == "hackme.tech" || host == "www.hackme.tech" || strings.HasSuffix(host, ".hackme.tech") {
		return true
	}
	if strings.Contains(strings.ToLower(u.Path), "/pool/coordinator") {
		return true
	}
	port := u.Port()
	return port == "18083" || port == "18443"
}

// coordinatorHuntAdminURLAllowed reports whether the coordinator admin token
// may be attached to base. Miner proxy fronts never carry corpus/coverage.
// On the minting hub the resolved URL must also be loopback. Off-hub operator
// URLs stay allowed when ResolveCoordinatorURL already selected them, matching
// settle/admin pulls.
func coordinatorHuntAdminURLAllowed(base string) bool {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" || !netutil.SafeHTTPBaseURL(base) {
		return false
	}
	if coordinatorHuntAdminProxyFront(base) {
		return false
	}
	if envBool("HACKME_CHAIN_MINTING_HUB", false) && !netutil.IsLoopbackURL(base) {
		return false
	}
	return true
}

func (a *app) fetchCoordinatorHuntJSON(ctx context.Context, pathQuery string, limit int64) (map[string]any, error) {
	base := coordinatorHuntAdminURL()
	if base == "" {
		return nil, fmt.Errorf("%w: coordinator url empty", errCoordinatorCorpusUnavailable)
	}
	if !coordinatorHuntAdminURLAllowed(base) {
		return nil, fmt.Errorf("%w: coordinator admin url refused", errCoordinatorCorpusUnavailable)
	}
	tok := coordinatorAdminToken()
	if tok == "" {
		return nil, fmt.Errorf("%w: coordinator admin token missing", errCoordinatorCorpusUnavailable)
	}
	reqCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, base+pathQuery, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errCoordinatorCorpusUnavailable, err)
	}
	req.Header.Set("X-Hackme-Admin-Token", tok)
	res, err := netutil.HTTPClientNoRedirect(45 * time.Second).Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errCoordinatorCorpusUnavailable, err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, limit))
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: coordinator HTTP %d", errCoordinatorCorpusUnavailable, res.StatusCode)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("%w: invalid coordinator json", errCoordinatorCorpusUnavailable)
	}
	return payload, nil
}
