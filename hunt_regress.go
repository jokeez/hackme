package main

// Hunt CI regression. Admin freezes a corpus; the scoped CI token may only
// replay that baseline. The CI token still cannot create a pool Hunt, settle,
// or read reports. Pass means no new crash-class bucket on the frozen inputs.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"hackme/internal/hunt"
	"hackme/internal/logsafe"
)

var errHuntRegressIncomplete = errors.New("hunt regress: replay incomplete")

type huntRegressFreezeRequest struct {
	BaselineID    string   `json:"baseline_id"`
	TargetID      string   `json:"target_id"`
	CampaignID    string   `json:"campaign_id"`
	CorpusDir     string   `json:"corpus_dir"`
	HarnessSource string   `json:"harness_source"`
	PinPath       string   `json:"pin_path"`
	SourceRel     string   `json:"source_rel"`
	CommitSHA     string   `json:"commit_sha"`
	KnownBuckets  []string `json:"known_buckets"`
	Sanitizer     string   `json:"sanitizer"`
}

type ciHuntRequest struct {
	BaselineID string `json:"baseline_id"`
	Title      string `json:"title"`
	Label      string `json:"label"`
	Commit     string `json:"commit"`
	GitURL     string `json:"git_url"`
	Path       string `json:"path"`
}

type ciHuntBaselineRequest struct {
	CampaignID string `json:"campaign_id"`
	Commit     string `json:"commit"`
	GitURL     string `json:"git_url"`
	Path       string `json:"path"`
	SourceRel  string `json:"source_rel"`
	BaselineID string `json:"baseline_id"`
}

func huntRegressCampaign(cfg map[string]any) bool {
	if cfg == nil {
		return false
	}
	if v, ok := cfg["hunt_regress"].(bool); ok && v {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(toString(cfg["hunt_package"])), hunt.RegressPackageKey)
}

func (a *app) huntRegressDataDir() string {
	if a != nil && strings.TrimSpace(a.dataDir) != "" {
		return a.dataDir
	}
	if a != nil && strings.TrimSpace(a.dbPath) != "" {
		return filepath.Dir(a.dbPath)
	}
	return ""
}

func (a *app) handleHuntRegressionBaseline(w http.ResponseWriter, r *http.Request) {
	if !requireAdminAuthStrict(w, r) {
		return
	}
	logAdminAction(r, "hunt_regression_baseline")
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	defer r.Body.Close()
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	var in huntRegressFreezeRequest
	if err := dec.Decode(&in); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_json", "invalid json or field not allowed", nil)
		return
	}
	known := append([]string{}, in.KnownBuckets...)
	campaignID := cleanFuzzID(in.CampaignID, "")
	if strings.TrimSpace(in.CampaignID) != "" {
		if campaignID == "" {
			writeAPIError(w, http.StatusBadRequest, "invalid_campaign", "campaign_id invalid", nil)
			return
		}
		extra, err := a.huntRegressBucketsFromCampaign(r.Context(), campaignID)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "campaign_baseline_failed", err.Error(), nil)
			return
		}
		known = append(known, extra...)
	}
	dataDir := a.huntRegressDataDir()
	if dataDir == "" {
		writeAPIError(w, http.StatusInternalServerError, "data_dir_missing", "node data dir is not configured", nil)
		return
	}
	spec, err := hunt.FreezeRegressionBaseline(dataDir, a.repoRoot(), hunt.RegressionBaseline{
		ID:            strings.TrimSpace(in.BaselineID),
		TargetID:      strings.TrimSpace(in.TargetID),
		CampaignID:    campaignID,
		HarnessSource: strings.TrimSpace(in.HarnessSource),
		PinPath:       strings.TrimSpace(in.PinPath),
		SourceRel:     strings.TrimSpace(in.SourceRel),
		CommitSHA:     strings.TrimSpace(in.CommitSHA),
		KnownBuckets:  known,
		Sanitizer:     strings.TrimSpace(in.Sanitizer),
	}, strings.TrimSpace(in.CorpusDir))
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "baseline_freeze_failed", err.Error(), nil)
		return
	}
	if err := hunt.SaveRegressionOperator(dataDir, spec.ID); err != nil {
		_ = hunt.RemoveRegressionBaseline(dataDir, spec.ID)
		writeAPIError(w, http.StatusInternalServerError, "baseline_freeze_failed", "could not bind operator baseline", nil)
		return
	}
	writeJSON(w, map[string]any{
		"ok":       true,
		"baseline": spec,
		"note":     spec.Note,
	})
}

func (a *app) huntRegressBucketsFromCampaign(ctx context.Context, campaignID string) ([]string, error) {
	findings, err := a.loadCampaignFindings(ctx, campaignID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, f := range findings {
		if b := hunt.KnownBucketsFromFindingDetail(f.FindingType, f.Detail); b != "" {
			out = append(out, b)
		}
	}
	return out, nil
}

func huntHubRejectsCustomerPath() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_CHAIN_MINTING_HUB")))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

func (a *app) ciHuntTokenOK(r *http.Request) (ok bool, configured bool, cfgErr error) {
	tok, cfgErr := ciTokenConfig()
	if cfgErr != nil {
		return false, true, cfgErr
	}
	if tok == "" {
		return false, false, nil
	}
	got := strings.TrimSpace(r.Header.Get("X-Hackme-CI-Token"))
	return secretsEqualConstantTime(got, tok), true, nil
}

func (a *app) handleCIHuntBaseline(w http.ResponseWriter, r *http.Request) {
	extendCIHuntWriteDeadline(w)
	if r.Method != http.MethodPost {
		writeAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed", nil)
		return
	}
	if !a.allowRate("ci_hunt_baseline:"+clientIP(r), 2) {
		writeAPIError(w, http.StatusTooManyRequests, "rate_limited", "rate limited", nil)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	defer r.Body.Close()
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		writeAPIError(w, http.StatusRequestEntityTooLarge, "body_too_large", "request body too large", nil)
		return
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var in ciHuntBaselineRequest
	if err := dec.Decode(&in); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_json", "invalid json or field not allowed for CI: "+err.Error(), nil)
		return
	}
	if dec.More() {
		writeAPIError(w, http.StatusBadRequest, "invalid_json", "trailing data after JSON object", nil)
		return
	}
	campaignID := cleanFuzzID(in.CampaignID, "")
	if campaignID == "" {
		writeAPIError(w, http.StatusBadRequest, "ci_request_invalid", "campaign_id required", nil)
		return
	}
	if strings.TrimSpace(extractReportToken(r)) == "" {
		writeAPIError(w, http.StatusUnauthorized, "report_token_required", "payer report token required", nil)
		return
	}
	if !a.requireFuzzReportAccess(w, r, campaignID, "ci_hunt_baseline") {
		return
	}
	if a.maybeProxyHubPoolFuzzPOST(w, r, campaignID, "/api/ci/hunt/baseline", raw) {
		return
	}
	if a.isCustomerHubPoolMirror(r.Context(), campaignID) {
		a.refreshHubPoolMirrorStatus(r.Context(), campaignID, extractReportToken(r))
	}
	c, err := a.getFuzzCampaign(r.Context(), campaignID)
	if err != nil {
		writeAPIError(w, http.StatusUnauthorized, "report_token_invalid", "invalid report token", nil)
		return
	}
	if !strings.EqualFold(strings.TrimSpace(c.CampaignType), "hunt") {
		writeAPIError(w, http.StatusBadRequest, "ci_request_invalid", "campaign is not a Hunt", nil)
		return
	}
	if !strings.EqualFold(strings.TrimSpace(c.Status), "completed") {
		writeAPIError(w, http.StatusConflict, "hunt_incomplete", "freeze a baseline only after the Hunt completes", nil)
		return
	}
	hub := huntHubRejectsCustomerPath()
	commit := strings.TrimSpace(in.Commit)
	if commit == "" {
		commit = hunt.CommitFromHuntConfig(c.Config)
	}
	gitURL := strings.TrimSpace(in.GitURL)
	if gitURL == "" {
		gitURL = hunt.GitURLFromHuntConfig(c.Config)
	}
	path := strings.TrimSpace(in.Path)
	if path == "" && !hub {
		path = hunt.PathFromHuntConfig(c.Config)
	}
	sourceRel := strings.TrimSpace(in.SourceRel)
	if sourceRel == "" {
		sourceRel = hunt.SourceRelFromHuntConfig(c.Config)
	}
	private := hunt.IsPrivateRepoHunt(c.Config)
	needPin := private || gitURL != "" || path != "" || sourceRel != ""
	var pin *hunt.RepoPinResult
	if needPin {
		ref, verr := hunt.ValidateCustomerRepoRef(hunt.CustomerRepoRef{
			Commit: commit, GitURL: gitURL, Path: path, HubOnly: hub,
		})
		if verr != nil {
			writeAPIError(w, http.StatusBadRequest, "ci_request_invalid", verr.Error(), nil)
			return
		}
		commit, gitURL, path = ref.Commit, ref.GitURL, ref.Path
		if sourceRel != "" {
			if _, serr := hunt.ValidateHireSourceRel(sourceRel); serr != nil {
				writeAPIError(w, http.StatusBadRequest, "ci_request_invalid", serr.Error(), nil)
				return
			}
		}
		pin, err = hunt.PinCustomerReplay(r.Context(), a.repoRoot(), ref)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "pin_failed", "commit pin failed", nil)
			return
		}
	}

	units, truncated, err := a.loadCampaignCorpusUnits(r.Context(), campaignID)
	if err != nil {
		writeAPIError(w, http.StatusConflict, "corpus_unavailable", "hunt corpus is not available to freeze", nil)
		return
	}
	if truncated {
		writeAPIError(w, http.StatusConflict, "corpus_truncated", "hunt corpus exceeds the CI freeze cap", nil)
		return
	}
	rawUnits := make([][]byte, 0, len(units))
	for _, u := range units {
		rawUnits = append(rawUnits, u.Bytes)
	}
	dataDir := a.huntRegressDataDir()
	if dataDir == "" {
		writeAPIError(w, http.StatusInternalServerError, "data_dir_missing", "node data dir is not configured", nil)
		return
	}
	seedID := strings.TrimSpace(strings.ToLower(in.BaselineID))
	if seedID == "" {
		id, ierr := hunt.NewBaselineID()
		if ierr != nil {
			writeAPIError(w, http.StatusInternalServerError, "baseline_freeze_failed", "could not allocate baseline id", nil)
			return
		}
		seedID = id
	}
	if !hunt.ValidBaselineID(seedID) {
		writeAPIError(w, http.StatusBadRequest, "ci_request_invalid", "baseline_id invalid", nil)
		return
	}
	corpusDir, err := hunt.WriteRegressionSeedCorpus(dataDir, seedID, rawUnits)
	if err != nil {
		msg := "hunt corpus cannot be frozen"
		if strings.Contains(err.Error(), "exceeds") {
			msg = err.Error()
		}
		writeAPIError(w, http.StatusConflict, "corpus_unavailable", msg, nil)
		return
	}
	known, err := a.huntRegressBucketsFromCampaign(r.Context(), campaignID)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "campaign_baseline_failed", err.Error(), nil)
		return
	}
	targetID := strings.TrimSpace(toString(c.Config["upstream_target_id"]))
	if targetID == "" {
		targetID = strings.TrimSpace(c.TargetRef)
	}
	spec := hunt.RegressionBaseline{
		ID:           seedID,
		TargetID:     targetID,
		CampaignID:   campaignID,
		KnownBuckets: known,
		CommitSHA:    commit,
		SourceRel:    sourceRel,
	}
	if pin != nil && sourceRel != "" {
		spec.HarnessSource = "inventory"
		spec.PinPath = pin.Path
	} else {
		spec.HarnessSource = "catalog"
	}
	frozen, err := hunt.FreezeRegressionBaseline(dataDir, a.repoRoot(), spec, corpusDir)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "baseline_freeze_failed", "baseline freeze failed", nil)
		return
	}
	var tokenHash string
	if err := a.db.QueryRowContext(r.Context(), `SELECT report_token_hash FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&tokenHash); err != nil {
		writeAPIError(w, http.StatusInternalServerError, "campaign_lookup_failed", "campaign lookup failed", nil)
		return
	}
	owner := hunt.RegressionOwner{
		CampaignID: campaignID,
		TokenHash:  tokenHash,
		GitURL:     gitURL,
		SourceRel:  sourceRel,
		Private:    private,
	}
	if !hub {
		owner.Path = path
	}
	if err := hunt.SaveRegressionOwner(dataDir, frozen.ID, owner); err != nil {
		_ = hunt.RemoveRegressionBaseline(dataDir, frozen.ID)
		writeAPIError(w, http.StatusInternalServerError, "baseline_freeze_failed", "could not bind baseline owner", nil)
		return
	}
	writeJSON(w, map[string]any{
		"ok":       true,
		"baseline": hunt.PublicRegressionBaseline(frozen, &owner),
		"note":     "Baseline, corpus, harness, and report stay on the payer token. CLEAN is frozen-corpus smoke, not a proof the repository is safe.",
	})
}

func (a *app) handleCIHunt(w http.ResponseWriter, r *http.Request) {
	extendCIHuntWriteDeadline(w)
	ciOK, ciConfigured, cfgErr := a.ciHuntTokenOK(r)
	reportTok := extractReportToken(r)
	if r.Method != http.MethodPost {
		writeAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed", nil)
		return
	}
	if !a.allowRate("ci_hunt:"+clientIP(r), 2) {
		writeAPIError(w, http.StatusTooManyRequests, "rate_limited", "rate limited", nil)
		return
	}
	if cfgErr != nil {
		log.Printf("ci_hunt: refusing requests: %v", cfgErr)
		writeAPIError(w, http.StatusServiceUnavailable, "ci_token_misconfigured", "CI token is misconfigured on this node", nil)
		return
	}
	if !ciConfigured && reportTok == "" {
		http.NotFound(w, r)
		return
	}
	if !ciOK && reportTok == "" {
		w.Header().Set("WWW-Authenticate", `X-Hackme-CI-Token realm="hackme-ci"`)
		http.Error(w, "ci authentication required", http.StatusUnauthorized)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	defer r.Body.Close()
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		writeAPIError(w, http.StatusRequestEntityTooLarge, "body_too_large", "request body too large", nil)
		return
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var in ciHuntRequest
	if err := dec.Decode(&in); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_json", "invalid json or field not allowed for CI: "+err.Error(), nil)
		return
	}
	if dec.More() {
		writeAPIError(w, http.StatusBadRequest, "invalid_json", "trailing data after JSON object", nil)
		return
	}
	baselineID := strings.TrimSpace(strings.ToLower(in.BaselineID))
	if !hunt.ValidBaselineID(baselineID) {
		writeAPIError(w, http.StatusBadRequest, "ci_request_invalid", "baseline_id required", nil)
		return
	}
	label := strings.TrimSpace(in.Label)
	if label == "" {
		label = "ci"
	}
	if !ciLabelRE.MatchString(label) || strings.Contains(label, "..") {
		writeAPIError(w, http.StatusBadRequest, "ci_request_invalid", "label: use [A-Za-z0-9._/#:@-], max 100", nil)
		return
	}
	title := ciCleanTitle(in.Title)
	if title == "" {
		title = "Hunt regression " + baselineID
	}

	dataDir := a.huntRegressDataDir()
	spec, corpusDir, err := hunt.LoadRegressionBaseline(dataDir, baselineID)
	if err != nil {
		if a.maybeProxyMissingHubPoolCIReplay(w, r, "/api/ci/hunt", raw) {
			return
		}
		writeAPIError(w, http.StatusNotFound, "baseline_not_found", "regression baseline not found", nil)
		return
	}
	owner, err := hunt.LoadRegressionOwner(dataDir, baselineID)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "baseline_not_found", "regression baseline not found", nil)
		return
	}
	if owner != nil {
		payerOK := reportTok != "" && secretsEqualConstantTime(hunt.TokenHashHex(reportTok), owner.TokenHash)
		hub := huntHubRejectsCustomerPath()
		if !payerOK && (hub || !ciOK) {
			writeAPIError(w, http.StatusNotFound, "baseline_not_found", "regression baseline not found", nil)
			return
		}
		if strings.TrimSpace(in.Commit) == "" && strings.TrimSpace(in.GitURL) == "" && strings.TrimSpace(in.Path) == "" && owner.Private {
			writeAPIError(w, http.StatusBadRequest, "ci_request_invalid", "commit pin required", nil)
			return
		}
		if strings.TrimSpace(in.Commit) != "" || strings.TrimSpace(in.GitURL) != "" || strings.TrimSpace(in.Path) != "" || owner.Private {
			gitURL := strings.TrimSpace(in.GitURL)
			if gitURL == "" {
				gitURL = owner.GitURL
			}
			path := strings.TrimSpace(in.Path)
			if path == "" && !hub {
				path = owner.Path
			}
			commit := strings.TrimSpace(in.Commit)
			if commit == "" {
				commit = spec.CommitSHA
			}
			ref, verr := hunt.ValidateCustomerRepoRef(hunt.CustomerRepoRef{
				Commit: commit, GitURL: gitURL, Path: path, HubOnly: hub,
			})
			if verr != nil {
				writeAPIError(w, http.StatusBadRequest, "ci_request_invalid", verr.Error(), nil)
				return
			}
			pin, perr := hunt.PinCustomerReplay(r.Context(), a.repoRoot(), ref)
			if perr != nil {
				writeAPIError(w, http.StatusBadRequest, "pin_failed", "commit pin failed", nil)
				return
			}
			sourceRel := spec.SourceRel
			if sourceRel == "" {
				sourceRel = owner.SourceRel
			}
			spec, err = hunt.CustomerReplaySpec(spec, pin, ref.Commit, sourceRel)
			if err != nil {
				writeAPIError(w, http.StatusBadRequest, "harness_rebuild_failed", "harness rebuild failed", nil)
				return
			}
		}
	} else if !ciOK {
		w.Header().Set("WWW-Authenticate", `X-Hackme-CI-Token realm="hackme-ci"`)
		http.Error(w, "ci authentication required", http.StatusUnauthorized)
		return
	} else if strings.TrimSpace(in.Commit) != "" || strings.TrimSpace(in.GitURL) != "" || strings.TrimSpace(in.Path) != "" {
		writeAPIError(w, http.StatusBadRequest, "ci_request_invalid", "admin baselines replay from the frozen pin; customer repo fields need a payer baseline", nil)
		return
	}

	ciDigMu.Lock()
	hour, day, hmcDay, err := a.ciUsage(r.Context(), time.Now())
	if err != nil {
		ciDigMu.Unlock()
		writeAPIError(w, http.StatusInternalServerError, "ci_usage_failed", "could not read CI usage", nil)
		return
	}
	maxHour := envIntOr("HACKME_CI_MAX_PER_HOUR", ciDefaultPerHour)
	maxDay := envIntOr("HACKME_CI_MAX_PER_DAY", ciDefaultPerDay)
	maxHMC := envFloatOr("HACKME_CI_MAX_HMC_PER_DAY", ciDefaultHMCDay)
	caps := map[string]any{
		"used_hour": hour, "max_per_hour": maxHour,
		"used_day": day, "max_per_day": maxDay,
		"hmc_day": hmcDay, "max_hmc_per_day": maxHMC, "requested_hmc": 0,
	}
	switch {
	case hour >= maxHour:
		ciDigMu.Unlock()
		writeAPIError(w, http.StatusTooManyRequests, "ci_cap_exceeded", "CI hourly order cap reached", caps)
		return
	case day >= maxDay:
		ciDigMu.Unlock()
		writeAPIError(w, http.StatusTooManyRequests, "ci_cap_exceeded", "CI daily order cap reached", caps)
		return
	}
	campaignID, reportToken, err := a.reserveHuntRegressCampaign(r.Context(), title, ciOwnerPrefix+label, spec)
	ciDigMu.Unlock()
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "regress_store_failed", err.Error(), nil)
		return
	}

	wall := time.Duration(envIntOr("HACKME_HUNT_REGRESS_WALL_SEC", 90)) * time.Second
	if wall < 15*time.Second {
		wall = 15 * time.Second
	}
	if wall > 5*time.Minute {
		wall = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(r.Context(), wall+30*time.Second)
	defer cancel()

	harness, err := hunt.ResolveRegressionHarness(ctx, a.repoRoot(), spec)
	if err != nil {
		a.failHuntRegressCampaign(ctx, campaignID, "harness_rebuild_failed")
		writeAPIError(w, http.StatusBadRequest, "harness_rebuild_failed", err.Error(), nil)
		return
	}
	rep, err := hunt.ReplayRegressionCorpus(ctx, harness, corpusDir, spec.KnownBuckets, wall)
	if err != nil {
		a.failHuntRegressCampaign(ctx, campaignID, "regress_replay_failed")
		writeAPIError(w, http.StatusInternalServerError, "regress_replay_failed", err.Error(), nil)
		return
	}
	rep.BaselineID = spec.ID
	rep.TargetID = spec.TargetID
	rep.HarnessPath = harness

	if !rep.Complete {
		a.failHuntRegressCampaign(ctx, campaignID, "regress_replay_incomplete")
		writeAPIError(w, http.StatusConflict, "regress_replay_incomplete", "hunt regression replay did not finish", map[string]any{
			"campaign_id":  campaignID,
			"complete":     false,
			"replayed":     rep.Replayed,
			"corpus_files": rep.CorpusFiles,
		})
		return
	}

	if err := a.finishHuntRegressCampaign(ctx, campaignID, spec, rep); err != nil {
		a.failHuntRegressCampaign(ctx, campaignID, "regress_store_failed")
		writeAPIError(w, http.StatusInternalServerError, "regress_store_failed", err.Error(), nil)
		return
	}
	log.Printf("ci action=hunt_regress ip=%s owner=%s baseline=%s campaign=%s new=%d known=%d complete=%t",
		clientIP(r), logsafe.ID(ciOwnerPrefix+label), logsafe.ID(baselineID), logsafe.ID(campaignID),
		rep.NewCrashes, rep.KnownCrashes, rep.Complete)

	resp := map[string]any{
		"ok":                    true,
		"campaign_id":           campaignID,
		"customer_report_token": reportToken,
		"baseline_id":           spec.ID,
		"hunt_package":          hunt.RegressPackageKey,
		"replayed":              rep.Replayed,
		"new_crashes":           rep.NewCrashes,
		"known_crashes":         rep.KnownCrashes,
		"hygiene":               rep.Hygiene,
		"complete":              rep.Complete,
		"assurance_note":        rep.AssuranceNote,
		"pool_distributed":      false,
		"budget_hmc":            0,
	}
	mergeDeliverableURLs(resp, campaignID)
	if owner != nil {
		resp["baseline"] = hunt.PublicRegressionBaseline(spec, owner)
		resp["pass"] = rep.NewCrashes == 0 && rep.Complete
	}
	writeJSON(w, resp)
}

func huntRegressConfig(spec hunt.RegressionBaseline) map[string]any {
	return map[string]any{
		"hunt_regress":       true,
		"hunt_package":       hunt.RegressPackageKey,
		"upstream_target_id": spec.TargetID,
		"baseline_id":        spec.ID,
		"corpus_sha256":      spec.CorpusSHA256,
		"pool_distributed":   false,
		"budget_hmc":         0,
		"check_semantics":    "native_crash",
		"public_proof":       false,
	}
}

func (a *app) reserveHuntRegressCampaign(ctx context.Context, title, owner string, spec hunt.RegressionBaseline) (string, string, error) {
	var idb [8]byte
	if _, err := rand.Read(idb[:]); err != nil {
		return "", "", err
	}
	id := cleanFuzzID("hunt-regress-"+hex.EncodeToString(idb[:]), "hunt-regress")
	token := newReportToken()
	now := time.Now().Unix()
	summary := map[string]any{
		"runs_done":             0,
		"executions":            0,
		"hunt_regress":          true,
		"hunt_regress_complete": false,
		"assurance_note":        spec.Note,
	}
	_, err := a.db.ExecContext(ctx,
		`INSERT INTO fuzz_campaigns
		 (id, campaign_type, status, title, description, owner_ref, task_id, target_ref, budget_runs, budget_seconds, config_json, summary_json, report_token_hash, report_token_issued_at, created_at, started_at, completed_at)
		 VALUES (?, 'hunt', 'running', ?, '', ?, '', ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)`,
		id, title, owner, spec.TargetID, spec.CorpusFiles, 0, marshalMapJSON(huntRegressConfig(spec)), marshalMapJSON(summary),
		reportTokenHash(token), now, now, now)
	if err != nil {
		return "", "", err
	}
	return id, token, nil
}

func (a *app) failHuntRegressCampaign(ctx context.Context, campaignID, reason string) {
	if a == nil || a.db == nil || strings.TrimSpace(campaignID) == "" {
		return
	}
	now := time.Now().Unix()
	summary := map[string]any{
		"runs_done":             0,
		"hunt_regress":          true,
		"hunt_regress_complete": false,
		"hunt_regress_error":    reason,
	}
	_, _ = a.db.ExecContext(ctx,
		`UPDATE fuzz_campaigns SET status='failed', summary_json=?, completed_at=? WHERE id=?`,
		marshalMapJSON(summary), now, campaignID)
}

func (a *app) finishHuntRegressCampaign(ctx context.Context, campaignID string, spec hunt.RegressionBaseline, rep hunt.RegressionResult) error {
	if !rep.Complete {
		return errHuntRegressIncomplete
	}
	now := time.Now().Unix()
	summary := map[string]any{
		"runs_done":                  rep.Replayed,
		"executions":                 rep.Replayed,
		"hunt_regress":               true,
		"hunt_regress_complete":      rep.Complete,
		"hunt_regress_new_crashes":   rep.NewCrashes,
		"hunt_regress_known_crashes": rep.KnownCrashes,
		"hunt_regress_hygiene":       rep.Hygiene,
		"hunt_regress_new_buckets":   rep.NewBuckets,
		"hunt_regress_known_buckets": rep.KnownBuckets,
		"corpus_files":               rep.CorpusFiles,
		"assurance_note":             rep.AssuranceNote,
	}
	_, err := a.db.ExecContext(ctx,
		`UPDATE fuzz_campaigns SET status='completed', budget_runs=?, budget_seconds=?, summary_json=?, completed_at=? WHERE id=?`,
		rep.CorpusFiles, int(rep.Replayed), marshalMapJSON(summary), now, campaignID)
	if err != nil {
		return err
	}
	for _, hit := range rep.Hits {
		if hit.Bucket == "" && !hit.Hygiene {
			continue
		}
		if err := a.insertHuntRegressFinding(ctx, campaignID, spec.TargetID, hit, now); err != nil {
			return err
		}
	}
	return nil
}

func (a *app) insertHuntRegressFinding(ctx context.Context, campaignID, targetID string, hit hunt.RegressionHit, now int64) error {
	var idb [8]byte
	if _, err := rand.Read(idb[:]); err != nil {
		return err
	}
	ft, sev, title := "native_crash", "high", "Hunt regression crash on "+targetID
	if hit.Hygiene {
		ft, sev, title = "sanitizer_informational", "info", "Hunt regression hygiene on "+targetID
	} else if strings.Contains(hit.Trap, "heap-buffer-overflow") || strings.Contains(hit.Trap, "use-after-free") || strings.Contains(hit.Trap, "double-free") {
		sev = "critical"
	}
	detail := map[string]any{
		"trap":               hit.Trap,
		"stable_crash_key":   hit.Bucket,
		"hunt_regress_new":   hit.New,
		"hunt_regress_known": hit.Known,
		"input_sha256":       hit.InputSHA256,
	}
	_, err := a.db.ExecContext(ctx,
		`INSERT INTO fuzz_findings (id, campaign_id, finding_type, severity, title, input_sha256, artifact_path, repro_cmd, detail_json, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, '', '', ?, ?)`,
		"hr-"+hex.EncodeToString(idb[:]), campaignID, ft, sev, title, hit.InputSHA256, marshalMapJSON(detail), now)
	return err
}

func huntRegressGateOverride(c fuzzCampaign, crashCrit, crashHigh, crashScore, crashCount int, verdict string) (int, int, int, int, string, bool) {
	if !huntRegressCampaign(c.Config) {
		return crashCrit, crashHigh, crashScore, crashCount, verdict, false
	}
	complete := false
	if v, ok := c.Summary["hunt_regress_complete"].(bool); ok {
		complete = v
	}
	newN := intFromAny(c.Summary["hunt_regress_new_crashes"])
	if !complete || intFromAny(c.Summary["runs_done"]) <= 0 {
		return 0, 0, 0, 0, "incomplete", true
	}
	if newN <= 0 {
		return 0, 0, 0, 0, "clean", true
	}
	// New crash-class fails the gate. Severity stays at least high so the
	// default max_critical=0&max_high=0 query still fails closed.
	if crashCrit > 0 {
		return crashCrit, crashHigh, crashScore, newN, "fail_critical", true
	}
	return 0, newN, newN * 40, newN, "fail_high", true
}
