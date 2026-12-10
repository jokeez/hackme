package fuzzingcli

import (
	"encoding/hex"
	"fmt"
	"strings"

	"hackme/internal/fuzzengine"
	"hackme/internal/gpudig"
)

// ApplyDigMutatorDict sets a rich domain mutator dictionary for a guard pack.
// Stores mutator_dict as hex so config_json round-trips without base64 corruption.
func ApplyDigMutatorDict(cfg map[string]any, packID string) {
	if cfg == nil {
		return
	}
	packID = strings.TrimSpace(strings.ToLower(packID))
	if packID == "" {
		return
	}
	dict, profile := digMutatorDictForPack(packID)
	if len(dict) == 0 {
		return
	}
	cfg["mutator_dict"] = hex.EncodeToString(dict)
	cfg["dig_mutator_profile"] = profile
}

// ApplyDigPowerScheduling tunes mutation depth for Dig tiers (pool + local).
func ApplyDigPowerScheduling(cfg map[string]any, pkgName string) {
	if cfg == nil {
		return
	}
	pkgName = strings.TrimSpace(strings.ToLower(pkgName))
	minCap := 0
	switch pkgName {
	case "scan", "starter":
		minCap = 2
	case "audit", "pro":
		minCap = 8
	case "deep", "enterprise":
		minCap = 14
	}
	if minCap > 0 {
		cur := fuzzengine.PowerMutCap(cfg)
		if cur < minCap {
			cfg["power_mut_cap"] = minCap
		}
	}
	switch pkgName {
	case "deep", "enterprise":
		if fuzzengine.ParseDepthTier(cfg) == fuzzengine.DepthBytesCorpus ||
			fuzzengine.ParseDepthTier(cfg) == fuzzengine.DepthUpstreamBinary {
			if fuzzengine.MutationRounds(cfg) < 12 {
				cfg["mutation_rounds"] = 12
			}
			if !fuzzengine.GuidedSchedulingEnabled(cfg) {
				cfg["guided_scheduling"] = true
				cfg["coverage_guided"] = true
			}
			// Deep Dig: corpus-aware havoc on the miner (claim mirrors corpus_explore_v2).
			if _, ok := cfg["corpus_explore_v2"]; !ok {
				cfg["corpus_explore_v2"] = true
			}
		}
		// Prefer deep segment size when unset; pool still applies PoolExecPerUnit cap (default 64).
		// Do not raise an explicit customer/test exec_per_unit.
		if _, ok := cfg["exec_per_unit"]; !ok {
			cfg["exec_per_unit"] = 512
		}
	case "audit", "pro":
		if !fuzzengine.GuidedSchedulingEnabled(cfg) {
			cfg["guided_scheduling"] = true
			cfg["coverage_guided"] = true
		}
		if fuzzengine.MutationRounds(cfg) < 6 {
			cfg["mutation_rounds"] = 6
		}
		if _, ok := cfg["exec_per_unit"]; !ok {
			cfg["exec_per_unit"] = 64
		}
	}
}

// DigPackageFromDepthTier maps engine depth tier to B2B package key.
func DigPackageFromDepthTier(tier fuzzengine.DepthTier) string {
	switch tier {
	case fuzzengine.DepthBytesCorpus, fuzzengine.DepthUpstreamBinary:
		return "deep"
	case fuzzengine.DepthWasmNative:
		return "audit"
	default:
		return "scan"
	}
}

// FinalizeDigCampaignConfig applies Dig depth enhancements after pack + tier merge.
func FinalizeDigCampaignConfig(cfg map[string]any, pkgName, packID, repoRoot string) map[string]any {
	if cfg == nil {
		cfg = map[string]any{}
	}
	packID = strings.TrimSpace(packID)
	if packID == "" {
		packID = strings.TrimSpace(cfgString(cfg, "guard_pack"))
	}
	if packID == "" {
		packID = strings.TrimSpace(cfgString(cfg, "guard_name"))
	}
	if strings.TrimSpace(pkgName) == "" {
		pkgName = DigPackageFromDepthTier(fuzzengine.ParseDepthTier(cfg))
	}
	// Ensure depth_tier from dig_package so Normalize/ApplyDepthTier can fill defaults.
	if _, ok := cfg["depth_tier"]; !ok {
		if pkg, err := B2BPackageFor(pkgName); err == nil {
			cfg["depth_tier"] = string(pkg.DepthTier)
		}
	}
	if _, ok := cfg["depth_tier"]; ok {
		cfg = fuzzengine.ApplyDepthTier(cfg, fuzzengine.ParseDepthTier(cfg))
	}
	if packID != "" {
		ApplyDigMutatorDict(cfg, packID)
	}
	ApplyDigPowerScheduling(cfg, pkgName)
	// Cross-miner corpus for Dig packs (scan/wasm_only stays local unless explicitly set).
	if fuzzengine.CorpusPersistNamespace(cfg) != "" && fuzzengine.ParseDepthTier(cfg) != fuzzengine.DepthWasmOnly {
		if _, ok := cfg["corpus_persist"]; !ok {
			cfg["corpus_persist"] = true
		}
	}
	// External seed merge + research feed: Deep SKU only (smoke/audit stay isolated).
	if IsDeepDigPackage(pkgName) && packID != "" && strings.TrimSpace(repoRoot) != "" {
		if n, err := MergeDigSeedCorpus(cfg, repoRoot, packID); err == nil && n > 0 {
			cfg["dig_external_seeds_merged"] = n
		}
		// Research → Dig handoff stays opt-in (HACKME_POOL_SEED_FROM_RESEARCH=1) and Deep-only.
		if researchTID := strings.TrimSpace(cfgString(cfg, "oss_research_target_id")); researchTID != "" {
			if n, err := MaybeFeedResearchSeedsToDig(repoRoot, packID, researchTID); err == nil && n > 0 {
				cfg["dig_research_seeds_fed"] = n
			}
		}
	}
	cfg["dig_package"] = strings.TrimSpace(strings.ToLower(pkgName))
	cfg["product_mode"] = DigProductMode(pkgName)
	if fuzzengine.CorpusPersistEnabled(cfg) {
		if _, ok := cfg["corpus_persist_max"]; !ok {
			max := 64
			if strings.EqualFold(pkgName, "deep") || strings.EqualFold(pkgName, "enterprise") {
				max = 128
			}
			cfg["corpus_persist_max"] = max
		}
	}
	cfg["dig_depth_profile"] = DigDepthProfile(cfg, pkgName, packID)
	return cfg
}

// DigDepthProfile returns a customer-facing depth summary string.
func DigDepthProfile(cfg map[string]any, pkgName, packID string) string {
	pkgName = strings.TrimSpace(pkgName)
	if pkgName == "" {
		pkgName = "scan"
	}
	display := B2BPackageDisplayName(pkgName)
	tier := string(fuzzengine.ParseDepthTier(cfg))
	parts := []string{display, "tier=" + tier}
	if packID != "" {
		parts = append(parts, "pack="+packID)
	}
	if fuzzengine.GuidedSchedulingEnabled(cfg) {
		parts = append(parts, "guided")
	}
	if ck := fuzzengine.CoverageKind(cfg); ck != "" {
		parts = append(parts, "coverage="+ck)
	}
	parts = append(parts,
		"mut_cap="+itoa(fuzzengine.PowerMutCap(cfg)),
		"mut_rounds="+itoa(fuzzengine.MutationRounds(cfg)),
		"exec/unit="+itoa(displayedDigExecPerUnit(cfg)),
	)
	if ns := fuzzengine.CorpusPersistNamespace(cfg); ns != "" {
		parts = append(parts, "corpus_ns="+ns)
	}
	if n := intFromCfg(cfg, "dig_external_seeds_merged"); n > 0 {
		parts = append(parts, "ext_seeds="+itoa(n))
	}
	return strings.Join(parts, " · ")
}

func digMutatorDictForPack(packID string) ([]byte, string) {
	switch packID {
	case "secrets":
		return []byte("AKIAASIAghp_github_pat_sk_live_sk_test_xoxb-xoxp-xoxa-:latest|sh|curl|SECRET|TOKEN|PASSWORD|api_key"), "secrets_supply_chain"
	case "filter_utf8":
		return []byte("\xc0\xc1\xc2\xc3\xc7=\x80\xff\xfe\xfd!=<>\"'\\n\\r\\t%00"), "utf8_display_filter"
	case "parser_expat":
		return []byte("<>&lt;&gt;&amp;CDATA<?xml\"'=/!--[]%"), "xml_parser"
	case "parser_cjson", "parser_jsmn":
		return []byte(`{}[]:,"nulltruefalse\u0000`), "json_parser"
	case "parser_yaml", "parser_libyaml":
		return []byte("%YAML---...&*!|>\"'`\t\n"), "yaml_parser"
	case "script_bounds":
		return []byte("\x4c\x4d\x4e\x4fOP_PUSHDATA520\xff\x00"), "script_push"
	case "bounds_smoke", "overflow_smoke", "state_smoke":
		return []byte("\xff\x00\x7f\x80\x9e3779b9deadbeef"), "numeric_smoke"
	case "cfgpack_msgpack_guard", "msgpack":
		return []byte("\xc0\xc1\xc2\xde\xdf\xdc\xdd\xca\xcb"), "msgpack_tokens"
	default:
		return nil, ""
	}
}

// displayedDigExecPerUnit is the exec count a pool campaign actually runs.
// The hub clamps distributed Dig to PoolExecCap (default 64). A local run
// keeps the package depth, which is what ExecPerUnit returns.
func displayedDigExecPerUnit(cfg map[string]any) int {
	n := fuzzengine.ExecPerUnit(cfg)
	if !digCampaignOnPool(cfg) {
		return n
	}
	if capN := fuzzengine.PoolExecCap(); n > capN {
		return capN
	}
	return n
}

func digCampaignOnPool(cfg map[string]any) bool {
	if cfg == nil {
		return false
	}
	for _, k := range []string{"pool_distributed", "pool_workers", "distributed_pool"} {
		switch x := cfg[k].(type) {
		case bool:
			if x {
				return true
			}
		case string:
			switch strings.ToLower(strings.TrimSpace(x)) {
			case "1", "true", "yes", "on":
				return true
			}
		}
	}
	return false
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

func itoa(n int) string {
	if n <= 0 {
		return "0"
	}
	buf := make([]byte, 0, 12)
	for n > 0 {
		buf = append([]byte{byte('0' + n%10)}, buf...)
		n /= 10
	}
	return string(buf)
}

// ApplyDigGPUMutators enables issue #13 E accelerator mutant generation (CPU eval only).
// Off by default; set dig_gpu_mutators=true on Dig campaigns that opt in.
func ApplyDigGPUMutators(cfg map[string]any, enable bool) {
	if cfg == nil || !enable {
		return
	}
	cfg["dig_gpu_mutators"] = true
	if _, ok := cfg["dig_gpu_mutator_backend"]; !ok {
		cfg["dig_gpu_mutator_backend"] = gpudig.BackendCPU
	}
	fuzzengine.EnableDeepHavocV28(cfg)
}
