package fuzzupstream

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"hackme/internal/crashexplain"
)

//go:embed oss_cve_targets.json
var embeddedOSSCVETargetsJSON []byte

// Manifest is upstream/oss_cve_targets.json.
type Manifest struct {
	Updated  string    `json:"updated"`
	Note     string    `json:"note"`
	Defaults Defaults  `json:"defaults"`
	Seeds    []string  `json:"seeds"`
	Targets  []Target  `json:"targets"`
	Rotation *Rotation `json:"rotation,omitempty"`
}

// Rotation config for nightly target selection.
type Rotation struct {
	Note  string   `json:"note"`
	Queue []string `json:"queue"`
}

// Defaults for OSS CVE hunts.
type Defaults struct {
	BudgetIterations int    `json:"budget_iterations"`
	TimeLimitSec     int    `json:"time_limit_sec"`
	MaxInputBytes    int    `json:"max_input_bytes"`
	Workers          int    `json:"workers"`
	DepthTier        string `json:"depth_tier"`
}

// Target is one real upstream OSS fuzz profile.
type Target struct {
	ID           string   `json:"id"`
	Repo         string   `json:"repo"`
	Ref          string   `json:"ref"`
	Title        string   `json:"title"`
	Driver       string   `json:"driver"`
	Language     string   `json:"language,omitempty"`      // c (default) | rust
	CargoPackage string   `json:"cargo_package,omitempty"` // Rust crate name for path dep (default: id)
	UpstreamSrc  []string `json:"upstream_src"`
	IncludeDirs  []string `json:"include_dirs"`
	WasmGuard    string   `json:"wasm_guard"`
	CWE          []string `json:"cwe"`
	Priority     int      `json:"priority"`
	BuildFlags   []string `json:"build_flags,omitempty"`
	Note         string   `json:"note,omitempty"`
	// HarnessVariant is shallow (default) or deep_v1 when a DeepDriver is selected.
	HarnessVariant string `json:"harness_variant,omitempty"`
	// DeepDriver is an optional wider stdin driver (pack/unpack, join sequences, …).
	DeepDriver string `json:"deep_driver,omitempty"`
}

const (
	HarnessVariantShallow = "shallow"
	HarnessVariantDeepV1  = "deep_v1"
)

// HarnessVariantFromEnv reads HACKME_OSS_HARNESS_VARIANT (default shallow).
func HarnessVariantFromEnv() string {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_OSS_HARNESS_VARIANT")))
	switch v {
	case HarnessVariantDeepV1, "deep", "deepv1":
		return HarnessVariantDeepV1
	default:
		return HarnessVariantShallow
	}
}

// ApplyHarnessVariant selects DeepDriver when variant is deep_v1 and DeepDriver is set.
func ApplyHarnessVariant(t Target, variant string) Target {
	variant = strings.TrimSpace(strings.ToLower(variant))
	if variant == "" {
		variant = HarnessVariantFromEnv()
	}
	switch variant {
	case HarnessVariantDeepV1, "deep", "deepv1":
		if d := strings.TrimSpace(t.DeepDriver); d != "" {
			t.Driver = d
			t.HarnessVariant = HarnessVariantDeepV1
			return t
		}
	}
	if strings.TrimSpace(t.HarnessVariant) == "" {
		t.HarnessVariant = HarnessVariantShallow
	}
	return t
}

// TargetLanguage returns normalized language (c|rust). Empty defaults to c.
func TargetLanguage(t Target) string {
	lang := strings.ToLower(strings.TrimSpace(t.Language))
	switch lang {
	case "rust", "rs":
		return "rust"
	default:
		return "c"
	}
}

// DriverSourcePath resolves tasks/sources/fuzz/oss/<driver>.{c,rs}.
func DriverSourcePath(repoRoot string, t Target) string {
	if repoRoot == "" {
		repoRoot = "."
	}
	ext := ".c"
	if TargetLanguage(t) == "rust" {
		ext = ".rs"
	}
	return filepath.Join(repoRoot, "tasks", "sources", "fuzz", "oss", t.Driver+ext)
}

// CrashFinding is a sanitizer crash on real upstream code.
type CrashFinding struct {
	TargetID         string   `json:"target_id"`
	Title            string   `json:"title"`
	Repo             string   `json:"repo"`
	InputHex         string   `json:"input_hex"`
	InputLen         int      `json:"input_len"`
	OriginalInputLen int      `json:"original_input_len,omitempty"`
	Trimmed          bool     `json:"trimmed,omitempty"`
	Sanitizer        string   `json:"sanitizer"`
	SanitizerClass   string   `json:"sanitizer_class,omitempty"`
	SanitizerSubtype string   `json:"sanitizer_subtype,omitempty"`
	SanitizerLabel   string   `json:"sanitizer_label,omitempty"`
	Tail             string   `json:"tail"`
	Iteration        int      `json:"iteration"`
	CWE              []string `json:"cwe,omitempty"`
	Disclosure       string   `json:"disclosure"`
	ArtifactPath     string   `json:"artifact_path,omitempty"`

	// Explanation is the sanitizer report parsed into facts: which function, what
	// access, how far past which allocation. Brief is that rendered for a person.
	// Both are produced where the crash happens, because the source tree the
	// snippet quotes only exists on the machine that built the target.
	Explanation *crashexplain.Explanation `json:"explanation,omitempty"`
	Brief       string                    `json:"brief,omitempty"`
}

// HuntReport is written per target or rollup.
type HuntReport struct {
	TargetID       string         `json:"target_id"`
	Title          string         `json:"title"`
	Repo           string         `json:"repo"`
	Language       string         `json:"language,omitempty"` // c | rust
	Iterations     int            `json:"iterations"`
	ElapsedSec     float64        `json:"elapsed_sec"`
	Crashes        []CrashFinding `json:"crashes"`
	Verdict        string         `json:"verdict"`
	BinaryPath     string         `json:"binary_path,omitempty"`
	ClonePath      string         `json:"clone_path,omitempty"`
	CorpusSize     int            `json:"corpus_size,omitempty"`
	CorpusSaved    int            `json:"corpus_saved,omitempty"`
	DictBytes      int            `json:"dict_bytes,omitempty"`
	CorpusDir      string         `json:"corpus_dir,omitempty"`
	HarnessVariant string         `json:"harness_variant,omitempty"`
	Driver         string         `json:"driver,omitempty"`
}

// LoadManifest reads upstream/oss_cve_targets.json from repo root.
// Desktop/Orders installs often lack the upstream/ tree — fall back to the
// embedded catalog so Catalog Hunt works from a portable zip/Setup.
func LoadManifest(repoRoot string) (*Manifest, error) {
	if repoRoot == "" {
		repoRoot = "."
	}
	p := filepath.Join(repoRoot, "upstream", "oss_cve_targets.json")
	b, err := os.ReadFile(p)
	if err != nil {
		if len(embeddedOSSCVETargetsJSON) == 0 {
			return nil, err
		}
		b = embeddedOSSCVETargetsJSON
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	if m.Defaults.BudgetIterations <= 0 {
		m.Defaults.BudgetIterations = 60000
	}
	if m.Defaults.TimeLimitSec <= 0 {
		m.Defaults.TimeLimitSec = 600
	}
	if m.Defaults.MaxInputBytes <= 0 {
		m.Defaults.MaxInputBytes = 65536
	}
	return &m, nil
}

// TargetByID finds a target or error.
func (m *Manifest) TargetByID(id string) (Target, error) {
	id = strings.TrimSpace(id)
	for _, t := range m.Targets {
		if t.ID == id {
			return t, nil
		}
	}
	return Target{}, fmt.Errorf("fuzzupstream: unknown target %q", id)
}
