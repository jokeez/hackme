package main

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"hackme/internal/fuzzengine"
	"hackme/internal/hunt"
	"hackme/internal/poolfuzz"
)

func addHuntDeliverableRoutes(mux *http.ServeMux, adminToken, publishToken string, allowInsecure bool, pf *poolfuzz.Service) {
	if mux == nil || pf == nil {
		return
	}
	mux.HandleFunc("/api/fuzz/pool/campaigns/corpus", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !coordHuntDeliverableAdmin(w, r, adminToken, publishToken, allowInsecure) {
			return
		}
		id := strings.TrimSpace(r.URL.Query().Get("id"))
		if id == "" {
			http.Error(w, "id required", http.StatusBadRequest)
			return
		}
		ok, err := pf.CampaignExists(r.Context(), id)
		if err != nil {
			http.Error(w, "campaign lookup failed", http.StatusInternalServerError)
			return
		}
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		units, truncated, err := poolfuzz.LoadDeliverableCorpus(r.Context(), pf.DB, id)
		if err != nil {
			http.Error(w, "corpus hydrate failed", http.StatusInternalServerError)
			return
		}
		items := make([]map[string]any, 0, len(units))
		for _, u := range units {
			items = append(items, map[string]any{
				"sha256":    u.SHA256,
				"size":      u.Size,
				"crash":     u.Crash,
				"input_hex": hex.EncodeToString(u.Bytes),
			})
		}
		writeCoordJSON(w, map[string]any{
			"ok":          true,
			"campaign_id": id,
			"count":       len(items),
			"truncated":   truncated,
			"corpus":      items,
		})
	})

	mux.HandleFunc("/api/fuzz/pool/campaigns/coverage", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !coordHuntDeliverableAdmin(w, r, adminToken, publishToken, allowInsecure) {
			return
		}
		id := strings.TrimSpace(r.URL.Query().Get("id"))
		if id == "" {
			http.Error(w, "id required", http.StatusBadRequest)
			return
		}
		_, cfg, err := pf.CampaignDeliverableConfig(r.Context(), id)
		if err == sql.ErrNoRows {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if err != nil {
			http.Error(w, "campaign lookup failed", http.StatusInternalServerError)
			return
		}
		units, _, err := poolfuzz.LoadDeliverableCorpus(r.Context(), pf.DB, id)
		if err != nil {
			http.Error(w, "corpus hydrate failed", http.StatusInternalServerError)
			return
		}
		cov := proveCoordinatorCampaignCoverage(r.Context(), pf, id, cfg, units)
		kept := make([]string, 0, len(cov.Kept))
		for _, u := range cov.Kept {
			if u.SHA256 != "" {
				kept = append(kept, u.SHA256)
			}
		}
		writeCoordJSON(w, map[string]any{
			"ok":                   true,
			"campaign_id":          id,
			"proven":               cov.Proven,
			"proven_edges":         cov.ProvenEdges,
			"seeds_checked":        cov.SeedsChecked,
			"seeds_with_signal":    cov.SeedsWithSignal,
			"bitmap_sha256":        cov.BitmapSHA256,
			"minimized":            cov.Minimized,
			"worker_edges_trusted": false,
			"note":                 cov.Note,
			"kept_sha256":          kept,
		})
	})

	mux.HandleFunc("/api/fuzz/pool/campaigns/stacks", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !coordHuntDeliverableAdmin(w, r, adminToken, publishToken, allowInsecure) {
			return
		}
		id := strings.TrimSpace(r.URL.Query().Get("id"))
		if id == "" {
			http.Error(w, "id required", http.StatusBadRequest)
			return
		}
		_, cfg, err := pf.CampaignDeliverableConfig(r.Context(), id)
		if err == sql.ErrNoRows {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if err != nil {
			http.Error(w, "campaign lookup failed", http.StatusInternalServerError)
			return
		}
		if hunt.IsPrivateRepoHunt(cfg) {
			writeCoordJSON(w, map[string]any{
				"ok": true, "campaign_id": id, "withheld": true,
				"stacks": []any{}, "note": "Stacks are withheld for a private-repository Hunt.",
			})
			return
		}
		if strings.TrimSpace(coordConfigString(cfg, "report_seal_pub")) != "" {
			writeCoordJSON(w, map[string]any{
				"ok": true, "campaign_id": id, "withheld": true,
				"stacks": []any{}, "note": "Stacks are withheld on a sealed campaign.",
			})
			return
		}
		units, _, err := poolfuzz.LoadDeliverableCorpus(r.Context(), pf.DB, id)
		if err != nil {
			http.Error(w, "corpus hydrate failed", http.StatusInternalServerError)
			return
		}
		stacks := recaptureCoordinatorCrashStacks(r.Context(), pf, id, cfg, units)
		writeCoordJSON(w, map[string]any{
			"ok": true, "campaign_id": id, "withheld": false, "stacks": stacks,
		})
	})
}

func coordHuntDeliverableAdmin(w http.ResponseWriter, r *http.Request, adminToken, publishToken string, allowInsecure bool) bool {
	isAdmin, _, authed := campaignRegisterAuthed(r, adminToken, publishToken, allowInsecure)
	if !authed || !isAdmin {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return false
	}
	return true
}

func recaptureCoordinatorCrashStacks(ctx context.Context, pf *poolfuzz.Service, campaignID string, cfg map[string]any, units []hunt.CorpusUnit) []hunt.CrashStack {
	target := strings.TrimSpace(coordConfigString(cfg, "upstream_target_id"))
	hash := strings.TrimSpace(coordConfigString(cfg, "harness_hash"))
	pctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	harness := hunt.ASANHarnessForDeliverable(pctx, hunt.RepoRoot(), target, hash)
	want := crashDeliverableSHASet(pctx, pf, campaignID, units)
	var out []hunt.CrashStack
	for _, u := range units {
		if len(u.Bytes) == 0 {
			continue
		}
		if _, ok := want[strings.ToLower(u.SHA256)]; !ok && !u.Crash {
			continue
		}
		st := hunt.RecaptureCrashStackFn(pctx, harness, u.Bytes)
		st.InputSHA256 = u.SHA256
		out = append(out, st)
		if len(out) >= hunt.DeliverableMaxStacks {
			break
		}
	}
	return out
}

func crashDeliverableSHASet(ctx context.Context, pf *poolfuzz.Service, campaignID string, units []hunt.CorpusUnit) map[string]struct{} {
	want := map[string]struct{}{}
	for _, u := range units {
		if u.Crash && u.SHA256 != "" {
			want[strings.ToLower(u.SHA256)] = struct{}{}
		}
	}
	if pf == nil || pf.DB == nil {
		return want
	}
	rows, err := pf.DB.QueryContext(ctx, `SELECT finding_type, COALESCE(input_sha256,'') FROM fuzz_findings WHERE campaign_id=?`, campaignID)
	if err != nil {
		return want
	}
	defer rows.Close()
	for rows.Next() {
		var ft, sha string
		if err := rows.Scan(&ft, &sha); err != nil {
			return want
		}
		if fuzzengine.IsCrashClass(ft) {
			if sha = strings.ToLower(strings.TrimSpace(sha)); sha != "" {
				want[sha] = struct{}{}
			}
		}
	}
	return want
}

func proveCoordinatorCampaignCoverage(ctx context.Context, pf *poolfuzz.Service, campaignID string, cfg map[string]any, units []hunt.CorpusUnit) hunt.CoverageDeliverable {
	target := strings.TrimSpace(coordConfigString(cfg, "upstream_target_id"))
	pctx, cancel := context.WithTimeout(ctx, hunt.DeliverableProveBudget+5*time.Second)
	defer cancel()
	var artifactDB = pf.DB
	harness := hunt.CoverageHarnessForDeliverable(pctx, hunt.RepoRoot(), target, hunt.CoverageHarnessOpts{
		HarnessHash:          strings.TrimSpace(coordConfigString(cfg, "harness_hash")),
		CoverageHarnessHash:  strings.TrimSpace(coordConfigString(cfg, "coverage_harness_hash")),
		HarnessContentSHA256: strings.TrimSpace(coordConfigString(cfg, "harness_content_sha256")),
		PinPath:              strings.TrimSpace(coordConfigString(cfg, "hunt_pin_path")),
		SourceRel:            strings.TrimSpace(coordConfigString(cfg, "hunt_source_rel")),
		TemplateAccept:       true,
		ArtifactDB:           artifactDB,
	})
	return hunt.CachedProveCorpusCoverage(pctx, harness, units)
}

func coordConfigString(cfg map[string]any, key string) string {
	if cfg == nil {
		return ""
	}
	v, _ := cfg[key].(string)
	return v
}

func writeCoordJSON(w http.ResponseWriter, payload map[string]any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(payload)
}
