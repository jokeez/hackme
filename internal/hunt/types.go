// Package hunt implements Hunt MVP (repo inventory, packages, local ASAN runs).
package hunt

// PackageInfo is a customer-facing Hunt SKU preset.
type PackageInfo struct {
	Key                string  `json:"key"`
	Title              string  `json:"title"`
	BudgetHMC          float64 `json:"budget_hmc"`
	BudgetShards       int     `json:"budget_shards"`
	IterationsPerShard int     `json:"iterations_per_shard"`
	LocalBudgetIters   int     `json:"local_budget_iterations"`
	LocalTimeLimitSec  int     `json:"local_time_limit_sec"`
	MinPerShard        float64 `json:"min_per_shard_hmc"`
	WallHours          string  `json:"wall_hours"`
	Summary            string  `json:"summary"`
	EscrowSplit        string  `json:"escrow_split"`
}

// TargetSummary is a catalog or inventory fuzz target entry.
type TargetSummary struct {
	ID         string   `json:"id"`
	Title      string   `json:"title"`
	Repo       string   `json:"repo,omitempty"`
	Ref        string   `json:"ref,omitempty"`
	Source     string   `json:"source"` // catalog | inventory
	Driver     string   `json:"driver,omitempty"`
	Path       string   `json:"path,omitempty"`
	Language   string   `json:"language,omitempty"` // c | cpp | rust
	WasmGuard  string   `json:"wasm_guard,omitempty"`
	CWE        []string `json:"cwe,omitempty"`
	Priority   int      `json:"priority,omitempty"`
	ReuseReady bool     `json:"reuse_ready"`
	Disclosure string   `json:"disclaimer,omitempty"`
}

// InventoryRequest scans a local path for LLVMFuzzerTestOneInput harnesses.
type InventoryRequest struct {
	Path     string `json:"path"`
	MaxFiles int    `json:"max_files,omitempty"`
	MaxDepth int    `json:"max_depth,omitempty"`
}

// InventoryResult is the response from POST /api/hunt/inventory.
type InventoryResult struct {
	Path         string          `json:"path"`
	ScannedFiles int             `json:"scanned_files"`
	Targets      []TargetSummary `json:"targets"`
	BuildHints   []string        `json:"build_hints,omitempty"`
	Disclaimer   string          `json:"disclaimer"`
}

// CreateRequest starts a Hunt campaign on the local node.
type CreateRequest struct {
	ID      string `json:"id,omitempty"`
	Title   string `json:"title"`
	Package string `json:"package"` // hunt_lite | hunt_standard | hunt_heavy | hunt_msan
	// Sanitizer / Lane select the explicit MSAN Hunt lane. Empty keeps default ASAN.
	Sanitizer       string          `json:"sanitizer,omitempty"`
	Lane            string          `json:"lane,omitempty"`
	TargetID        string          `json:"target_id,omitempty"`
	Catalog         bool            `json:"catalog,omitempty"`
	Inventory       *TargetSummary  `json:"inventory_target,omitempty"`
	Repo            *RepoPinRequest `json:"repo,omitempty"`
	TemplateAccept  bool            `json:"template_accept,omitempty"`
	BudgetHMC       float64         `json:"budget_hmc,omitempty"`
	BudgetShards    int             `json:"budget_shards,omitempty"`
	Status          string          `json:"status,omitempty"`
	PoolDistributed bool            `json:"pool_distributed,omitempty"`
	OwnerRef        string          `json:"owner_ref,omitempty"`
	// HarnessHash attaches a pool inventory campaign to an already-published
	// coordinator harness (Windows/Orders OOTB — skip local bwrap/clang build).
	// The hub must not Lstat the customer tree or its own install root
	// (/opt/hackme): the coordinator content sha is the check. When a local
	// pin is actually present, the hash must still equal
	// InventoryHarnessHash(pin, source_rel, source bytes).
	HarnessHash string `json:"harness_hash,omitempty"`
	// HarnessContentSHA256 is the builder-attested sha256 of the published binary
	// (from POST /api/fuzz/pool/hunt/harness). Required for pool attach so a
	// first-writer squat under the inventory hash cannot bind workers to malware.
	HarnessContentSHA256 string `json:"harness_content_sha256,omitempty"`
	// HuntEngine optional override (libfuzzer|aflpp|byte). Empty → package defaults.
	HuntEngine string `json:"hunt_engine,omitempty"`
	// EngineLeaseSec optional coverage-engine wall seconds (fleet ~60, deep ~90–180).
	EngineLeaseSec int `json:"engine_lease_sec,omitempty"`
	// Paid differential (package hunt_diff). Two catalog ids or two harnesses
	// of one family. Hub create rejects local harness paths and corpus_dir.
	Family                    string   `json:"family,omitempty"`
	LeftTargetID              string   `json:"left_target_id,omitempty"`
	RightTargetID             string   `json:"right_target_id,omitempty"`
	LeftHarness               string   `json:"left_harness,omitempty"`
	RightHarness              string   `json:"right_harness,omitempty"`
	LeftHarnessHash           string   `json:"left_harness_hash,omitempty"`
	RightHarnessHash          string   `json:"right_harness_hash,omitempty"`
	LeftHarnessContentSHA256  string   `json:"left_harness_content_sha256,omitempty"`
	RightHarnessContentSHA256 string   `json:"right_harness_content_sha256,omitempty"`
	LeftCommit                string   `json:"left_commit,omitempty"`
	RightCommit               string   `json:"right_commit,omitempty"`
	CorpusDir                 string   `json:"corpus_dir,omitempty"`
	InputsHex                 []string `json:"inputs_hex,omitempty"`
	// Harness-for-hire (package hunt_harness). Commit is a git SHA pin.
	// TargetDesc is a job label. Synth fields, when set, write one
	// LLVMFuzzerTestOneInput that calls the named C symbol. They do not
	// discover a function from prose.
	Commit     string `json:"commit,omitempty"`
	SourceRel  string `json:"source_rel,omitempty"`
	TargetDesc string `json:"target_desc,omitempty"`
	// Two-commit differential may name a different harness file per pin.
	LeftSourceRel  string `json:"left_source_rel,omitempty"`
	RightSourceRel string `json:"right_source_rel,omitempty"`
	// Constrained harness synthesis. All three are required together.
	// Shape is bytes_size or bytes_size_cstr. The named function must match.
	SynthInclude string `json:"synth_include,omitempty"`
	SynthSymbol  string `json:"synth_symbol,omitempty"`
	SynthShape   string `json:"synth_shape,omitempty"`
}

// HarnessBuildAPIRequest is POST /api/hunt/harness/build body.
type HarnessBuildAPIRequest struct {
	Repo           *RepoPinRequest `json:"repo,omitempty"`
	SourceRel      string          `json:"source_rel"`
	TemplateAccept bool            `json:"template_accept,omitempty"`
}
