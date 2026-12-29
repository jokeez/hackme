package hunt

import "testing"

func TestIsPrivateRepoHunt(t *testing.T) {
	if IsPrivateRepoHunt(nil) {
		t.Fatal("nil config is not a private repo hunt")
	}
	if IsPrivateRepoHunt(map[string]any{"hunt_source": "catalog", "upstream_target_id": "jsmn"}) {
		t.Fatal("catalog hunt must stay public-catalog")
	}
	for _, cfg := range []map[string]any{
		{"hunt_source": "inventory"},
		{"hunt_source": "customer_repo"},
		{"hunt_git_url": "https://example.invalid/private.git"},
		{"hunt_pin_path": "/var/lib/hunt/private"},
		{"hunt_inventory_path": "fuzz/target.c"},
		{"hunt_private_repo": true},
	} {
		if !IsPrivateRepoHunt(cfg) {
			t.Fatalf("expected private: %#v", cfg)
		}
	}
}

func TestStampPrivateRepoBoundaryDisablesPublicProof(t *testing.T) {
	cfg := map[string]any{
		"hunt_source":  "inventory",
		"public_proof": true,
		"hunt_git_url": "https://example.invalid/private.git",
	}
	StampPrivateRepoBoundary(cfg)
	if cfg["hunt_private_repo"] != true {
		t.Fatalf("stamp missing: %#v", cfg)
	}
	if cfg["public_proof"] != false {
		t.Fatalf("public_proof must fail closed: %#v", cfg)
	}
	catalog := map[string]any{"hunt_source": "catalog", "public_proof": true}
	StampPrivateRepoBoundary(catalog)
	if _, ok := catalog["hunt_private_repo"]; ok {
		t.Fatalf("catalog must not be stamped private: %#v", catalog)
	}
	if catalog["public_proof"] != true {
		t.Fatal("catalog public_proof must stay caller-controlled")
	}
}
