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

// WorkerClaimOmitsRepoPaths is true when a pool claim must not carry the
// customer's pin, git URL, or inventory root. Workers fetch the published
// harness on the authenticated coordinator path.
func WorkerClaimOmitsRepoPaths(cfg map[string]any) bool {
	return IsPrivateRepoHunt(cfg)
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
