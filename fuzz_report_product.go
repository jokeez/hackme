package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"hackme/internal/fuzzengine"
	"hackme/internal/fuzzexplain"
	"hackme/internal/fuzzingcli"
	"hackme/internal/hunt"
	"hackme/internal/poolfuzz"
)

const fuzzTopIssueLimit = 5
const fuzzCoverageNoiseLimit = 25
const fuzzSanitizerHygieneLimit = 25

type fuzzReproBlock struct {
	InputSHA256      string `json:"input_sha256"`
	InputHex         string `json:"input_hex,omitempty"`
	InputN           string `json:"input_n,omitempty"`
	OriginalInputLen int    `json:"original_input_len,omitempty"`
	Trimmed          bool   `json:"trimmed,omitempty"`
	Command          string `json:"command"`
	Artifact         string `json:"artifact_path,omitempty"`
	Ready            bool   `json:"ready"`
	Gap              string `json:"gap,omitempty"`
}

type fuzzProductTopIssue struct {
	ID               string `json:"id"`
	Severity         string `json:"severity"`
	FindingType      string `json:"finding_type"`
	Title            string `json:"title"`
	Impact           string `json:"impact"`
	ReproCmd         string `json:"repro_cmd"`
	Artifact         string `json:"artifact_path"`
	InputSHA256      string `json:"input_sha256,omitempty"`
	TriageClass      string `json:"triage_class"`
	TriageNote       string `json:"triage_note"`
	FindingFamily    string `json:"finding_family,omitempty"`
	FamilyCount      int    `json:"family_member_count,omitempty"`
	SanitizerClass   string `json:"sanitizer_class,omitempty"`
	SanitizerSubtype string `json:"sanitizer_subtype,omitempty"`
	SanitizerLabel   string `json:"sanitizer_label,omitempty"`
	GuardPack        string `json:"guard_pack,omitempty"`
	Explain          string `json:"explain,omitempty"`

	// Brief answers the three questions a paying customer actually has: what did
	// you run against my code, what did you feed it, and what does the result
	// mean for me. Explain above is a canned hint keyed off the pack; this is
	// derived from the finding itself.
	Brief *fuzzexplain.Explanation `json:"brief,omitempty"`

	Repro fuzzReproBlock `json:"repro"`
}

func findingInputHex(f fuzzFinding) string {
	if f.Detail == nil {
		return ""
	}
	for _, k := range []string{"input_hex", "InputHex"} {
		if v := strings.TrimSpace(toString(f.Detail[k])); v != "" {
			return strings.TrimPrefix(strings.ToLower(v), "0x")
		}
	}
	if v := f.Detail["actual_input"]; v != nil {
		switch x := v.(type) {
		case float64:
			return fmt.Sprintf("%x", uint64(x))
		case int64:
			return fmt.Sprintf("%x", uint64(x))
		case int:
			return fmt.Sprintf("%x", uint64(x))
		case string:
			s := strings.TrimSpace(strings.ToLower(x))
			s = strings.TrimPrefix(s, "0x")
			if s != "" {
				return s
			}
		}
	}
	return ""
}

func findingInputN(f fuzzFinding) string {
	if f.Detail == nil {
		return ""
	}
	if v := f.Detail["actual_input"]; v != nil {
		s := strings.TrimSpace(toString(v))
		if s != "" {
			return s
		}
	}
	if v := f.Detail["input_n"]; v != nil {
		return strings.TrimSpace(toString(v))
	}
	return ""
}

// customerReproCommand builds the same copy-paste line the worker stores,
// pointed at ./guard.wasm. It is used only when the finding recorded the input
// and not the command. A value that is not hex and not a scalar is left blank:
// inventing a command the customer cannot run would be worse than the gap.
func customerReproCommand(inHex, inN string) string {
	shown := strings.TrimSpace(inHex)
	// A trimmed preview is not the input that crashed. Leave the gap.
	if shown != "" && !strings.Contains(shown, "…") && !strings.Contains(shown, "(binary truncated)") {
		hx := strings.TrimPrefix(strings.ToLower(shown), "0x")
		if raw, err := hex.DecodeString(hx); err == nil && hx != "" && len(hx)%2 == 0 {
			return fuzzengine.ReproCmdBytes("./guard.wasm", raw)
		}
		// Printable inputs are stored as text, not hex (RedactInputForReport).
		return fuzzengine.ReproCmdBytes("./guard.wasm", []byte(shown))
	}
	nRaw := strings.TrimSpace(inN)
	if nRaw == "" {
		return ""
	}
	if n, err := strconv.ParseUint(nRaw, 10, 64); err == nil {
		return fuzzengine.ReproCmdTool("./guard.wasm", n)
	}
	if n, err := strconv.ParseUint(strings.TrimPrefix(strings.ToLower(nRaw), "0x"), 16, 64); err == nil {
		return fuzzengine.ReproCmdTool("./guard.wasm", n)
	}
	return ""
}

func buildFindingRepro(f fuzzFinding) fuzzReproBlock {
	cmd := localiseRepro(strings.TrimSpace(f.ReproCmd))
	inSHA := strings.TrimSpace(strings.ToLower(f.InputSHA256))
	inHex := fuzzengine.RedactInputForReport(findingInputHex(f))
	inN := fuzzengine.RedactInputNForReport(findingInputN(f))
	if cmd == "" {
		cmd = localiseRepro(customerReproCommand(inHex, inN))
	}
	art := localiseArtifactPath(f.Artifact)
	ready := cmd != "" && (inSHA != "" || inHex != "" || inN != "")
	gap := ""
	if fuzzengine.IsCrashClass(f.FindingType) && !ready {
		missing := make([]string, 0, 2)
		if cmd == "" {
			missing = append(missing, "command")
		}
		if inSHA == "" && inHex == "" && inN == "" {
			missing = append(missing, "input")
		}
		gap = "crash-class finding missing required repro fields: " + strings.Join(missing, "+")
	}
	return fuzzReproBlock{
		InputSHA256:      inSHA,
		InputHex:         inHex,
		InputN:           inN,
		OriginalInputLen: findingOriginalInputLen(f),
		Trimmed:          findingTrimmed(f),
		Command:          cmd,
		Artifact:         art,
		Ready:            ready,
		Gap:              gap,
	}
}

func findingOriginalInputLen(f fuzzFinding) int {
	if f.Detail == nil {
		return 0
	}
	if v := f.Detail["input_hex_original_len"]; v != nil {
		switch t := v.(type) {
		case float64:
			return int(t)
		case int:
			return t
		case int64:
			return int(t)
		}
	}
	return 0
}

func findingTrimmed(f fuzzFinding) bool {
	if f.Detail == nil {
		return false
	}
	if v, ok := f.Detail["hunt_trimmed"].(bool); ok {
		return v
	}
	if s := strings.TrimSpace(toString(f.Detail["hunt_trimmed"])); s == "true" || s == "1" {
		return true
	}
	orig := findingOriginalInputLen(f)
	if orig > 0 {
		if hx := strings.TrimSpace(findingInputHex(f)); hx != "" {
			return len(hx)/2 < orig
		}
	}
	return false
}

func toProductTopIssue(f fuzzFinding) fuzzProductTopIssue {
	triage := fuzzengine.ClassifyFinding(f.FindingType, f.Severity)
	repro := buildFindingRepro(f)
	packID := findingGuardPack(f)
	preview := findingExplainPreview(f, repro)
	explain := ""
	if packID != "" {
		explain = fuzzingcli.ExplainPackFinding(packID, preview, f.Title)
	} else if f.Detail != nil {
		if e := strings.TrimSpace(toString(f.Detail["explain"])); e != "" {
			explain = e
		}
	}
	return fuzzProductTopIssue{
		ID:               f.ID,
		Severity:         f.Severity,
		FindingType:      f.FindingType,
		Title:            fuzzengine.RedactSensitiveString(f.Title),
		Impact:           severityImpact(f.Severity),
		ReproCmd:         repro.Command,
		Artifact:         localiseArtifactPath(f.Artifact),
		InputSHA256:      f.InputSHA256,
		TriageClass:      triage.Class,
		TriageNote:       triage.Note,
		FindingFamily:    findingFamilyKey(f),
		SanitizerClass:   findingSanitizerField(f, "sanitizer_class"),
		SanitizerSubtype: findingSanitizerField(f, "sanitizer_subtype"),
		SanitizerLabel:   findingSanitizerField(f, "sanitizer_label"),
		GuardPack:        packID,
		Explain:          explain,
		Brief:            buildFindingBrief(reportRepoRoot(), f, packID),
		Repro:            repro,
	}
}

func findingFamilyKey(f fuzzFinding) string {
	if fuzzengine.IsCrashClass(f.FindingType) || f.FindingType == "sanitizer_informational" {
		return fuzzengine.StableFindingKeyFromDetail(f.FindingType, f.Detail)
	}
	return ""
}

// buildFindingFamilySummary rolls unique inputs into root-cause families (Hunt honesty).
// Counts are deduped by (family_key, input_sha256) so duplicate rows for the same input
// do not inflate raw_input_count / by_family member counts.
func buildFindingFamilySummary(findings []fuzzFinding) map[string]any {
	byFamily := map[string]int{}
	seen := map[string]struct{}{}
	crashInputs := 0
	hygieneInputs := 0
	for i, f := range findings {
		key := findingFamilyKey(f)
		if key == "" {
			continue
		}
		sha := strings.TrimSpace(strings.ToLower(f.InputSHA256))
		uniq := sha
		if uniq == "" {
			uniq = strings.TrimSpace(f.ID)
			if uniq == "" {
				uniq = fmt.Sprintf("row-%d", i)
			}
		}
		dedupe := key + "|" + uniq
		if _, ok := seen[dedupe]; ok {
			continue
		}
		seen[dedupe] = struct{}{}
		byFamily[key]++
		if fuzzengine.IsCrashClass(f.FindingType) {
			crashInputs++
		} else if f.FindingType == "sanitizer_informational" {
			hygieneInputs++
		}
	}
	familyCount := len(byFamily)
	// Top families by member count (stable sort by key for determinism).
	type pair struct {
		K string
		N int
	}
	pairs := make([]pair, 0, len(byFamily))
	for k, n := range byFamily {
		pairs = append(pairs, pair{K: k, N: n})
	}
	for i := 1; i < len(pairs); i++ {
		j := i
		for j > 0 && (pairs[j].N > pairs[j-1].N || (pairs[j].N == pairs[j-1].N && pairs[j].K < pairs[j-1].K)) {
			pairs[j], pairs[j-1] = pairs[j-1], pairs[j]
			j--
		}
	}
	top := make([]map[string]any, 0, 8)
	for i := 0; i < len(pairs) && i < 8; i++ {
		top = append(top, map[string]any{"family": pairs[i].K, "inputs": pairs[i].N})
	}
	collapseRatio := 0.0
	raw := crashInputs + hygieneInputs
	if raw > 0 {
		collapseRatio = 1.0 - float64(familyCount)/float64(raw)
	}
	return map[string]any{
		"family_count":    familyCount,
		"raw_input_count": raw,
		"crash_inputs":    crashInputs,
		"hygiene_inputs":  hygieneInputs,
		"collapse_ratio":  collapseRatio,
		"by_family":       byFamily,
		"top_families":    top,
		"honesty_note":    "Cite family_count, not raw_input_count — many inputs often share one root cause.",
	}
}

// annotateTopIssuesWithFamilyCounts stamps FamilyCount on display issues.
func annotateTopIssuesWithFamilyCounts(issues []fuzzProductTopIssue, familySummary map[string]any) {
	byFamily, _ := familySummary["by_family"].(map[string]int)
	if byFamily == nil {
		return
	}
	for i := range issues {
		if issues[i].FindingFamily == "" {
			continue
		}
		issues[i].FamilyCount = byFamily[issues[i].FindingFamily]
	}
}

func findingSanitizerField(f fuzzFinding, key string) string {
	if f.Detail == nil {
		return ""
	}
	return strings.TrimSpace(toString(f.Detail[key]))
}

func findingGuardPack(f fuzzFinding) string {
	if f.Detail == nil {
		return ""
	}
	for _, k := range []string{"guard_pack", "GuardPack"} {
		if v := strings.TrimSpace(toString(f.Detail[k])); v != "" {
			return v
		}
	}
	return ""
}

func findingExplainPreview(f fuzzFinding, repro fuzzReproBlock) string {
	if hx := strings.TrimSpace(repro.InputHex); hx != "" {
		// InputHex is already customer-safe (RedactInputForReport). Prefer it as-is;
		// do not re-decode into raw secret bytes for explain matching.
		return hx
	}
	if n := strings.TrimSpace(repro.InputN); n != "" {
		return n
	}
	return fuzzengine.RedactSensitiveString(f.Title)
}

// partitionFindingsCrashFirst splits findings into crash top issues, sanitizer hygiene, and coverage noise.
func partitionFindingsCrashFirst(findings []fuzzFinding, topLimit, noiseLimit int) (top []fuzzProductTopIssue, sanitizerHygiene []fuzzProductTopIssue, noise []fuzzProductTopIssue, crashCount, hygieneCount, noiseCount int) {
	if topLimit <= 0 {
		topLimit = fuzzTopIssueLimit
	}
	if noiseLimit <= 0 {
		noiseLimit = fuzzCoverageNoiseLimit
	}
	top = make([]fuzzProductTopIssue, 0, topLimit)
	sanitizerHygiene = make([]fuzzProductTopIssue, 0, fuzzSanitizerHygieneLimit)
	noise = make([]fuzzProductTopIssue, 0, noiseLimit)
	for _, f := range findings {
		switch {
		case fuzzengine.IsCrashClass(f.FindingType):
			crashCount++
			if len(top) < topLimit {
				top = append(top, toProductTopIssue(f))
			}
		case f.FindingType == "sanitizer_informational":
			hygieneCount++
			if len(sanitizerHygiene) < fuzzSanitizerHygieneLimit {
				n := toProductTopIssue(f)
				if n.SanitizerLabel == "" && n.SanitizerSubtype != "" {
					n.SanitizerLabel = strings.ToUpper(n.SanitizerClass) + " · " + n.SanitizerSubtype
				}
				sanitizerHygiene = append(sanitizerHygiene, n)
			}
		case fuzzengine.IsCoverageNoise(f.FindingType):
			noiseCount++
			if len(noise) < noiseLimit {
				n := toProductTopIssue(f)
				n.TriageClass = "coverage_noise"
				if n.TriageNote == "" {
					n.TriageNote = "Detector/property signal — coverage noise appendix"
				}
				noise = append(noise, n)
			}
		default:
			noiseCount++
			if len(noise) < noiseLimit {
				noise = append(noise, toProductTopIssue(f))
			}
		}
	}
	return top, sanitizerHygiene, noise, crashCount, hygieneCount, noiseCount
}

// buildSanitizerHygieneSummary aggregates informational sanitizer subtypes for Hunt reports.
func buildSanitizerHygieneSummary(findings []fuzzFinding) map[string]any {
	bySubtype := map[string]int{}
	byClass := map[string]int{}
	total := 0
	for _, f := range findings {
		if f.FindingType != "sanitizer_informational" {
			continue
		}
		total++
		class := findingSanitizerField(f, "sanitizer_class")
		sub := findingSanitizerField(f, "sanitizer_subtype")
		if class == "" {
			class = "unknown"
		}
		if sub == "" {
			sub = "unknown"
		}
		byClass[class]++
		bySubtype[class+"/"+sub]++
	}
	return map[string]any{
		"total":      total,
		"by_class":   byClass,
		"by_subtype": bySubtype,
	}
}

// collapseCrashFindingsForReport keeps one representative row per stable crash bucket for display.
func collapseCrashFindingsForReport(findings []fuzzFinding) (display []fuzzFinding, crashUnique, crashDup int) {
	seen := map[string]struct{}{}
	display = make([]fuzzFinding, 0, len(findings))
	for _, f := range findings {
		if !fuzzengine.IsCrashClass(f.FindingType) {
			display = append(display, f)
			continue
		}
		key := fuzzengine.StableFindingKeyFromDetail(f.FindingType, f.Detail)
		if _, dup := seen[key]; dup {
			crashDup++
			continue
		}
		seen[key] = struct{}{}
		display = append(display, f)
	}
	crashUnique = len(seen)
	return display, crashUnique, crashDup
}

func crashClassSeverityCounts(findings []fuzzFinding) (critical, high, medium, low, info int) {
	for _, f := range findings {
		if !fuzzengine.IsCrashClass(f.FindingType) {
			continue
		}
		switch normalizeFindingSeverity(f.Severity) {
		case "critical":
			critical++
		case "high":
			high++
		case "medium":
			medium++
		case "low":
			low++
		default:
			info++
		}
	}
	return
}

func crashClassSeverityScore(critical, high, medium, low, info int) int {
	return critical*100 + high*40 + medium*10 + low*3 + info
}

func buildHumanSummaryLine(runsDone, edges, paths, crashCount, criticalCrash int) string {
	critNote := "no critical"
	if criticalCrash > 0 {
		critNote = fmt.Sprintf("%d critical", criticalCrash)
	} else if crashCount == 0 {
		critNote = "no critical · no crash-class bugs"
	}
	cov := fmt.Sprintf("%d edges · %d paths", edges, paths)
	bugs := fmt.Sprintf("%d crash-class", crashCount)
	return fmt.Sprintf("%d runs · coverage %s · bugs/crashes %s · %s", runsDone, cov, bugs, critNote)
}

func buildDigHumanSummary(cfg map[string]any, runsDone, edges, paths, crashCount, criticalCrash int) string {
	base := buildHumanSummaryLine(runsDone, edges, paths, crashCount, criticalCrash)
	profile := honestDigDepthProfile(cfg)
	if profile != "" {
		return base + " · " + profile
	}
	return base
}

// execUnitToken matches the exec/unit clause stamped into dig_depth_profile.
// Campaigns store the package depth (Deep is 512). The hub runs PoolExecCap.
var execUnitToken = regexp.MustCompile(`exec/unit=\d+`)

// honestDigDepthProfile is the depth line a customer should read. A stored
// profile keeps its pack and mutator clauses, but exec/unit is rewritten to
// the exec count the hub actually scheduled.
func honestDigDepthProfile(cfg map[string]any) string {
	profile := strings.TrimSpace(cfgString(cfg, "dig_depth_profile"))
	if profile == "" {
		pkg := fuzzingcli.DigPackageFromDepthTier(fuzzengine.ParseDepthTier(cfg))
		if p := strings.TrimSpace(strings.ToLower(cfgString(cfg, "dig_package"))); p != "" {
			pkg = p
		}
		profile = fuzzingcli.DigDepthProfile(cfg, pkg, cfgString(cfg, "guard_pack"))
	}
	eff := poolfuzz.DigPoolExecTruth(cfg).Effective
	if eff <= 0 || profile == "" {
		return profile
	}
	repl := "exec/unit=" + strconv.Itoa(eff)
	if execUnitToken.MatchString(profile) {
		return execUnitToken.ReplaceAllString(profile, repl)
	}
	return profile + " · " + repl
}

func cfgString(cfg map[string]any, key string) string {
	if cfg == nil {
		return ""
	}
	v, ok := cfg[key]
	if !ok || v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func buildDigDepthCard(cfg map[string]any) map[string]any {
	if cfg == nil {
		return nil
	}
	pack := cfgString(cfg, "guard_pack")
	pkg := fuzzingcli.DigPackageFromDepthTier(fuzzengine.ParseDepthTier(cfg))
	if p := strings.TrimSpace(strings.ToLower(cfgString(cfg, "dig_package"))); p != "" {
		pkg = p
	}
	truth := poolfuzz.DigPoolExecTruth(cfg)
	honesty := fuzzingcli.BuildDigSKUHonesty(cfg, truth.Configured, truth.Effective, truth.HubCap, truth.CappedOnPool)
	return map[string]any{
		"package":               fuzzingcli.B2BPackageDisplayName(pkg),
		"package_key":           pkg,
		"product_mode":          honesty.ProductMode,
		"guard_pack":            pack,
		"depth_profile":         honestDigDepthProfile(cfg),
		"mutator_profile":       cfgString(cfg, "dig_mutator_profile"),
		"power_mut_cap":         fuzzengine.PowerMutCap(cfg),
		"mutation_rounds":       fuzzengine.MutationRounds(cfg),
		"guided_scheduling":     fuzzengine.GuidedSchedulingEnabled(cfg),
		"corpus_persist_ns":     fuzzengine.CorpusPersistNamespace(cfg),
		"external_seeds_merged": intFromCfg(cfg, "dig_external_seeds_merged"),
		"seeds_merged":          honesty.SeedsMerged,
		"seed_from_research":    honesty.SeedFromResearch,
		"coverage_kind":         fuzzengine.CoverageKind(cfg),
		"replay_policy":         honesty.ReplayPolicy,
		"replay_sample_pct":     honesty.ReplaySamplePct,
		"clean_prove":           honesty.CleanProve,
		"lf_budget_sec":         honesty.LFBudgetSec,
		"exec_configured":       honesty.ExecConfigured,
		"exec_effective":        honesty.ExecEffective,
		"exec_hub_cap":          honesty.ExecHubCap,
		"capped_on_pool":        honesty.CappedOnPool,
		"promise_note":          honesty.PromiseNote,
		"honesty_note":          honesty.HonestyNote,
		"sku_honesty":           honesty,
	}
}

func buildHuntSKUCard(cfg map[string]any) map[string]any {
	if cfg == nil {
		return nil
	}
	h := fuzzingcli.BuildHuntSKUHonesty(cfg)
	return map[string]any{
		"package":            h.Package,
		"product_mode":       h.ProductMode,
		"replay_policy":      h.ReplayPolicy,
		"replay_sample_pct":  h.ReplaySamplePct,
		"lf_budget_sec":      h.LFBudgetSec,
		"seeds_merged":       h.SeedsMerged,
		"seeds_merged_count": h.SeedsMergedN,
		"promise_note":       h.PromiseNote,
		"honesty_note":       h.HonestyNote,
		"sku_honesty":        h,
	}
}

func intFromCfg(cfg map[string]any, key string) int {
	if cfg == nil {
		return 0
	}
	v, ok := cfg[key]
	if !ok || v == nil {
		return 0
	}
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	default:
		return 0
	}
}

func buildVerdictCard(runsDone, crashCount, criticalCrash int, gatePass bool, moneySpent float64) map[string]any {
	gate := "FAIL"
	if gatePass {
		gate = "PASS"
	}
	lines := []string{
		fmt.Sprintf("Runs: %d", runsDone),
		fmt.Sprintf("Crashes: %d", crashCount),
		fmt.Sprintf("Critical: %d", criticalCrash),
		fmt.Sprintf("Gate: %s", gate),
		fmt.Sprintf("Money spent: %.4f HMC", moneySpent),
	}
	return map[string]any{
		"runs":            runsDone,
		"crashes":         crashCount,
		"critical":        criticalCrash,
		"gate":            gate,
		"gate_pass":       gatePass,
		"money_spent_hmc": moneySpent,
		"lines":           lines,
	}
}

func buildAssuranceNote(runsDone, crashCritical, crashHigh int, crashTypesChecked string) string {
	if crashTypesChecked == "" {
		crashTypesChecked = "crash/hang/ASan/memory"
	}
	base := fmt.Sprintf(
		"Not proven secure. None found of %s at %d runs (crash-critical=%d, crash-high=%d). Detector/property signals are coverage noise, not a security proof.",
		crashTypesChecked, runsDone, crashCritical, crashHigh,
	)
	if crashCritical > 0 || crashHigh > 0 {
		return fmt.Sprintf(
			"Not proven secure. Crash-class findings present (critical=%d, high=%d) after %d runs — fix and re-gate before release. Detector noise is appendix-only.",
			crashCritical, crashHigh, runsDone,
		)
	}
	return base
}

// moneySpentFromCampaign returns actual spend when known — never the locked budget.
// Prefer spent/paid keys; budget_* is intentionally ignored (misleading in verdict card).
func moneySpentFromCampaign(c fuzzCampaign) float64 {
	if c.Summary != nil {
		for _, k := range []string{"spent_hmc", "escrow_spent_hmc", "runs_paid_hmc", "paid_hmc"} {
			if v, ok := c.Summary[k]; ok {
				if f := floatFromAny(v); f > 0 {
					return f
				}
			}
		}
	}
	if c.Config != nil {
		for _, k := range []string{"paid_hmc", "spent_hmc", "escrow_spent_hmc"} {
			if v, ok := c.Config[k]; ok {
				if f := floatFromAny(v); f > 0 {
					return f
				}
			}
		}
	}
	return 0
}

// moneySpentFromEscrow is runs + bounty + crash-bonus paid (actual outflow).
func moneySpentFromEscrow(runsPaid, bountyPaid, crashBonusPaid float64) float64 {
	spent := runsPaid + bountyPaid + crashBonusPaid
	if spent < 0 {
		return 0
	}
	return spent
}

func floatFromAny(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case float32:
		return float64(x)
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case string:
		var f float64
		_, _ = fmt.Sscanf(strings.TrimSpace(x), "%f", &f)
		return f
	default:
		return 0
	}
}

// buildTargetFingerprint derives a stable WASM/binary hash from campaign config.
func buildTargetFingerprint(cfg map[string]any) map[string]any {
	out := map[string]any{
		"available": false,
		"note":      "no wasm/binary hash in campaign config",
	}
	if cfg == nil {
		return out
	}
	if h := strings.TrimSpace(strings.ToLower(toString(cfg["artifact_hash"]))); len(h) == 64 && isHex64(h) {
		out["available"] = true
		out["wasm_sha256"] = h
		out["source"] = "config.artifact_hash"
		delete(out, "note")
	}
	if h := strings.TrimSpace(strings.ToLower(toString(cfg["wasm_sha256"]))); len(h) == 64 && isHex64(h) {
		out["available"] = true
		out["wasm_sha256"] = h
		if toString(out["source"]) == "" {
			out["source"] = "config.wasm_sha256"
		}
		delete(out, "note")
	}
	if hexStr := strings.TrimSpace(toString(cfg["wasm_check_hex"])); hexStr != "" {
		raw, err := hex.DecodeString(strings.TrimPrefix(strings.ToLower(hexStr), "0x"))
		if err == nil && len(raw) > 0 {
			sum := sha256.Sum256(raw)
			got := hex.EncodeToString(sum[:])
			out["available"] = true
			out["wasm_sha256"] = got
			out["wasm_bytes"] = len(raw)
			out["source"] = "sha256(wasm_check_hex)"
			delete(out, "note")
		}
	}
	if h := strings.TrimSpace(strings.ToLower(toString(cfg["binary_sha256"]))); h != "" {
		out["available"] = true
		out["binary_sha256"] = h
		if toString(out["source"]) == "" {
			out["source"] = "config.binary_sha256"
		}
		delete(out, "note")
	}
	if h := strings.TrimSpace(strings.ToLower(toString(cfg["binary_hash"]))); h != "" {
		out["available"] = true
		out["binary_sha256"] = h
		if toString(out["source"]) == "" {
			out["source"] = "config.binary_hash"
		}
		delete(out, "note")
	}
	if h := strings.TrimSpace(strings.ToLower(toString(cfg["harness_hash"]))); h != "" {
		out["available"] = true
		out["harness_hash"] = h
		if toString(out["source"]) == "" {
			out["source"] = "config.harness_hash"
		}
		delete(out, "note")
	}
	pin := strings.TrimSpace(toString(cfg["hunt_pin_sha"]))
	if pin == "" {
		pin = strings.TrimSpace(toString(cfg["pin_sha"]))
	}
	if pin != "" {
		out["available"] = true
		out["pin_sha"] = pin
		if toString(out["source"]) == "" {
			out["source"] = "config.hunt_pin_sha"
		}
		delete(out, "note")
	}
	return out
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, r := range s {
		ok := (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')
		if !ok {
			return false
		}
	}
	return true
}

func baselineCampaignID(cfg map[string]any) string {
	if cfg == nil {
		return ""
	}
	for _, k := range []string{"base_campaign_id", "baseline_campaign_id", "prior_campaign_id"} {
		raw := strings.TrimSpace(toString(cfg[k]))
		if raw != "" {
			return cleanFuzzID(raw, "campaign")
		}
	}
	return ""
}

func stampTargetFingerprint(cfg map[string]any) {
	if cfg == nil {
		return
	}
	fp := buildTargetFingerprint(cfg)
	if fp["available"] != true {
		return
	}
	if v := toString(fp["wasm_sha256"]); v != "" {
		if toString(cfg["wasm_sha256"]) == "" {
			cfg["wasm_sha256"] = v
		}
		if toString(cfg["artifact_hash"]) == "" {
			cfg["artifact_hash"] = v
		}
	}
	if v := toString(fp["binary_sha256"]); v != "" && toString(cfg["binary_sha256"]) == "" {
		cfg["binary_sha256"] = v
	}
}

func stubBaselineDiff(reason string) map[string]any {
	return map[string]any{
		"available": false,
		"stub":      true,
		"note":      reason,
		"coverage_delta": map[string]any{
			"new_edges": nil,
			"new_paths": nil,
		},
		"new_issues":    []fuzzDiffItem{},
		"closed_issues": []fuzzDiffItem{},
	}
}

func estimatePulseETA(runsDone, budgetRuns int, elapsedSec int64, budgetSeconds int, status string) map[string]any {
	out := map[string]any{
		"eta_sec":         -1,
		"eta_source":      "none",
		"progress_note":   "",
		"honest_progress": true,
	}
	if status == "completed" || status == "cancelled" {
		out["eta_sec"] = 0
		out["eta_source"] = "terminal"
		out["progress_note"] = "campaign finished"
		return out
	}
	remainingRuns := budgetRuns - runsDone
	if remainingRuns < 0 {
		remainingRuns = 0
	}
	if budgetRuns > 0 && runsDone >= budgetRuns {
		out["eta_sec"] = 0
		out["eta_source"] = "budget_runs_met"
		out["progress_note"] = "run budget reached; awaiting completion"
		return out
	}
	rate := 0.0
	if elapsedSec > 0 && runsDone > 0 {
		rate = float64(runsDone) / float64(elapsedSec)
	}
	etaFromRate := -1
	if rate > 0 && remainingRuns > 0 {
		etaFromRate = int(float64(remainingRuns)/rate + 0.5)
	}
	etaFromWall := -1
	if budgetSeconds > 0 && elapsedSec >= 0 {
		left := int64(budgetSeconds) - elapsedSec
		if left < 0 {
			left = 0
		}
		etaFromWall = int(left)
	}
	switch {
	case etaFromRate >= 0 && (etaFromWall < 0 || etaFromRate <= etaFromWall):
		out["eta_sec"] = etaFromRate
		out["eta_source"] = "runs_per_sec"
		out["progress_note"] = fmt.Sprintf("~%d runs left at %.2f runs/s", remainingRuns, rate)
	case etaFromWall >= 0:
		out["eta_sec"] = etaFromWall
		out["eta_source"] = "budget_seconds"
		out["progress_note"] = "wall-clock budget remaining (run rate unknown or lower confidence)"
	default:
		out["progress_note"] = "ETA unavailable — need heartbeat progress (runs_done) and elapsed time"
		out["honest_progress"] = runsDone > 0 || elapsedSec > 0
	}
	out["remaining_runs"] = remainingRuns
	out["runs_per_sec"] = rate
	return out
}

func buildRunHonesty(c fuzzCampaign, runsDone, edges, paths int, leftoverHMC float64, leftoverKnown bool) map[string]any {
	cfg := c.Config
	if cfg == nil {
		cfg = map[string]any{}
	}
	sum := c.Summary
	if sum == nil {
		sum = map[string]any{}
	}
	budget := c.BudgetRuns
	leftRuns := 0
	if budget > runsDone {
		leftRuns = budget - runsDone
	}
	engine := strings.TrimSpace(toString(cfg["hunt_engine"]))
	if engine == "" {
		engine = strings.TrimSpace(toString(cfg["engine"]))
	}
	if engine == "" {
		engine = "not recorded"
	}
	sanitizer := strings.TrimSpace(toString(cfg["hunt_sanitizer_profile"]))
	if hunt.IsMSANHunt(cfg) {
		sanitizer = "msan"
	}
	if sanitizer == "" {
		sanitizer = "not recorded"
	}
	isolate := "not recorded"
	if v := strings.TrimSpace(toString(sum["hunt_isolate"])); v != "" {
		isolate = v
	} else if v := strings.TrimSpace(toString(cfg["hunt_isolate"])); v != "" {
		isolate = v
	}
	execs := "not recorded"
	if n := intFromAny(sum["execs"]); n > 0 {
		execs = fmt.Sprintf("%d", n)
	} else if n := intFromAny(sum["total_execs"]); n > 0 {
		execs = fmt.Sprintf("%d", n)
	}
	skipped := "not recorded"
	if _, ok := sum["soft_skips"]; ok {
		skipped = fmt.Sprintf("%d", intFromAny(sum["soft_skips"]))
	} else if _, ok := sum["shards_skipped"]; ok {
		skipped = fmt.Sprintf("%d", intFromAny(sum["shards_skipped"]))
	}
	stalled := false
	if v, ok := sum["coverage_stalled"].(bool); ok {
		stalled = v
	}
	reason := strings.TrimSpace(toString(sum["complete_reason"]))
	if reason == "" {
		if strings.EqualFold(strings.TrimSpace(c.Status), "completed") || strings.EqualFold(strings.TrimSpace(c.Status), "cancelled") {
			reason = "not recorded"
		} else {
			reason = "still running"
		}
	}
	harnessHash := strings.TrimSpace(toString(cfg["harness_hash"]))
	if harnessHash == "" {
		harnessHash = "not recorded"
	}
	pinSHA := strings.TrimSpace(toString(cfg["hunt_pin_sha"]))
	if pinSHA == "" {
		pinSHA = strings.TrimSpace(toString(cfg["pin_sha"]))
	}
	if pinSHA == "" {
		pinSHA = "not recorded"
	}
	crashTrim := "not recorded"
	if _, ok := cfg["hunt_trim"]; ok {
		if truthy(cfg["hunt_trim"]) {
			crashTrim = "on"
		} else {
			crashTrim = "off"
		}
	}
	edgePay := strings.TrimSpace(toString(cfg["hunt_edge_pay"]))
	if edgePay == "" {
		edgePay = "not recorded"
	}
	replay := "not recorded"
	if _, ok := cfg["bounty_requires_native"]; ok {
		if truthy(cfg["bounty_requires_native"]) {
			replay = "coordinator replay required"
		} else {
			replay = "not required"
		}
	}
	out := map[string]any{
		"clean_means":        "CLEAN means no qualifying crash-class finding in this budget. It is not a CVE claim and not a proof of security.",
		"runs_done":          runsDone,
		"budget_runs":        budget,
		"runs_left":          leftRuns,
		"coverage_edges":     edges,
		"coverage_paths":     paths,
		"coverage_stalled":   stalled,
		"complete_reason":    reason,
		"engine":             engine,
		"sanitizer_profile":  sanitizer,
		"isolate":            isolate,
		"execs":              execs,
		"shards_skipped":     skipped,
		"harness_hash":       harnessHash,
		"pin_sha":            pinSHA,
		"crash_trim":         crashTrim,
		"edge_pay":           edgePay,
		"coordinator_replay": replay,
		"failed_checks":      intFromAny(sum["failed_checks"]),
		"corpus_delta_limit": "2 MiB",
	}
	if leftoverKnown {
		out["budget_left_hmc"] = leftoverHMC
	} else {
		out["budget_left_hmc"] = "not recorded"
	}
	return out
}

// poolAttributedProgressNote is honest copy when Orders local/escrow lag the pool.
// It never invents runs — it only explains pool-attributed progress / fleet activity.
func poolAttributedProgressNote(localRuns, poolRuns, poolLeased, poolPending, escrowRuns int) string {
	if poolRuns > localRuns {
		return fmt.Sprintf(
			"Pool reports %d runs/shards done (local summary %d); settle/ACK may still be catching up — pool-attributed, not fake local runs",
			poolRuns, localRuns)
	}
	if escrowRuns >= 0 && poolRuns > escrowRuns {
		return fmt.Sprintf(
			"Pool reports %d runs done; local escrow settled %d (settle-pull lag) — progress is pool-attributed",
			poolRuns, escrowRuns)
	}
	if poolRuns == 0 && (poolLeased > 0 || poolPending > 0) {
		return fmt.Sprintf(
			"Fleet working on pool: %d leased / %d pending shards (runs_done still 0 — not idle)",
			poolLeased, poolPending)
	}
	return ""
}
