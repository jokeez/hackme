package main

// Local/admin Hunt differential. Same frozen inputs on two catalog builds or
// two pinned harnesses. The node rechecks every input. Worker self-report is
// ignored. This path never opens escrow, never schedules pool workers, and
// never sells a no-divergence result as equivalence.

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"hackme/internal/hunt"
)

func (a *app) handleHuntDifferential(w http.ResponseWriter, r *http.Request) {
	if !requireAdminAuthStrict(w, r) {
		return
	}
	logAdminAction(r, "hunt_differential")
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	defer r.Body.Close()
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	var in hunt.DiffRequest
	if err := dec.Decode(&in); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_json", "invalid json or field not allowed", nil)
		return
	}
	if err := hunt.RejectDiffPaidOrPool(in); err != nil {
		writeAPIError(w, http.StatusBadRequest, "diff_not_for_sale", err.Error(), nil)
		return
	}
	dataDir := a.huntRegressDataDir()
	if dataDir == "" {
		writeAPIError(w, http.StatusInternalServerError, "data_dir_missing", "node data dir is not configured", nil)
		return
	}

	wall := time.Duration(envIntOr("HACKME_HUNT_DIFF_WALL_SEC", 90)) * time.Second
	if wall < 15*time.Second {
		wall = 15 * time.Second
	}
	if wall > 5*time.Minute {
		wall = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(r.Context(), wall+30*time.Second)
	defer cancel()

	prep, left, right, files, err := hunt.PrepareDifferential(ctx, a.repoRoot(), dataDir, in)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "diff_prepare_failed", err.Error(), nil)
		return
	}
	rep, err := hunt.ReplayDifferential(ctx, left, right, files, wall, in.WorkerReport)
	rep.ID = prep.ID
	rep.Family = prep.Family
	rep.LeftTargetID = prep.LeftTargetID
	rep.RightTargetID = prep.RightTargetID
	rep.LeftHarness = left
	rep.RightHarness = right
	rep.CorpusSHA256 = prep.CorpusSHA256
	rep.CorpusFiles = prep.CorpusFiles
	rep.PoolDistributed = false
	rep.BudgetHMC = 0
	if in.WorkerReport != nil {
		rep.WorkerReportIgnored = true
	}
	if err != nil {
		_ = hunt.StoreDifferentialResult(dataDir, rep)
		writeAPIError(w, http.StatusConflict, "diff_replay_failed", err.Error(), map[string]any{
			"id":             prep.ID,
			"complete":       false,
			"replayed":       rep.Replayed,
			"corpus_files":   prep.CorpusFiles,
			"verdict":        "incomplete",
			"assurance_note": huntDiffAssurance(rep),
		})
		return
	}
	if !rep.Complete {
		_ = hunt.StoreDifferentialResult(dataDir, rep)
		writeAPIError(w, http.StatusConflict, "diff_replay_incomplete", "hunt differential replay did not finish", map[string]any{
			"id":             prep.ID,
			"complete":       false,
			"replayed":       rep.Replayed,
			"corpus_files":   prep.CorpusFiles,
			"verdict":        "incomplete",
			"assurance_note": huntDiffAssurance(rep),
		})
		return
	}
	if err := hunt.StoreDifferentialResult(dataDir, rep); err != nil {
		writeAPIError(w, http.StatusInternalServerError, "diff_store_failed", err.Error(), nil)
		return
	}
	writeJSON(w, map[string]any{
		"ok":                    true,
		"id":                    rep.ID,
		"family":                rep.Family,
		"left_target_id":        rep.LeftTargetID,
		"right_target_id":       rep.RightTargetID,
		"replayed":              rep.Replayed,
		"corpus_files":          rep.CorpusFiles,
		"complete":              rep.Complete,
		"divergences":           rep.Divergences,
		"kinds":                 rep.Kinds,
		"hits":                  rep.Hits,
		"verdict":               rep.Verdict,
		"worker_report_ignored": rep.WorkerReportIgnored,
		"pool_distributed":      false,
		"budget_hmc":            0,
		"assurance_note":        rep.AssuranceNote,
		"title":                 strings.TrimSpace(in.Title),
	})
}

func huntDiffAssurance(rep hunt.DiffResult) string {
	if strings.TrimSpace(rep.AssuranceNote) != "" {
		return rep.AssuranceNote
	}
	return "Hunt differential is a coordinator-rechecked smoke of frozen inputs, not an equivalence proof."
}
