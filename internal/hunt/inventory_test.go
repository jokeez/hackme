package hunt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScanInventoryFindsMarker(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "fuzz_me.c")
	if err := os.WriteFile(src, []byte("int LLVMFuzzerTestOneInput(const uint8_t *d, size_t n) { return 0; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := ScanInventory(dir, dir, 50, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Targets) != 1 {
		t.Fatalf("targets=%d want 1", len(res.Targets))
	}
	if res.Targets[0].Source != "inventory" {
		t.Fatalf("source=%s", res.Targets[0].Source)
	}
}

func TestScanInventoryFindsRustFuzzTarget(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Cargo.toml"), []byte("[package]\nname=\"demo\"\nversion=\"0.1.0\"\nedition=\"2021\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "fuzz_parse.rs")
	body := "#![no_main]\nuse libfuzzer_sys::fuzz_target;\nfuzz_target!(|data: &[u8]| { let _ = data; });\n"
	if err := os.WriteFile(src, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := ScanInventory(dir, dir, 50, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Targets) != 1 {
		t.Fatalf("targets=%d want 1", len(res.Targets))
	}
	if res.Targets[0].Language != "rust" {
		t.Fatalf("language=%s", res.Targets[0].Language)
	}
	foundCargo := false
	for _, h := range res.BuildHints {
		if h == "cargo_present" {
			foundCargo = true
		}
	}
	if !foundCargo {
		t.Fatalf("build_hints=%v want cargo_present", res.BuildHints)
	}
}

func TestListCatalogTargetsIncludesRustLanguage(t *testing.T) {
	root, err := repoRootForTest()
	if err != nil {
		t.Skip(err)
	}
	targets, err := ListCatalogTargets(root, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, tg := range targets {
		if tg.ID == "serde_json" {
			if tg.Language != "rust" {
				t.Fatalf("serde_json language=%q", tg.Language)
			}
			return
		}
	}
	t.Skip("serde_json not in catalog yet")
}

func TestScanInventoryBlocksEtc(t *testing.T) {
	_, err := ScanInventory("", "/etc", 10, 3)
	if err == nil {
		t.Fatal("expected block for /etc")
	}
}

func TestResolveInventoryRootBlocksSecretPins(t *testing.T) {
	t.Setenv("HACKME_PREFIX", "/opt/hackme")
	t.Setenv("HOME", "/home/testuser")
	work := t.TempDir()
	for _, bad := range []string{"/opt/hackme", "/home", "/root", "/", "/home/testuser"} {
		if _, err := resolveInventoryRoot(work, bad); err == nil {
			t.Fatalf("expected block for %s", bad)
		}
	}
	// Absolute pin outside work roots (and not under HOME/tmp/repo).
	if _, err := resolveInventoryRoot(work, "/var/tmp/not-a-work-root-hackme-pin"); err == nil {
		t.Fatal("absolute pin outside work roots must be rejected")
	}
	okDir := filepath.Join(work, "customer")
	if err := os.MkdirAll(okDir, 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := resolveInventoryRoot(work, okDir)
	if err != nil {
		t.Fatalf("allowlisted absolute under work root: %v", err)
	}
	if filepath.Clean(got) != filepath.Clean(okDir) {
		t.Fatalf("got %s want %s", got, okDir)
	}
}

func TestListCatalogTargets(t *testing.T) {
	root, err := repoRootForTest()
	if err != nil {
		t.Skip(err)
	}
	targets, err := ListCatalogTargets(root, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) == 0 {
		t.Fatal("expected catalog targets")
	}
	found := false
	for _, tg := range targets {
		if tg.ReuseReady && tg.Source == "catalog" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("no reuse-ready catalog target")
	}
	for _, tg := range targets {
		if strings.Contains(tg.Disclosure, "Phase 2") || strings.Contains(tg.Disclosure, "Hunt inventory + Accept") {
			t.Fatalf("catalog disclaimer still points at inventory as the next pool path: %q", tg.Disclosure)
		}
		if !strings.Contains(tg.Disclosure, "Catalog Hunt remains the pool Start path") {
			t.Fatalf("catalog disclaimer must keep catalog Hunt as the pool Start path: %q", tg.Disclosure)
		}
		if !strings.Contains(tg.Disclosure, "Linux-only") {
			t.Fatalf("catalog disclaimer must say Hunt is Linux-only: %q", tg.Disclosure)
		}
		if !strings.Contains(tg.Disclosure, "hunt_diff pool workers stay off") {
			t.Fatalf("catalog disclaimer must say hunt_diff pool workers stay off: %q", tg.Disclosure)
		}
	}
}

func repoRootForTest() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	dir := wd
	for i := 0; i < 8; i++ {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			if _, err2 := os.Stat(filepath.Join(dir, "upstream", "oss_cve_targets.json")); err2 == nil {
				return dir, nil
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", os.ErrNotExist
}
