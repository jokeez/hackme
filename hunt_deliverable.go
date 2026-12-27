package main

import (
	"context"
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	"hackme/internal/fuzzreport"
	"hackme/internal/hunt"
	"hackme/internal/poolfuzz"
)

func (a *app) handleFuzzCampaignCorpusExport(w http.ResponseWriter, r *http.Request, campaignID string) {
	// Hub may proxy this GET to the coordinator. The coordinator is the process
	// that actually serves corpus bytes, so the seal check lives on the handler.
	c, err := a.getFuzzCampaign(r.Context(), campaignID)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "campaign_not_found", "campaign not found", nil)
		return
	}
	units, truncated, err := a.loadCampaignCorpusUnits(r.Context(), campaignID)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "corpus_export_failed", "corpus export failed", nil)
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
		writeAPIError(w, http.StatusInternalServerError, "coverage_export_failed", "coverage export failed", nil)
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

func (a *app) loadCampaignCorpusUnits(ctx context.Context, campaignID string) ([]hunt.CorpusUnit, bool, error) {
	rows, err := a.db.QueryContext(ctx,
		`SELECT input_bytes, is_crash FROM fuzz_pool_corpus WHERE campaign_id=? ORDER BY is_crash DESC, energy DESC, last_seen_at DESC LIMIT ?`,
		campaignID, hunt.DeliverableCorpusScanLimit)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var raw []hunt.CorpusUnit
	scanned := 0
	for rows.Next() {
		scanned++
		var b []byte
		var crash int
		if err := rows.Scan(&b, &crash); err != nil {
			return nil, false, err
		}
		hydrated, herr := poolfuzz.HydrateCorpusBytes(b)
		if herr != nil || len(hydrated) == 0 {
			continue
		}
		raw = append(raw, hunt.CorpusUnit{Bytes: append([]byte(nil), hydrated...), Crash: crash != 0})
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	units, truncated := hunt.UniqueCorpusUnits(raw)
	if scanned >= hunt.DeliverableCorpusScanLimit {
		truncated = true
	}
	return units, truncated, nil
}

func (a *app) proveCampaignCoverage(ctx context.Context, campaignID string, units []hunt.CorpusUnit) hunt.CoverageDeliverable {
	c, err := a.getFuzzCampaign(ctx, campaignID)
	if err != nil {
		return hunt.ProveCorpusCoverage(ctx, "", units)
	}
	target := strings.TrimSpace(toString(c.Config["upstream_target_id"]))
	pctx, cancel := context.WithTimeout(ctx, 35*time.Second)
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
	return hunt.ProveCorpusCoverage(pctx, harness, units)
}
