package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"hackme/internal/chain"
	"hackme/internal/fuzzescrow"
	"hackme/internal/hunt"
	"hackme/internal/poolsync"
)

func scrubHuntResponseCampaign(c fuzzCampaign) fuzzCampaign {
	if !strings.EqualFold(strings.TrimSpace(c.CampaignType), "hunt") {
		return c
	}
	if c.Config != nil {
		c.Config = hunt.CloneConfigMap(c.Config)
		hunt.StripCoordinatorRepoPaths(c.Config)
	}
	if c.Summary != nil {
		c.Summary = hunt.CloneConfigMap(c.Summary)
		hunt.StripCoordinatorRepoPaths(c.Summary)
	}
	return c
}

func (a *app) handleHuntAPI(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/hunt")
	path = strings.Trim(path, "/")
	switch {
	case path == "packages" && r.Method == http.MethodGet:
		a.handleHuntPackages(w, r)
	case path == "targets" && r.Method == http.MethodGet:
		a.handleHuntTargets(w, r)
	case path == "inventory" && r.Method == http.MethodPost:
		a.handleHuntInventory(w, r)
	case path == "repo/pin" && r.Method == http.MethodPost:
		a.handleHuntRepoPin(w, r)
	case path == "harness/build" && r.Method == http.MethodPost:
		a.handleHuntHarnessBuild(w, r)
	case path == "harness/publish" && r.Method == http.MethodPost:
		a.handleHuntHarnessPublish(w, r)
	case strings.HasPrefix(path, "harness/") && r.Method == http.MethodGet:
		a.handleHuntHarnessGet(w, r, strings.TrimPrefix(path, "harness/"))
	case path == "template/preview" && r.Method == http.MethodPost:
		a.handleHuntTemplatePreview(w, r)
	case path == "pack-suggest" && r.Method == http.MethodPost:
		a.handleHuntPackSuggest(w, r)
	case path == "campaigns/one-shot" && r.Method == http.MethodPost:
		a.handleHuntCampaignOneShot(w, r)
	case path == "campaigns" && r.Method == http.MethodPost:
		a.handleHuntCampaignCreate(w, r)
	case path == "regression/baseline" && r.Method == http.MethodPost:
		a.handleHuntRegressionBaseline(w, r)
	case path == "differential" && r.Method == http.MethodPost:
		a.handleHuntDifferential(w, r)
	case strings.HasSuffix(path, "/run-local") && r.Method == http.MethodPost:
		id, ok := huntRunLocalCampaignID(path)
		if !ok {
			writeAPIError(w, http.StatusNotFound, "not_found", "unknown hunt route", nil)
			return
		}
		a.handleHuntCampaignRunLocal(w, r, id)
	default:
		writeAPIError(w, http.StatusNotFound, "not_found", "unknown hunt route", nil)
	}
}

func (a *app) handleHuntPackages(w http.ResponseWriter, r *http.Request) {
	if !a.allowRate("hunt_packages:"+clientIP(r), allowRatePublicOrLoopback(r, 20, 240)) {
		writeAPIError(w, http.StatusTooManyRequests, "rate_limited", "rate limited", nil)
		return
	}
	pkgs := hunt.PublicPackages()
	note := "Hunt uses 50/50 escrow — see docs/HUNT_ECONOMICS.md. Default Hunt is ASAN. hunt_harness pins a commit, builds one C/C++ harness on the hub or customer node, then runs Hunt Lite. hunt_diff is a paid coordinator-rechecked was/became smoke, not equivalence."
	if adminAuthEnabled() && adminRequestAuthed(r) {
		pkgs = hunt.Packages()
		note = "Hunt uses 50/50 escrow — see docs/HUNT_ECONOMICS.md. Default Hunt is ASAN. hunt_msan is an explicit triage SKU. hunt_harness pins a commit, builds one C/C++ harness on the hub or customer node, then runs Hunt Lite. hunt_diff is a paid coordinator-rechecked was/became smoke, not equivalence."
	}
	writeJSON(w, map[string]any{
		"ok":       true,
		"packages": pkgs,
		"note":     note,
	})
}

func (a *app) handleHuntTargets(w http.ResponseWriter, r *http.Request) {
	if !a.allowRate("hunt_targets:"+clientIP(r), allowRatePublicOrLoopback(r, 20, 240)) {
		writeAPIError(w, http.StatusTooManyRequests, "rate_limited", "rate limited", nil)
		return
	}
	root := a.repoRoot()
	targets, err := hunt.ListCatalogTargets(root, 0)
	if err != nil {
		// Soft-fail: Orders UI must still load; empty catalog is recoverable.
		writeJSON(w, map[string]any{
			"ok":      true,
			"targets": []any{},
			"count":   0,
			"warning": "targets_unavailable",
			"detail":  err.Error(),
		})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "targets": targets, "count": len(targets)})
}

func (a *app) handleHuntInventory(w http.ResponseWriter, r *http.Request) {
	if !requireAdminAuthStrict(w, r) {
		return
	}
	logAdminAction(r, "hunt_inventory")
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	defer r.Body.Close()
	var req hunt.InventoryRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_json", "invalid json", nil)
		return
	}
	res, err := hunt.ScanInventory(a.repoRoot(), req.Path, req.MaxFiles, req.MaxDepth)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "inventory_failed", err.Error(), nil)
		return
	}
	suggestions := hunt.SuggestPacksForInventory(res)
	writeJSON(w, map[string]any{"ok": true, "inventory": res, "pack_suggestions": suggestions})
}

func (a *app) handleHuntPackSuggest(w http.ResponseWriter, r *http.Request) {
	if !requireAdminAuthStrict(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	defer r.Body.Close()
	var req struct {
		Path          string `json:"path"`
		SourceRel     string `json:"source_rel"`
		ContentSample string `json:"content_sample"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_json", "invalid json", nil)
		return
	}
	sourceRel := strings.TrimSpace(req.SourceRel)
	if sourceRel == "" {
		sourceRel = strings.TrimSpace(req.Path)
	}
	if sourceRel == "" {
		writeAPIError(w, http.StatusBadRequest, "path_required", "source_rel or path required", nil)
		return
	}
	sample := strings.TrimSpace(req.ContentSample)
	if sample == "" && strings.TrimSpace(req.Path) != "" {
		if b, err := hunt.SafeReadFileUnder(a.repoRoot(), req.Path); err == nil {
			if len(b) > 4096 {
				b = b[:4096]
			}
			sample = string(b)
		}
	}
	suggestions := hunt.SuggestPacksForPath(sourceRel, sample)
	writeJSON(w, map[string]any{"ok": true, "pack_suggestions": suggestions, "source_rel": sourceRel})
}

func (a *app) handleHuntCampaignCreate(w http.ResponseWriter, r *http.Request) {
	if !requireFuzzCampaignCreateAuth(w, r) {
		return
	}
	if hasValidAdminAuth(r) {
		logAdminAction(r, "hunt_campaign_create")
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	defer r.Body.Close()
	var req hunt.CreateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_json", "invalid json", nil)
		return
	}
	if a.tryCustomerPoolHuntViaHub(w, r, req) {
		return
	}
	// The minting hub does not forward to itself. Admin /api/hunt/campaigns
	// must still reject a customer filesystem or inventory path for pool Hunt.
	if envBool("HACKME_CHAIN_MINTING_HUB", false) && req.PoolDistributed {
		if code, message, rejected := customerHubHuntCreateRejected(req); rejected {
			writeAPIError(w, http.StatusBadRequest, code, message, nil)
			return
		}
	}
	a.serveHuntCampaignCreate(w, r, req, "")
}

func (a *app) serveHuntCampaignCreatePoolHub(w http.ResponseWriter, r *http.Request, owner string) {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	defer r.Body.Close()
	var req hunt.CreateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_json", "invalid json", nil)
		return
	}
	hire := false
	diff := false
	if pkg, err := hunt.ResolveHuntCreatePackage(req); err == nil {
		hire = hunt.IsHirePackage(pkg)
		diff = hunt.IsDiffPackage(pkg)
	}
	hubPin := hire || (diff && hunt.DiffCommitBuildRequested(req))
	// Hub pool never PinRepo's customer path. Catalog Hunt still rejects git_url.
	// hunt_harness, and hunt_diff with two full commit pins, may clone a public
	// git URL on the hub. Workers never receive the tree. Customer paths stay rejected.
	if req.Repo != nil && strings.TrimSpace(req.Repo.Path) != "" {
		writeAPIError(w, http.StatusBadRequest, "hub_local_repo_unsupported",
			"hub pool Hunt rejects a customer path and inventory.path for Lite/Standard/Heavy — compiled harness attach is not a Start path. Use catalog:true + target_id, or hunt_harness / two-commit hunt_diff with a public git_url + commit pin", nil)
		return
	}
	if req.Repo != nil && strings.TrimSpace(req.Repo.GitURL) != "" && !hubPin {
		writeAPIError(w, http.StatusBadRequest, "hub_local_repo_unsupported",
			"hub pool Hunt rejects a customer git_url for Lite/Standard/Heavy — compiled harness attach is not a Start path. Use catalog:true + target_id, or hunt_harness / two-commit hunt_diff with a public git_url + commit pin", nil)
		return
	}
	if hubPin && req.Repo != nil && strings.TrimSpace(req.Repo.GitURL) != "" {
		if err := hunt.ValidateHireHubGitURL(req.Repo.GitURL); err != nil {
			writeAPIError(w, http.StatusBadRequest, "hub_git_url_rejected", "git_url rejected", nil)
			return
		}
	}
	if strings.TrimSpace(req.SourceRel) != "" {
		if _, err := hunt.ValidateHireSourceRel(req.SourceRel); err != nil && (hire || hubPin) {
			writeAPIError(w, http.StatusBadRequest, "source_rel_rejected", "source_rel rejected", nil)
			return
		}
		if !hire && !hubPin && (strings.Contains(req.SourceRel, "..") || strings.HasPrefix(strings.TrimSpace(req.SourceRel), "/")) {
			writeAPIError(w, http.StatusBadRequest, "source_rel_rejected", "source_rel rejected", nil)
			return
		}
	}
	if req.Inventory != nil && strings.TrimSpace(req.Inventory.Path) != "" {
		writeAPIError(w, http.StatusBadRequest, "hub_inventory_path_unsupported",
			"hub pool Hunt rejects a customer path and inventory.path for Lite/Standard/Heavy — compiled harness attach is not a Start path. Use catalog:true + target_id", nil)
		return
	}
	if !hire && !diff && (strings.TrimSpace(req.HarnessHash) != "" || strings.TrimSpace(req.HarnessContentSHA256) != "") {
		writeAPIError(w, http.StatusBadRequest, "hub_harness_attach_unsupported",
			"hub pool Hunt rejects compiled harness_hash attach for Lite/Standard/Heavy — compiled harness attach is not a Start path. Use catalog:true + target_id, or hunt_harness / two-commit hunt_diff with a public git_url + commit pin", nil)
		return
	}
	if strings.TrimSpace(req.LeftHarness) != "" || strings.TrimSpace(req.RightHarness) != "" || strings.TrimSpace(req.CorpusDir) != "" {
		writeAPIError(w, http.StatusBadRequest, "hub_diff_path_unsupported",
			"hub differential cannot accept local harness paths or corpus_dir — use catalog target ids or published harness hashes", nil)
		return
	}
	req.PoolDistributed = true
	req.OwnerRef = owner
	a.serveHuntCampaignCreate(w, r, req, owner)
}

func (a *app) serveHuntCampaignCreate(w http.ResponseWriter, r *http.Request, req hunt.CreateRequest, hubOwner string) {
	// Paid/customer Hunt compile and pin must ignore desk isolate/sandbox opt-out.
	defer hunt.WithForcedHuntCage()()
	root := a.repoRoot()
	cfgMap, title, err := hunt.CampaignConfig(r.Context(), root, req)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_hunt_config", err.Error(), nil)
		return
	}
	if hubOwner != "" {
		cfgMap["hub_pool"] = true
		if hunt.IsDiffHunt(cfgMap) {
			// Paid differential stays on hub/coordinator recheck. Pool workers
			// must not execute it or self-report a customer-facing divergence.
			cfgMap["pool_distributed"] = false
			cfgMap["hunt_diff_pool"] = false
			cfgMap["hunt_local_runner"] = true
		} else {
			cfgMap["pool_distributed"] = true
		}
	}
	if hunt.IsDiffHunt(cfgMap) {
		if truthy(cfgMap["hunt_diff_commit_build"]) {
			if err := a.publishPaidDiffCommitHarnesses(r.Context(), cfgMap); err != nil {
				writeAPIError(w, http.StatusBadRequest, "diff_harness_build_failed", err.Error(), nil)
				return
			}
		}
		if err := a.ensurePaidDiffHarnessesReady(r.Context(), cfgMap); err != nil {
			writeAPIError(w, http.StatusBadRequest, "diff_harness_missing", err.Error(), nil)
			return
		}
	}
	budgetHMC, shards, _, err := hunt.BudgetForCreate(req)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_hunt_budget", err.Error(), nil)
		return
	}
	// Fail closed before escrow: publish-token coordinator rejects budget_runs above cap
	// (field report: hunt_heavy 12000 / default cap 2048 → silent running + never on pool).
	if poolDistributedCampaign(cfgMap) && rejectIfExceedsOrdersPublishCaps(w, shards, 86400) {
		return
	}
	id := cleanFuzzID(req.ID, "hunt")
	ownerRef := strings.TrimSpace(req.OwnerRef)
	if hubOwner != "" {
		ownerRef = hubOwner
	}
	// Do not derive owner_ref from campaign id (spoofable/predictable under shared publish token).
	// Default to this node's own wallet address: the customer's identity, not guessable from
	// the campaign, and the CLI's default `hunt create` then works (it sent none → 400).
	if ownerRef == "" {
		ownerRef = a.defaultOrdersOwnerRef()
	}
	if ownerRef == "" && poolDistributedCampaign(cfgMap) {
		writeAPIError(w, http.StatusBadRequest, "owner_ref_required",
			"pool_distributed Hunt requires owner_ref (not derived from campaign id)", nil)
		return
	}
	if hunt.IsHireHunt(cfgMap) {
		if hash := strings.TrimSpace(toString(cfgMap["harness_hash"])); hash != "" && ownerRef != "" {
			if err := hunt.BindHireHarnessOwner(root, hash, ownerRef); err != nil {
				writeAPIError(w, http.StatusConflict, "harness_owner_mismatch", "harness_hash is bound to another owner", nil)
				return
			}
		}
	}
	now := time.Now().Unix()
	reportToken := newReportToken()
	reportTokenHashHex := reportTokenHash(reportToken)
	status := strings.TrimSpace(strings.ToLower(req.Status))
	if status == "" {
		status = "planned"
	}
	if !allowedCampaignStatus(status) {
		writeAPIError(w, http.StatusBadRequest, "invalid_status", "invalid status", nil)
		return
	}
	if a.escrowV2OpenRequired(r.Context()) {
		status = escrowV2CampaignPending
	}
	startedAt := int64(0)
	if status == "running" {
		startedAt = now
	}
	budgetSeconds := 86400
	if !poolDistributedCampaign(cfgMap) {
		budgetSeconds = hunt.LocalRunTimeLimitFromConfig(cfgMap, hunt.PackageKeyFromConfig(cfgMap))
		if budgetSeconds < 3600 {
			budgetSeconds = 3600
		}
	}
	cfg := marshalMapJSON(cfgMap)
	initialSummary := map[string]any{"hunt_depth": hunt.DepthSummaryForConfig(cfgMap)}
	err = execContextRetryBusy(r.Context(), a.db,
		`INSERT INTO fuzz_campaigns
		 (id, campaign_type, status, title, description, owner_ref, task_id, target_ref, budget_runs, budget_seconds, config_json, summary_json, report_token_hash, report_token_issued_at, created_at, started_at, completed_at)
		 VALUES (?, 'hunt', ?, ?, '', ?, '', ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)`,
		id, status, title, ownerRef, cfgMap["upstream_target_id"], shards, budgetSeconds, cfg, marshalMapJSON(initialSummary), reportTokenHashHex, now, now, startedAt)
	if err != nil {
		writeAPIError(w, http.StatusConflict, "create_failed", "campaign create failed", map[string]any{"detail": err.Error()})
		return
	}
	if poolDistributedCampaign(cfgMap) && hubOwner == "" && !poolSyncCoordinatorConfigured() && ordersHubURL() == "" {
		_, _ = a.db.ExecContext(r.Context(), `DELETE FROM fuzz_campaigns WHERE id=?`, id)
		writeAPIError(w, http.StatusBadRequest, "pool_coordinator_required",
			"pool_distributed requires HACKME_POOL_COORDINATOR_URL or HACKME_ORDERS_HUB_URL", nil)
		return
	}
	var escrow *chain.FuzzEscrowRow
	if hubOwner != "" {
		if fundErr := a.ensureOrdersPrepaidForBudget(r.Context(), hubOwner, budgetHMC); fundErr != nil {
			_, _ = a.db.ExecContext(r.Context(), `DELETE FROM fuzz_campaigns WHERE id=?`, id)
			writeOrdersAutoFundOrEscrowFailed(w, fundErr)
			return
		}
		if hunt.IsHireHunt(cfgMap) && poolDistributedCampaign(cfgMap) {
			if pubErr := a.publishHireHarnessBeforeEscrow(r.Context(), cfgMap); pubErr != nil {
				_, _ = a.db.ExecContext(r.Context(), `DELETE FROM fuzz_campaigns WHERE id=?`, id)
				writeAPIError(w, http.StatusBadRequest, "harness_publish_failed", pubErr.Error(), nil)
				return
			}
			cfg = marshalMapJSON(cfgMap)
			_, _ = a.db.ExecContext(r.Context(), `UPDATE fuzz_campaigns SET config_json=? WHERE id=?`, cfg, id)
		}
		if a.escrowV2OpenRequired(r.Context()) && poolDistributedCampaign(cfgMap) {
			if pubErr := a.publishHuntHarnessForConfig(r.Context(), cfgMap); pubErr != nil {
				_, _ = a.db.ExecContext(r.Context(), `DELETE FROM fuzz_campaigns WHERE id=?`, id)
				writeAPIError(w, http.StatusBadRequest, "harness_publish_failed", pubErr.Error(), nil)
				return
			}
			cfg = marshalMapJSON(cfgMap)
			_, _ = a.db.ExecContext(r.Context(), `UPDATE fuzz_campaigns SET config_json=? WHERE id=?`, cfg, id)
		}
		cfgMap["escrow_split"] = fuzzescrow.EscrowSplit5050
		cfgMap["budget_shards"] = shards
		if a.finishEscrowV2ClientOpen(w, r, id, hubOwner, budgetHMC, shards, fuzzescrow.EscrowSplit5050, huntEscrowV2FeeAsset(cfgMap), "hunt", title, toString(cfgMap["upstream_target_id"]), "", reportToken, reportTokenHashHex, cfgMap) {
			return
		}
		escrow, err = a.chain.OpenFuzzEscrowForOwner(r.Context(), id, hubOwner, budgetHMC, shards, fuzzescrow.EscrowSplit5050, chain.FeeAssetHMC)
		if err != nil {
			_, _ = a.db.ExecContext(r.Context(), `DELETE FROM fuzz_campaigns WHERE id=?`, id)
			writeFuzzEscrowFailed(w, err)
			return
		}
	} else {
		if _, fundErr := a.ensureOrdersSpendableForBudget(r.Context(), budgetHMC); fundErr != nil {
			_, _ = a.db.ExecContext(r.Context(), `DELETE FROM fuzz_campaigns WHERE id=?`, id)
			writeOrdersAutoFundOrEscrowFailed(w, fundErr)
			return
		}
		if hunt.IsHireHunt(cfgMap) && poolDistributedCampaign(cfgMap) {
			if pubErr := a.publishHireHarnessBeforeEscrow(r.Context(), cfgMap); pubErr != nil {
				_, _ = a.db.ExecContext(r.Context(), `DELETE FROM fuzz_campaigns WHERE id=?`, id)
				writeAPIError(w, http.StatusBadRequest, "harness_publish_failed", pubErr.Error(), nil)
				return
			}
			cfg = marshalMapJSON(cfgMap)
			_, _ = a.db.ExecContext(r.Context(), `UPDATE fuzz_campaigns SET config_json=? WHERE id=?`, cfg, id)
		}
		if a.escrowV2OpenRequired(r.Context()) && poolDistributedCampaign(cfgMap) {
			if pubErr := a.publishHuntHarnessForConfig(r.Context(), cfgMap); pubErr != nil {
				_, _ = a.db.ExecContext(r.Context(), `DELETE FROM fuzz_campaigns WHERE id=?`, id)
				writeAPIError(w, http.StatusBadRequest, "harness_publish_failed", pubErr.Error(), nil)
				return
			}
			cfg = marshalMapJSON(cfgMap)
			_, _ = a.db.ExecContext(r.Context(), `UPDATE fuzz_campaigns SET config_json=? WHERE id=?`, cfg, id)
		}
		cfgMap["escrow_split"] = fuzzescrow.EscrowSplit5050
		cfgMap["budget_shards"] = shards
		if a.finishEscrowV2ClientOpen(w, r, id, "", budgetHMC, shards, fuzzescrow.EscrowSplit5050, huntEscrowV2FeeAsset(cfgMap), "hunt", title, toString(cfgMap["upstream_target_id"]), "", reportToken, reportTokenHashHex, cfgMap) {
			return
		}
		escrow, err = a.chain.OpenFuzzEscrowWithFee(r.Context(), id, budgetHMC, shards, fuzzescrow.EscrowSplit5050, toString(cfgMap["fee_asset"]))
		if err != nil {
			_, _ = a.db.ExecContext(r.Context(), `DELETE FROM fuzz_campaigns WHERE id=?`, id)
			writeFuzzEscrowFailed(w, err)
			return
		}
	}
	// Economics v2: escrow row holds post-fee budget; pool sync/fingerprint compare
	// against config budget_hmc — stamp the locked amount, keep customer price aside.
	stampEscrowBudgetClaim(cfgMap, budgetHMC, escrow)
	cfgMap["escrow_split"] = fuzzescrow.EscrowSplit5050
	cfgMap["budget_shards"] = shards
	cfg = marshalMapJSON(cfgMap)
	_, _ = a.db.ExecContext(r.Context(), `UPDATE fuzz_campaigns SET config_json=? WHERE id=?`, cfg, id)
	c, err := a.getFuzzCampaign(r.Context(), id)
	if err != nil {
		a.rollbackNewCampaignEscrow(r.Context(), id)
		writeAPIError(w, http.StatusInternalServerError, "load_failed", "campaign created but readback failed", nil)
		return
	}
	resp := map[string]any{
		"ok":                     true,
		"campaign":               c,
		"product":                "hunt",
		"escrow_split":           fuzzescrow.EscrowSplit5050,
		"customer_report_token":  reportToken,
		"customer_report_header": "X-Hackme-Report-Token",
		"escrow":                 escrow,
		"prepay_disclaimer":      "No CVE guarantee · CLEAN = budget statement · pool shards verify ASAN on miners",
	}
	if hunt.IsMSANHunt(cfgMap) {
		resp["sanitizer"] = "msan"
		resp["triage_only"] = true
		resp["coverage_proven"] = false
		resp["hunt_msan_pool"] = false
		resp["prepay_disclaimer"] = hunt.MSANTriageNote()
	}
	if hunt.IsDiffHunt(cfgMap) {
		resp["product"] = "hunt_diff"
		resp["coordinator_recheck"] = true
		resp["pool_distributed"] = false
		resp["equivalent"] = false
		resp["prepay_disclaimer"] = hunt.PaidDiffAssurance()
	}
	if hunt.IsHireHunt(cfgMap) {
		resp["product"] = "hunt_harness"
		resp["automatic"] = false
		resp["prepay_disclaimer"] = hunt.HireAssurance()
		c = scrubHuntResponseCampaign(c)
		resp["campaign"] = c
		if hash := strings.TrimSpace(toString(cfgMap["harness_hash"])); hash != "" {
			resp["harness_hash"] = hash
		}
		if sha := strings.TrimSpace(toString(cfgMap["harness_content_sha256"])); sha != "" {
			resp["harness_content_sha256"] = sha
		}
		if commit := strings.TrimSpace(toString(cfgMap["hunt_commit"])); commit != "" {
			resp["commit"] = commit
		}
	}
	// Surface honest edge-pay posture (inventory without afl-cc → floor_only).
	if v, ok := cfgMap["showmap_instrumented"]; ok {
		resp["showmap_instrumented"] = v
	}
	if v := strings.TrimSpace(toString(cfgMap["hunt_edge_pay"])); v != "" {
		resp["hunt_edge_pay"] = v
	}
	if note := strings.TrimSpace(toString(cfgMap["showmap_instrument_note"])); note != "" {
		resp["showmap_instrument_note"] = note
	}
	mergeDeliverableURLs(resp, id)
	if poolDistributedCampaign(cfgMap) {
		if pubErr := a.publishHuntHarnessForConfig(r.Context(), cfgMap); pubErr != nil {
			a.rollbackNewCampaignEscrow(r.Context(), id)
			writeAPIError(w, http.StatusBadRequest, "harness_publish_failed", pubErr.Error(), nil)
			return
		}
		cfg = marshalMapJSON(cfgMap)
		_, _ = a.db.ExecContext(r.Context(), `UPDATE fuzz_campaigns SET config_json=? WHERE id=?`, cfg, id)
		deferred := false
		if v, ok := cfgMap["harness_build_deferred"].(bool); ok && v {
			deferred = true
		}
		if !deferred {
			if syncErr := a.syncHuntHarnessToCoordinator(r.Context(), cfgMap); syncErr != nil {
				a.rollbackNewCampaignEscrow(r.Context(), id)
				writeHarnessSyncAPIError(w, syncErr, map[string]any{
					"harness_hash": cfgMap["harness_hash"],
					"rolled_back":  true,
				})
				return
			}
			a.syncCorpusNamespaceToCoordinator(r.Context(), cfgMap)
		} else {
			resp["harness_build_deferred"] = true
			if note := strings.TrimSpace(toString(cfgMap["harness_publish_note"])); note != "" {
				resp["harness_publish_note"] = note
			}
		}
		if attached, _ := cfgMap["harness_pool_attached"].(bool); attached {
			resp["harness_pool_attached"] = true
			if note := strings.TrimSpace(toString(cfgMap["harness_publish_note"])); note != "" {
				resp["harness_publish_note"] = note
			}
		}
		resp["pool_distributed"] = true
		resp["harness_fetch_path"] = cfgMap["harness_fetch_path"]
		resp["harness_hash"] = cfgMap["harness_hash"]
		if hubOwner != "" {
			claimBudget := poolRegisterClaimBudgetHMC(budgetHMC, escrow)
			reg, regErr := a.registerPoolCampaignOnCoordinator(r.Context(), id, ownerRef, "hunt",
				shards, 86400, claimBudget, cfgMap)
			if regErr != nil {
				a.rollbackNewCampaignEscrow(r.Context(), id)
				writeAPIError(w, http.StatusBadGateway, "pool_sync_failed", regErr.Error(), map[string]any{"rolled_back": true})
				return
			}
			if sec := strings.TrimSpace(reg.OrdersOwnerSecret); sec != "" {
				a.persistOrdersOwnerSecret(r.Context(), id, sec)
				resp["orders_owner_secret"] = sec
				resp["orders_owner_secret_header"] = "X-Hackme-Orders-Owner-Secret"
			}
			resp["pool_sync"] = "ok"
			resp["hub_pool"] = true
			a.persistPoolRegisterStatus(r.Context(), id, "ok", "")
		} else {
			fc := fuzzAutoCampaign{ID: id, BudgetRuns: shards, BudgetSeconds: 86400, ConfigJSON: cfg, OwnerRef: ownerRef}
			a.applyPoolSyncResponse(resp, r.Context(), fc)
			if fail, _ := resp["pool_sync"].(string); fail == "fail" {
				a.rollbackNewCampaignEscrow(r.Context(), id)
				writeAPIError(w, http.StatusBadGateway, "pool_sync_failed",
					toString(resp["pool_sync_warning"]), map[string]any{"rolled_back": true})
				return
			}
		}
	}
	writeJSON(w, resp)
}

// huntRunLocalCampaignID extracts {id} from the documented path
// campaigns/{id}/run-local. The previous TrimSuffix left "campaigns/{id}",
// which cleanFuzzID rewrote to "campaigns-{id}" and 404'd a real campaign.
func huntRunLocalCampaignID(path string) (string, bool) {
	path = strings.Trim(path, "/")
	if !strings.HasSuffix(path, "/run-local") {
		return "", false
	}
	rest := strings.TrimSuffix(path, "/run-local")
	rest = strings.Trim(rest, "/")
	const prefix = "campaigns/"
	if !strings.HasPrefix(rest, prefix) {
		return "", false
	}
	id := strings.TrimPrefix(rest, prefix)
	if id == "" || strings.Contains(id, "/") {
		return "", false
	}
	return id, true
}

func (a *app) handleHuntCampaignRunLocal(w http.ResponseWriter, r *http.Request, campaignID string) {
	if !requireAdminAuthStrict(w, r) {
		return
	}
	campaignID = cleanFuzzID(campaignID, "hunt")
	c, err := a.getFuzzCampaign(r.Context(), campaignID)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not_found", "campaign not found", nil)
		return
	}
	if strings.ToLower(strings.TrimSpace(c.CampaignType)) != "hunt" {
		writeAPIError(w, http.StatusBadRequest, "not_hunt", "campaign is not hunt type", nil)
		return
	}
	st := strings.ToLower(strings.TrimSpace(c.Status))
	if st == "cancelled" || st == "completed" {
		writeAPIError(w, http.StatusConflict, "campaign_terminal", "hunt cannot run after the campaign is cancelled or completed", nil)
		return
	}
	if st == escrowV2CampaignPending || st == "awaiting_launch" || a.escrowV2LaunchIncomplete(r.Context(), campaignID) {
		writeAPIError(w, http.StatusConflict, "pending_locked", "hunt cannot run before the v2 escrow is included and launched", nil)
		return
	}
	if a.escrowV2OpenRequired(r.Context()) && c.BudgetRuns > 0 && a.chain != nil {
		esc, err := a.chain.GetFuzzEscrow(r.Context(), campaignID)
		if err != nil || esc == nil || !strings.EqualFold(strings.TrimSpace(esc.Status), "open") {
			writeAPIError(w, http.StatusConflict, "escrow_not_open", "hunt cannot run without an open escrow", nil)
			return
		}
	}
	cfg := c.Config
	if cfg == nil {
		cfg = map[string]any{}
	}
	pkgKey := hunt.PackageKeyFromConfig(cfg)
	hunt.ApplyPackageDepthDefaults(cfg, pkgKey, false)
	targetID := strings.TrimSpace(toString(cfg["upstream_target_id"]))
	if targetID == "" {
		writeAPIError(w, http.StatusBadRequest, "no_target", "upstream_target_id missing", nil)
		return
	}
	tickIter := hunt.LocalRunBudgetFromConfig(cfg, pkgKey)
	if v := strings.TrimSpace(r.URL.Query().Get("tick_iterations")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			tickIter = n
		}
	} else if n := intFromAny(cfg["hunt_local_tick_iterations"]); n > 0 {
		tickIter = n
	}
	if tickIter > 10_000 {
		tickIter = 10_000
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	rep, err := hunt.LocalRunWithConfig(ctx, hunt.LocalRunOptions{
		RepoRoot:         a.repoRoot(),
		TargetID:         targetID,
		BudgetIterations: tickIter,
		TimeLimitSec:     180,
		Config:           cfg,
	})
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "hunt_run_failed", err.Error(), nil)
		return
	}
	if err := a.persistHuntLocalReport(r.Context(), campaignID, cfg, c.Summary, rep); err != nil {
		writeAPIError(w, http.StatusInternalServerError, "hunt_run_persist_failed", err.Error(), nil)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "report": rep})
}

func (a *app) handleHuntRepoPin(w http.ResponseWriter, r *http.Request) {
	if !requireAdminAuthStrict(w, r) {
		return
	}
	logAdminAction(r, "hunt_repo_pin")
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	defer r.Body.Close()
	var req hunt.RepoPinRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_json", "invalid json", nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	pin, err := hunt.PinRepo(ctx, a.repoRoot(), req)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "pin_failed", err.Error(), nil)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "pin": pin})
}

func (a *app) handleHuntHarnessBuild(w http.ResponseWriter, r *http.Request) {
	if !requireAdminAuthStrict(w, r) {
		return
	}
	defer hunt.WithForcedHuntCage()()
	logAdminAction(r, "hunt_harness_build")
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	defer r.Body.Close()
	var req hunt.HarnessBuildAPIRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_json", "invalid json", nil)
		return
	}
	root := a.repoRoot()
	var pin *hunt.RepoPinResult
	if req.Repo != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
		defer cancel()
		p, err := hunt.PinRepo(ctx, root, *req.Repo)
		cancel()
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "pin_failed", err.Error(), nil)
			return
		}
		pin = p
	} else if strings.TrimSpace(req.SourceRel) != "" {
		// allow build against already-pinned path in source_rel parent — require repo.path
		writeAPIError(w, http.StatusBadRequest, "pin_required", "repo pin required", nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	build, err := hunt.BuildInventoryHarness(ctx, root, hunt.HarnessBuildRequest{
		Pin:            pin,
		SourceRel:      req.SourceRel,
		TemplateAccept: req.TemplateAccept,
	})
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "build_failed", err.Error(), nil)
		return
	}
	if err := hunt.PublishHarnessFile(r.Context(), a.db, build.HarnessHash, build.BinaryPath, build.SourceRel); err != nil {
		writeAPIError(w, http.StatusInternalServerError, "publish_failed", err.Error(), nil)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "build": build, "pin": pin, "harness_published": true, "harness_fetch_path": hunt.HarnessFetchURL(build.HarnessHash)})
}

func (a *app) handleHuntTemplatePreview(w http.ResponseWriter, r *http.Request) {
	if !requireAdminAuthStrict(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	defer r.Body.Close()
	var req struct {
		PinPath   string               `json:"pin_path"`
		SourceRel string               `json:"source_rel"`
		Repo      *hunt.RepoPinRequest `json:"repo,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_json", "invalid json", nil)
		return
	}
	pinPath := strings.TrimSpace(req.PinPath)
	if req.Repo != nil && pinPath == "" {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
		defer cancel()
		pin, err := hunt.PinRepo(ctx, a.repoRoot(), *req.Repo)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "pin_failed", err.Error(), nil)
			return
		}
		pinPath = pin.Path
	}
	if pinPath != "" {
		safePin, err := hunt.MustUnderRoot(a.repoRoot(), pinPath)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "pin_path_forbidden", "pin_path must be under repo root", nil)
			return
		}
		pinPath = safePin
	}
	prev, err := hunt.PreviewTemplate(a.repoRoot(), pinPath, req.SourceRel)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "preview_failed", err.Error(), nil)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "preview": prev, "pin_path": pinPath})
}

func (a *app) repoRoot() string {
	if r := strings.TrimSpace(os.Getenv("HACKME_REPO_ROOT")); r != "" {
		return r
	}
	wd, err := os.Getwd()
	if err != nil {
		return "."
	}
	dir := wd
	for i := 0; i < 8; i++ {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return wd
}

func (a *app) handleHuntHarnessPublish(w http.ResponseWriter, r *http.Request) {
	if !requireAdminAuthStrict(w, r) {
		return
	}
	defer hunt.WithForcedHuntCage()()
	r.Body = http.MaxBytesReader(w, r.Body, hunt.CoordinatorHarnessUploadMaxBytes)
	defer r.Body.Close()
	var req struct {
		HarnessHash string `json:"harness_hash"`
		BinaryPath  string `json:"binary_path"`
		SourceRel   string `json:"source_rel"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeAPIError(w, http.StatusRequestEntityTooLarge, poolsync.CodeHarnessTooLarge,
				"request body too large for harness publish", map[string]any{
					"max_bytes": hunt.CoordinatorHarnessUploadMaxBytes,
				})
			return
		}
		writeAPIError(w, http.StatusBadRequest, "invalid_json", "invalid json", nil)
		return
	}
	hash := strings.TrimSpace(req.HarnessHash)
	path := strings.TrimSpace(req.BinaryPath)
	if hash == "" || path == "" {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "harness_hash and binary_path required", nil)
		return
	}
	root := a.repoRoot()
	size, absPath, preErr := hunt.PreflightHarnessBinarySize(root, path)
	if preErr != nil {
		writeHarnessSyncAPIError(w, preErr, map[string]any{
			"harness_hash": hash,
			"binary_path":  path,
			"byte_size":    size,
			"max_bytes":    hunt.CoordinatorHarnessUploadMaxBytes,
		})
		return
	}
	if err := hunt.PublishHarnessFile(r.Context(), a.db, hash, absPath, req.SourceRel); err != nil {
		writeHarnessSyncAPIError(w, err, map[string]any{
			"harness_hash": hash,
			"binary_path":  absPath,
		})
		return
	}
	contentSHA, _ := hunt.GetHarnessContentSHA256(r.Context(), a.db, hash)
	if syncErr := a.syncHuntHarnessToCoordinator(r.Context(), map[string]any{
		"harness_hash": hash, "hunt_source_rel": req.SourceRel,
	}); syncErr != nil {
		writeHarnessSyncAPIError(w, syncErr, map[string]any{
			"harness_hash":           hash,
			"harness_content_sha256": contentSHA,
			"byte_size":              size,
		})
		return
	}
	writeJSON(w, map[string]any{
		"ok": true, "harness_hash": hash,
		"harness_fetch_path":     hunt.HarnessFetchURL(hash),
		"harness_content_sha256": contentSHA,
		"byte_size":              size,
		"max_bytes":              hunt.CoordinatorHarnessUploadMaxBytes,
	})
}

func (a *app) handleHuntHarnessGet(w http.ResponseWriter, r *http.Request, hash string) {
	if !requireAdminAuthStrict(w, r) {
		return
	}
	hash = strings.TrimSpace(hash)
	data, err := hunt.GetHarnessArtifact(r.Context(), a.db, hash)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not_found", err.Error(), nil)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	_, _ = w.Write(data)
}

// defaultOrdersOwnerRef is the node wallet address, used as owner_ref when the caller
// supplies none (Orders CLI / wizard). Empty when the node has no signer.
func (a *app) defaultOrdersOwnerRef() string {
	if a == nil || a.signer == nil {
		return ""
	}
	return strings.TrimSpace(a.signer.Address())
}
