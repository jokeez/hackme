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

	"hackme/internal/fuzzengine"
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

func (a *app) handleFuzzCampaignDeliverable(w http.ResponseWriter, r *http.Request, campaignID string) {
	c, err := a.getFuzzCampaign(r.Context(), campaignID)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "campaign_not_found", "campaign not found", nil)
		return
	}
	if poolDistributedCampaign(c.Config) {
		_, _ = a.pullPoolFindingsFromCoordinator(r.Context(), campaignID, 100)
	}
	units, truncated, err := a.loadCampaignCorpusUnits(r.Context(), campaignID)
	if err != nil {
		writeCorpusLoadError(w, err, "deliverable_failed", "deliverable failed")
		return
	}
	sealed := fuzzreport.Pub(c.Config) != nil
	private := hunt.IsPrivateRepoHunt(c.Config)
	cov := a.proveCampaignCoverage(r.Context(), campaignID, units)
	kept := units
	minimized := false
	if cov.Proven {
		kept = cov.Kept
		minimized = cov.Minimized
	}
	findings, err := a.loadCampaignFindings(r.Context(), campaignID)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "findings_load_failed", "findings load failed", nil)
		return
	}
	issues, stacksMissing := a.buildDeliverableIssues(r.Context(), c, findings, units, private, sealed)
	portable := hunt.DeliverablePortable(cov.Proven, minimized, sealed, stacksMissing && !private)
	note := "Portable Hunt deliverable: coordinator-rechecked coverage, minimized corpus, repro, stack, and crash-class dedup. The portable command still needs the campaign harness.bin; harness bytes stay lease- or admin-gated."
	if !portable {
		note = "This is not a portable bundle. Showmap proof did not complete, the corpus was not minimized, the campaign is sealed, or a public crash stack was not recaptured. The repro command still needs the campaign harness.bin; harness bytes are not a payer download."
	}
	corpusItems := make([]map[string]any, 0, len(kept))
	if !sealed {
		for _, u := range kept {
			corpusItems = append(corpusItems, map[string]any{
				"sha256":    u.SHA256,
				"size":      u.Size,
				"crash":     u.Crash,
				"input_hex": hex.EncodeToString(u.Bytes),
			})
		}
	}
	keptSHA := make([]string, 0, len(kept))
	if cov.Proven {
		for _, u := range kept {
			if u.SHA256 != "" {
				keptSHA = append(keptSHA, u.SHA256)
			}
		}
	}
	writeJSON(w, map[string]any{
		"ok":           true,
		"campaign_id":  campaignID,
		"portable":     portable,
		"note":         note,
		"private_repo": private,
		"corpus": map[string]any{
			"count":     len(kept),
			"truncated": truncated,
			"minimized": minimized && cov.Proven && !sealed,
			"withheld":  sealed,
			"items":     corpusItems,
			"note":      hunt.DeliverableCorpusNote(minimized && cov.Proven && !sealed),
		},
		"coverage": map[string]any{
			"proven":               cov.Proven,
			"proven_edges":         cov.ProvenEdges,
			"seeds_checked":        cov.SeedsChecked,
			"seeds_with_signal":    cov.SeedsWithSignal,
			"bitmap_sha256":        cov.BitmapSHA256,
			"minimized":            cov.Minimized && cov.Proven,
			"kept_sha256":          keptSHA,
			"worker_edges_trusted": false,
			"note":                 cov.Note,
		},
		"issues": issues,
		"dedup": map[string]any{
			"unique_crash_classes": len(issues),
			"finding_count":        countCrashClassFindings(findings),
		},
	})
}

func countCrashClassFindings(findings []fuzzFinding) int {
	n := 0
	for _, f := range findings {
		if fuzzengine.IsCrashClass(f.FindingType) {
			n++
		}
	}
	return n
}

func (a *app) buildDeliverableIssues(ctx context.Context, c fuzzCampaign, findings []fuzzFinding, units []hunt.CorpusUnit, private, sealed bool) ([]map[string]any, bool) {
	bySHA := map[string]hunt.CorpusUnit{}
	for _, u := range units {
		bySHA[strings.ToLower(u.SHA256)] = u
	}
	stacks := a.loadDeliverableStacks(ctx, c, units, private, sealed)
	type group struct {
		key     string
		finding fuzzFinding
		count   int
	}
	order := []string{}
	groups := map[string]*group{}
	for _, f := range findings {
		if !fuzzengine.IsCrashClass(f.FindingType) {
			continue
		}
		key := deliverableCrashKey(f)
		if g, ok := groups[key]; ok {
			g.count++
			continue
		}
		groups[key] = &group{key: key, finding: f, count: 1}
		order = append(order, key)
	}
	missingPublicStack := false
	issues := make([]map[string]any, 0, len(order))
	for _, key := range order {
		g := groups[key]
		sha := strings.ToLower(strings.TrimSpace(g.finding.InputSHA256))
		item := map[string]any{
			"stable_crash_key": g.key,
			"count":            g.count,
			"finding_type":     g.finding.FindingType,
			"title":            g.finding.Title,
			"input_sha256":     sha,
		}
		if sealed {
			item["repro_cmd"] = ""
			item["repro_ready"] = false
			item["stack"] = hunt.WithheldCrashStack(sha, "Stacks are withheld on a sealed campaign.")
			issues = append(issues, item)
			continue
		}
		inputHex := ""
		if u, ok := bySHA[sha]; ok {
			inputHex = hex.EncodeToString(u.Bytes)
		}
		repro := hunt.PortableHuntReproCmd(inputHex)
		item["repro_cmd"] = repro
		item["repro_ready"] = repro != ""
		if private {
			item["stack"] = hunt.WithheldCrashStack(sha, "Stacks are withheld for a private-repository Hunt.")
			issues = append(issues, item)
			continue
		}
		st, ok := stacks[sha]
		if !ok {
			st = hunt.CrashStack{InputSHA256: sha, Note: "Stack was not recaptured. Worker trap text is not a customer stack. Recapture runs only on the coordinator or local node, isolated, and fail-closed."}
		}
		if !st.Captured {
			missingPublicStack = true
		}
		item["stack"] = st
		issues = append(issues, item)
	}
	return issues, missingPublicStack
}

func deliverableCrashKey(f fuzzFinding) string {
	if f.Detail != nil {
		if k := strings.TrimSpace(toString(f.Detail["stable_crash_key"])); k != "" && k != "crash|generic" {
			return k
		}
		if trap := strings.TrimSpace(toString(f.Detail["trap"])); trap != "" {
			if k := fuzzengine.StableCrashBucket(f.FindingType, trap); k != "" {
				return k
			}
		}
	}
	if k := fuzzengine.StableCrashBucket(f.FindingType, f.Title); k != "" {
		return k
	}
	return "crash|generic|" + strings.ToLower(strings.TrimSpace(f.InputSHA256))
}

func (a *app) loadDeliverableStacks(ctx context.Context, c fuzzCampaign, units []hunt.CorpusUnit, private, sealed bool) map[string]hunt.CrashStack {
	out := map[string]hunt.CrashStack{}
	if private || sealed {
		return out
	}
	if a.campaignUsesCoordinatorCorpus(ctx, c.ID) {
		if stacks, err := a.fetchCoordinatorCampaignStacks(ctx, c.ID); err == nil {
			return stacks
		}
	}
	target := strings.TrimSpace(toString(c.Config["upstream_target_id"]))
	hash := strings.TrimSpace(toString(c.Config["harness_hash"]))
	pctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	harness := hunt.ASANHarnessForDeliverable(pctx, a.repoRoot(), target, hash)
	want := map[string]struct{}{}
	for _, u := range units {
		if u.Crash && u.SHA256 != "" {
			want[strings.ToLower(u.SHA256)] = struct{}{}
		}
	}
	if findings, err := a.loadCampaignFindings(ctx, c.ID); err == nil {
		for _, f := range findings {
			if fuzzengine.IsCrashClass(f.FindingType) {
				if sha := strings.ToLower(strings.TrimSpace(f.InputSHA256)); sha != "" {
					want[sha] = struct{}{}
				}
			}
		}
	}
	n := 0
	for _, u := range units {
		if len(u.Bytes) == 0 {
			continue
		}
		sha := strings.ToLower(u.SHA256)
		if _, ok := want[sha]; !ok {
			continue
		}
		st := hunt.RecaptureCrashStackFn(pctx, harness, u.Bytes)
		st.InputSHA256 = u.SHA256
		out[sha] = st
		n++
		if n >= hunt.DeliverableMaxStacks {
			break
		}
	}
	return out
}

func (a *app) fetchCoordinatorCampaignStacks(ctx context.Context, campaignID string) (map[string]hunt.CrashStack, error) {
	payload, err := a.fetchCoordinatorHuntJSONTimeout(ctx, "/api/fuzz/pool/campaigns/stacks?id="+url.QueryEscape(campaignID), 1<<20, 90*time.Second)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(toString(payload["campaign_id"])) != campaignID {
		return nil, fmt.Errorf("%w: campaign mismatch", errCoordinatorCorpusUnavailable)
	}
	if payload["withheld"] == true {
		return map[string]hunt.CrashStack{}, nil
	}
	out := map[string]hunt.CrashStack{}
	raw, _ := payload["stacks"].([]any)
	for _, item := range raw {
		row, _ := item.(map[string]any)
		sha := strings.ToLower(strings.TrimSpace(toString(row["input_sha256"])))
		if sha == "" {
			continue
		}
		st := hunt.CrashStack{
			InputSHA256: sha,
			Captured:    row["captured"] == true,
			Withheld:    row["withheld"] == true,
			PC:          strings.TrimSpace(toString(row["pc"])),
			Site:        strings.TrimSpace(toString(row["site"])),
			Note:        strings.TrimSpace(toString(row["note"])),
		}
		if frames, ok := row["frames"].([]any); ok {
			for _, fr := range frames {
				line := strings.TrimSpace(toString(fr))
				if line == "" || strings.ContainsAny(line, `/\`) || strings.Contains(line, "..") {
					st.Captured = false
					st.Frames = nil
					break
				}
				st.Frames = append(st.Frames, line)
			}
		}
		if st.Captured && len(st.Frames) == 0 {
			st.Captured = false
		}
		if strings.ContainsAny(st.Site, `/\`) || strings.Contains(st.Site, "..") {
			st.Site = ""
		}
		out[sha] = st
	}
	return out, nil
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
	return a.fetchCoordinatorHuntJSONTimeout(ctx, pathQuery, limit, 45*time.Second)
}

func (a *app) fetchCoordinatorHuntJSONTimeout(ctx context.Context, pathQuery string, limit int64, timeout time.Duration) (map[string]any, error) {
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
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
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, base+pathQuery, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errCoordinatorCorpusUnavailable, err)
	}
	req.Header.Set("X-Hackme-Admin-Token", tok)
	res, err := netutil.HTTPClientNoRedirect(timeout).Do(req)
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
