package hunt

import "strings"

// IsPrivateRepoHunt reports a customer Hunt whose source is not the public
// catalog. Inventory, a pinned path, a git URL, or an explicit stamp all count.
// Catalog OSS campaigns stay public-marketplace listable.
func IsPrivateRepoHunt(cfg map[string]any) bool {
	if cfg == nil {
		return false
	}
	if truthyConfig(cfg["hunt_private_repo"]) {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(cfgString(cfg, "hunt_source"))) {
	case "inventory", "customer_repo":
		return true
	}
	for _, key := range []string{"hunt_git_url", "hunt_pin_path", "hunt_inventory_path", "hunt_inventory_root"} {
		if strings.TrimSpace(cfgString(cfg, key)) != "" {
			return true
		}
	}
	return false
}

// StampPrivateRepoBoundary marks a customer Hunt so later stages can keep the
// same payer-only report rule. Public proof stays off.
func StampPrivateRepoBoundary(cfg map[string]any) {
	if cfg == nil || !IsPrivateRepoHunt(cfg) {
		return
	}
	cfg["hunt_private_repo"] = true
	cfg["public_proof"] = false
}

// WorkerClaimOmitsRepoPaths is true for every Hunt claim. Workers fetch the
// published harness bytes and the current input; they do not need the payer
// tree path, git URL, inventory root, or source-relative path.
func WorkerClaimOmitsRepoPaths(cfg map[string]any) bool {
	return cfg != nil
}

// CloneConfigMap copies a campaign config so register can strip coordinator
// fields without mutating the payer node's local Hunt record.
func CloneConfigMap(cfg map[string]any) map[string]any {
	if cfg == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(cfg))
	for k, v := range cfg {
		out[k] = v
	}
	return out
}

// StripCoordinatorRepoPaths removes customer tree locations from a Hunt
// campaign config before the coordinator stores it. Replay uses the published
// harness hash. Catalog OSS Hunts keep upstream_target_id.
func StripCoordinatorRepoPaths(cfg map[string]any) {
	if cfg == nil {
		return
	}
	for _, key := range []string{
		"hunt_pin_path",
		"hunt_git_url",
		"hunt_git_ref",
		"hunt_inventory_root",
		"hunt_inventory_path",
		"hunt_source_rel",
		"hunt_diff_left_harness",
		"hunt_diff_right_harness",
		"corpus_dir",
		"hunt_diff_corpus_dir",
		"hunt_target_desc",
		"hunt_hire_source_rel",
		"source_rel",
	} {
		delete(cfg, key)
	}
}

func truthyConfig(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		s := strings.TrimSpace(strings.ToLower(t))
		return s == "1" || s == "true" || s == "yes" || s == "on"
	case float64:
		return t != 0
	case int:
		return t != 0
	default:
		return false
	}
}
