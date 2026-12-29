package hunt

// Hunt differential: replay the same frozen inputs on two catalog builds or two
// pinned local harnesses of one target family. The node/coordinator rechecks
// every input. Worker self-report is ignored.
//
// This is a local/admin smoke. No divergence on those inputs is not a proof
// that the two versions or implementations are equivalent.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"hackme/internal/fuzzupstream"
)

const (
	DiffPackageKey     = "hunt_diff"
	DiffBudgetHMC      = 20.0
	DiffMinBudgetHMC   = 15.0
	diffMaxFiles       = 32
	diffMaxFileBytes   = 64 << 10
	diffMaxTotalBytes  = 2 << 20
	diffDefaultWallSec = 90
	diffAssuranceNote  = "Hunt differential replays the same frozen inputs on two catalog builds or two pinned harnesses of one target family. The coordinator/node rechecks every input. A worker self-report is ignored. No divergence on those inputs is a smoke, not a proof that the two versions or implementations are equivalent. Timeouts and exec failures fail closed."
	diffStoreName      = "hunt-differential"
)

// DiffWorkerReport is an untrusted worker claim. Replay never copies it into
// the coordinator result.
type DiffWorkerReport struct {
	Verdict     string          `json:"verdict,omitempty"`
	Complete    *bool           `json:"complete,omitempty"`
	Divergences json.RawMessage `json:"divergences,omitempty"`
	Note        string          `json:"note,omitempty"`
}

// DiffRequest is one local/admin differential run.
type DiffRequest struct {
	Family          string            `json:"family"`
	LeftTargetID    string            `json:"left_target_id"`
	RightTargetID   string            `json:"right_target_id"`
	LeftHarness     string            `json:"left_harness"`
	RightHarness    string            `json:"right_harness"`
	CorpusDir       string            `json:"corpus_dir"`
	InputsHex       []string          `json:"inputs_hex"`
	Title           string            `json:"title"`
	PoolDistributed bool              `json:"pool_distributed"`
	BudgetHMC       float64           `json:"budget_hmc"`
	WorkerReport    *DiffWorkerReport `json:"worker_report,omitempty"`
}

// DiffSideObs is one coordinator-observed harness result.
type DiffSideObs struct {
	Crash            bool   `json:"crash"`
	Hygiene          bool   `json:"hygiene,omitempty"`
	Bucket           string `json:"bucket,omitempty"`
	Trap             string `json:"trap,omitempty"`
	SanitizerClass   string `json:"sanitizer_class,omitempty"`
	SanitizerSubtype string `json:"sanitizer_subtype,omitempty"`
	OutputSHA256     string `json:"output_sha256,omitempty"`
	OutputLen        int    `json:"output_len,omitempty"`
}

// DiffHit is one frozen input after both sides were rechecked.
type DiffHit struct {
	InputSHA256 string      `json:"input_sha256"`
	Left        DiffSideObs `json:"left"`
	Right       DiffSideObs `json:"right"`
	Kind        string      `json:"kind,omitempty"`
	Diverged    bool        `json:"diverged,omitempty"`
}

// DiffResult is the coordinator-rechecked differential smoke.
type DiffResult struct {
	ID                  string    `json:"id"`
	Family              string    `json:"family"`
	LeftTargetID        string    `json:"left_target_id,omitempty"`
	RightTargetID       string    `json:"right_target_id,omitempty"`
	LeftHarness         string    `json:"left_harness,omitempty"`
	RightHarness        string    `json:"right_harness,omitempty"`
	CorpusSHA256        string    `json:"corpus_sha256"`
	CorpusFiles         int       `json:"corpus_files"`
	Replayed            int       `json:"replayed"`
	Complete            bool      `json:"complete"`
	Divergences         int       `json:"divergences"`
	Kinds               []string  `json:"kinds,omitempty"`
	Hits                []DiffHit `json:"hits,omitempty"`
	Verdict             string    `json:"verdict"`
	WorkerReportIgnored bool      `json:"worker_report_ignored"`
	PoolDistributed     bool      `json:"pool_distributed"`
	BudgetHMC           float64   `json:"budget_hmc"`
	AssuranceNote       string    `json:"assurance_note"`
}

// DiffReplayInput runs one isolated harness input. Tests replace this.
var DiffReplayInput = defaultDiffReplayInput

// DiffEnsureCatalogHarness builds a catalog ASAN harness. Tests replace this.
var DiffEnsureCatalogHarness = defaultDiffEnsureCatalogHarness

func defaultDiffEnsureCatalogHarness(ctx context.Context, repoRoot, targetID string) (string, error) {
	hash, err := CatalogHarnessHash(repoRoot, targetID)
	if err != nil {
		return "", err
	}
	return EnsureHarnessBinary(ctx, repoRoot, targetID, hash)
}

func defaultDiffReplayInput(ctx context.Context, harness string, input []byte) (DiffSideObs, error) {
	var captured string
	inner := IsolatedHarnessRunner()
	opts := fuzzupstream.DefaultRunInputOpts()
	opts.DetectLeaks = true
	opts.Runner = func(ctx context.Context, bin string, args []string, env []string, stdin []byte, wall time.Duration) (string, error) {
		out, err := inner(ctx, bin, args, env, stdin, wall)
		captured = out
		return out, err
	}
	crash, info, _, err := fuzzupstream.RunInputDetailed(ctx, harness, input, opts)
	if err != nil && !crash {
		return DiffSideObs{}, err
	}
	obs := DiffSideObs{Crash: crash}
	if crash {
		trap := fuzzupstream.FormatHuntTrap(info)
		obs.Trap = trap
		obs.Hygiene = regressionHygiene(info)
		obs.SanitizerClass = strings.TrimSpace(info.Class)
		obs.SanitizerSubtype = strings.TrimSpace(info.Subtype)
		if obs.Hygiene {
			class := obs.SanitizerClass
			if class == "" {
				class = "sanitizer"
			}
			sub := obs.SanitizerSubtype
			if sub == "" {
				sub = "informational"
			}
			obs.Bucket = "hygiene|" + class + "|" + sub
		} else {
			obs.Bucket = regressionCrashBucket(info, trap)
		}
		return obs, nil
	}
	norm := strings.TrimSpace(captured)
	if norm != "" {
		sum := sha256.Sum256([]byte(norm))
		obs.OutputSHA256 = hex.EncodeToString(sum[:])
		obs.OutputLen = len(norm)
	}
	return obs, nil
}

// DiffStoreDir is {dataDir}/hunt-differential.
func DiffStoreDir(dataDir string) (string, error) {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return "", fmt.Errorf("hunt diff: data dir required")
	}
	return SafeJoinUnder(dataDir, diffStoreName)
}

// NewDiffID returns a store key.
func NewDiffID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "hunt-diff-" + hex.EncodeToString(b[:]), nil
}

// RejectDiffPaidOrPool fail-closes paid or pool requests on the local/admin
// smoke path. Paid Hub orders use package hunt_diff instead.
func RejectDiffPaidOrPool(req DiffRequest) error {
	if req.PoolDistributed {
		return fmt.Errorf("hunt diff: pool_distributed is not enabled on the admin smoke; paid hunt_diff stays on coordinator recheck")
	}
	if req.BudgetHMC > 0 {
		return fmt.Errorf("hunt diff: admin smoke budget_hmc must be 0; buy package hunt_diff for a paid Hub order")
	}
	return nil
}

// IsDiffPackage reports the paid Hunt differential SKU.
func IsDiffPackage(pkg string) bool {
	switch strings.TrimSpace(strings.ToLower(pkg)) {
	case DiffPackageKey, "differential", "diff":
		return true
	default:
		return false
	}
}

// IsDiffHunt reports a campaign that bought the differential SKU.
func IsDiffHunt(cfg map[string]any) bool {
	if cfg == nil {
		return false
	}
	if IsDiffPackage(cfgString(cfg, "hunt_package")) {
		return true
	}
	return truthyConfig(cfg["hunt_diff"])
}

// PrepareDifferential resolves the two harnesses and freezes the input set.
func PrepareDifferential(ctx context.Context, repoRoot, dataDir string, req DiffRequest) (DiffResult, string, string, []regressFile, error) {
	defer withForcedHuntCage()()
	var zero DiffResult
	if err := RejectDiffPaidOrPool(req); err != nil {
		return zero, "", "", nil, err
	}
	if repoRoot == "" {
		repoRoot = RepoRoot()
	}
	family := strings.TrimSpace(req.Family)
	leftID := strings.TrimSpace(req.LeftTargetID)
	rightID := strings.TrimSpace(req.RightTargetID)
	leftPath := strings.TrimSpace(req.LeftHarness)
	rightPath := strings.TrimSpace(req.RightHarness)
	catalog := leftID != "" || rightID != ""
	local := leftPath != "" || rightPath != ""
	if catalog && local {
		return zero, "", "", nil, fmt.Errorf("hunt diff: use catalog target ids or local harness paths, not both")
	}
	if !catalog && !local {
		return zero, "", "", nil, fmt.Errorf("hunt diff: catalog target ids or local harness paths required")
	}

	var leftBin, rightBin string
	if catalog {
		if leftID == "" || rightID == "" {
			return zero, "", "", nil, fmt.Errorf("hunt diff: left_target_id and right_target_id required")
		}
		if leftID == rightID {
			return zero, "", "", nil, fmt.Errorf("hunt diff: catalog sides must be two distinct target ids")
		}
		lt, err := CatalogTarget(repoRoot, leftID)
		if err != nil {
			return zero, "", "", nil, err
		}
		rt, err := CatalogTarget(repoRoot, rightID)
		if err != nil {
			return zero, "", "", nil, err
		}
		ld := strings.TrimSpace(lt.Driver)
		rd := strings.TrimSpace(rt.Driver)
		if ld == "" || rd == "" || ld != rd {
			return zero, "", "", nil, fmt.Errorf("hunt diff: catalog targets must share one driver family")
		}
		if family == "" {
			family = ld
		}
		if family != ld && family != leftID && family != rightID {
			return zero, "", "", nil, fmt.Errorf("hunt diff: family %q does not match catalog driver %q", family, ld)
		}
		leftBin, err = DiffEnsureCatalogHarness(ctx, repoRoot, leftID)
		if err != nil {
			return zero, "", "", nil, fmt.Errorf("hunt diff: left catalog harness: %w", err)
		}
		rightBin, err = DiffEnsureCatalogHarness(ctx, repoRoot, rightID)
		if err != nil {
			return zero, "", "", nil, fmt.Errorf("hunt diff: right catalog harness: %w", err)
		}
	} else {
		if family == "" {
			return zero, "", "", nil, fmt.Errorf("hunt diff: family required for local harnesses")
		}
		if leftPath == "" || rightPath == "" {
			return zero, "", "", nil, fmt.Errorf("hunt diff: left_harness and right_harness required")
		}
		var err error
		leftBin, err = resolveDiffLocalHarness(repoRoot, dataDir, leftPath)
		if err != nil {
			return zero, "", "", nil, fmt.Errorf("hunt diff: left harness: %w", err)
		}
		rightBin, err = resolveDiffLocalHarness(repoRoot, dataDir, rightPath)
		if err != nil {
			return zero, "", "", nil, fmt.Errorf("hunt diff: right harness: %w", err)
		}
		if leftBin == rightBin {
			return zero, "", "", nil, fmt.Errorf("hunt diff: local harness paths must be distinct")
		}
	}

	files, err := loadDiffInputs(repoRoot, dataDir, req)
	if err != nil {
		return zero, "", "", nil, err
	}
	if len(files) == 0 {
		return zero, "", "", nil, fmt.Errorf("hunt diff: frozen input set is empty")
	}
	id, err := NewDiffID()
	if err != nil {
		return zero, "", "", nil, err
	}
	if err := freezeDiffInputs(dataDir, id, files); err != nil {
		return zero, "", "", nil, err
	}
	prep := DiffResult{
		ID:            id,
		Family:        family,
		LeftTargetID:  leftID,
		RightTargetID: rightID,
		AssuranceNote: diffAssuranceNote,
		CorpusSHA256:  corpusDigest(files),
		CorpusFiles:   len(files),
	}
	return prep, leftBin, rightBin, files, nil
}

// ReplayDifferential runs each frozen input on both harnesses under isolate.
// Worker reports are ignored. Incomplete replay is not a match.
func ReplayDifferential(ctx context.Context, leftBin, rightBin string, files []regressFile, wall time.Duration, worker *DiffWorkerReport) (DiffResult, error) {
	defer withForcedHuntCage()()
	out := DiffResult{
		AssuranceNote:       diffAssuranceNote,
		WorkerReportIgnored: worker != nil,
		CorpusFiles:         len(files),
		Verdict:             "incomplete",
	}
	leftBin = strings.TrimSpace(leftBin)
	rightBin = strings.TrimSpace(rightBin)
	if leftBin == "" || rightBin == "" {
		return out, fmt.Errorf("hunt diff: both harnesses required")
	}
	if len(files) == 0 {
		return out, fmt.Errorf("hunt diff: frozen input set is empty")
	}
	if wall <= 0 {
		wall = time.Duration(diffDefaultWallSec) * time.Second
	}
	deadline := time.Now().Add(wall)
	kindSet := map[string]struct{}{}
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			out.Complete = false
			out.Verdict = "incomplete"
			return out, err
		}
		if !time.Now().Before(deadline) {
			out.Complete = false
			out.Verdict = "incomplete"
			return out, nil
		}
		left, err := DiffReplayInput(ctx, leftBin, f.bytes)
		if err != nil {
			out.Complete = false
			out.Verdict = "incomplete"
			return out, fmt.Errorf("hunt diff: left replay %s: %w", shortSHA(f.sha), err)
		}
		right, err := DiffReplayInput(ctx, rightBin, f.bytes)
		if err != nil {
			out.Complete = false
			out.Verdict = "incomplete"
			return out, fmt.Errorf("hunt diff: right replay %s: %w", shortSHA(f.sha), err)
		}
		out.Replayed++
		hit := DiffHit{InputSHA256: f.sha, Left: left, Right: right}
		if kind, diverged := classifyDiff(left, right); diverged {
			hit.Diverged = true
			hit.Kind = kind
			out.Divergences++
			kindSet[kind] = struct{}{}
		}
		out.Hits = append(out.Hits, hit)
	}
	out.Complete = out.Replayed == out.CorpusFiles && out.CorpusFiles > 0
	out.Kinds = keysSorted(kindSet)
	if !out.Complete {
		out.Verdict = "incomplete"
		return out, nil
	}
	if out.Divergences > 0 {
		out.Verdict = "divergence"
		return out, nil
	}
	out.Verdict = "no_divergence_on_inputs"
	return out, nil
}

// StoreDifferentialResult writes the coordinator result next to the frozen corpus.
func StoreDifferentialResult(dataDir string, res DiffResult) error {
	store, err := DiffStoreDir(dataDir)
	if err != nil {
		return err
	}
	base, err := SafeJoinUnder(store, res.ID)
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return err
	}
	path, err := SafeJoinUnder(base, "result.json")
	if err != nil {
		return err
	}
	return fsWriteFile(path, raw, 0o644)
}

func classifyDiff(left, right DiffSideObs) (string, bool) {
	if left.Crash != right.Crash {
		side := left
		if right.Crash {
			side = right
		}
		if side.Hygiene || strings.TrimSpace(side.SanitizerClass) != "" {
			return "sanitizer", true
		}
		return "crash_class", true
	}
	if left.Crash && right.Crash {
		if left.Hygiene != right.Hygiene {
			return "sanitizer", true
		}
		if left.Bucket != right.Bucket {
			if left.Hygiene || right.Hygiene {
				return "sanitizer", true
			}
			return "crash_class", true
		}
		return "", false
	}
	if left.OutputSHA256 != right.OutputSHA256 {
		return "output", true
	}
	return "", false
}

func resolveDiffLocalHarness(repoRoot, dataDir, path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", fmt.Errorf("path required")
	}
	if strings.Contains(path, "\x00") {
		return "", fmt.Errorf("path rejected")
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(repoRoot, path)
	}
	abs, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("harness not found")
	}
	resolved, err = filepath.Abs(filepath.Clean(resolved))
	if err != nil {
		return "", err
	}
	if !corpusDirAllowed(resolved, repoRoot, dataDir) {
		return "", fmt.Errorf("harness must stay under the repo or data dir")
	}
	resolved, err = allowlistedAbs(resolved)
	if err != nil {
		return "", err
	}
	safe, err := fuzzupstream.ValidateBinPath(resolved)
	if err != nil {
		return "", err
	}
	return safe, nil
}

func loadDiffInputs(repoRoot, dataDir string, req DiffRequest) ([]regressFile, error) {
	if strings.TrimSpace(req.CorpusDir) != "" {
		dir, err := resolveRegressionCorpusDir(repoRoot, dataDir, "", req.CorpusDir)
		if err != nil {
			return nil, fmt.Errorf("hunt diff: %w", err)
		}
		return loadDiffCorpusDir(dir)
	}
	if len(req.InputsHex) > 0 {
		return loadDiffHexInputs(req.InputsHex)
	}
	return loadDiffCatalogSeeds(repoRoot)
}

func loadDiffHexInputs(hexes []string) ([]regressFile, error) {
	seen := map[string]struct{}{}
	out := make([]regressFile, 0, len(hexes))
	total := 0
	for _, h := range hexes {
		h = strings.TrimSpace(h)
		if h == "" {
			continue
		}
		raw, err := hex.DecodeString(h)
		if err != nil {
			return nil, fmt.Errorf("hunt diff: inputs_hex invalid")
		}
		if len(raw) == 0 || len(raw) > diffMaxFileBytes {
			return nil, fmt.Errorf("hunt diff: input size rejected")
		}
		sum := sha256.Sum256(raw)
		sha := hex.EncodeToString(sum[:])
		if _, ok := seen[sha]; ok {
			continue
		}
		if len(out) >= diffMaxFiles {
			return nil, fmt.Errorf("hunt diff: inputs_hex exceeds %d unique inputs", diffMaxFiles)
		}
		if total+len(raw) > diffMaxTotalBytes {
			return nil, fmt.Errorf("hunt diff: inputs_hex exceeds %d total bytes", diffMaxTotalBytes)
		}
		seen[sha] = struct{}{}
		total += len(raw)
		out = append(out, regressFile{sha: sha, bytes: raw})
	}
	return out, nil
}

func loadDiffCatalogSeeds(repoRoot string) ([]regressFile, error) {
	manifest, err := fuzzupstream.LoadManifest(repoRoot)
	if err != nil {
		return nil, err
	}
	seen := map[string]struct{}{}
	out := make([]regressFile, 0, len(manifest.Seeds))
	total := 0
	for _, s := range manifest.Seeds {
		raw := []byte(s)
		if len(raw) == 0 {
			continue
		}
		if len(raw) > diffMaxFileBytes {
			return nil, fmt.Errorf("hunt diff: catalog seed exceeds %d bytes", diffMaxFileBytes)
		}
		sum := sha256.Sum256(raw)
		sha := hex.EncodeToString(sum[:])
		if _, ok := seen[sha]; ok {
			continue
		}
		if len(out) >= diffMaxFiles {
			return nil, fmt.Errorf("hunt diff: catalog seeds exceed %d unique inputs", diffMaxFiles)
		}
		if total+len(raw) > diffMaxTotalBytes {
			return nil, fmt.Errorf("hunt diff: catalog seeds exceed %d total bytes", diffMaxTotalBytes)
		}
		seen[sha] = struct{}{}
		total += len(raw)
		out = append(out, regressFile{sha: sha, bytes: raw})
	}
	return out, nil
}

func loadDiffCorpusDir(dir string) ([]regressFile, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, fmt.Errorf("hunt diff: corpus dir required")
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, fmt.Errorf("hunt diff: corpus dir not found")
	}
	resolved, err = filepath.Abs(filepath.Clean(resolved))
	if err != nil {
		return nil, err
	}
	resolved, err = allowlistedAbs(resolved)
	if err != nil {
		return nil, fmt.Errorf("hunt diff: corpus dir not found")
	}
	entries, err := fsReadDir(resolved)
	if err != nil {
		return nil, fmt.Errorf("hunt diff: corpus dir: %w", err)
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	seen := map[string]struct{}{}
	out := make([]regressFile, 0, len(names))
	total := 0
	for _, name := range names {
		path := filepath.Join(resolved, name)
		raw, err := ReadRegularCorpusFileUnder(resolved, path, diffMaxFileBytes)
		if err != nil {
			return nil, fmt.Errorf("hunt diff: corpus file rejected: %w", err)
		}
		sum := sha256.Sum256(raw)
		sha := hex.EncodeToString(sum[:])
		if _, ok := seen[sha]; ok {
			continue
		}
		if len(out) >= diffMaxFiles {
			return nil, fmt.Errorf("hunt diff: corpus_dir exceeds %d unique inputs", diffMaxFiles)
		}
		if total+len(raw) > diffMaxTotalBytes {
			return nil, fmt.Errorf("hunt diff: corpus_dir exceeds %d total bytes", diffMaxTotalBytes)
		}
		seen[sha] = struct{}{}
		total += len(raw)
		out = append(out, regressFile{sha: sha, bytes: raw})
	}
	return out, nil
}

func freezeDiffInputs(dataDir, id string, files []regressFile) error {
	store, err := DiffStoreDir(dataDir)
	if err != nil {
		return err
	}
	if err := fsMkdirAll(store, 0o755); err != nil {
		return err
	}
	base, err := SafeJoinUnder(store, id)
	if err != nil {
		return err
	}
	if err := fsMkdir(base, 0o755); err != nil {
		return err
	}
	corpusOut, err := SafeJoinUnder(base, "corpus")
	if err != nil {
		return err
	}
	if err := fsMkdir(corpusOut, 0o755); err != nil {
		return err
	}
	for _, f := range files {
		dst, err := SafeJoinUnder(corpusOut, f.sha)
		if err != nil {
			return err
		}
		if err := fsWriteFile(dst, f.bytes, 0o644); err != nil {
			return err
		}
	}
	man := map[string]any{
		"id":            id,
		"corpus_sha256": corpusDigest(files),
		"corpus_files":  len(files),
		"created_at":    time.Now().Unix(),
		"note":          diffAssuranceNote,
	}
	raw, err := json.MarshalIndent(man, "", "  ")
	if err != nil {
		return err
	}
	mp, err := SafeJoinUnder(base, "manifest.json")
	if err != nil {
		return err
	}
	return fsWriteFile(mp, raw, 0o644)
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// DiffCatalogFamily reports the shared driver when two catalog ids are a pair.
func DiffCatalogFamily(repoRoot, leftID, rightID string) (string, error) {
	lt, err := CatalogTarget(repoRoot, leftID)
	if err != nil {
		return "", err
	}
	rt, err := CatalogTarget(repoRoot, rightID)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(lt.Driver) == "" || lt.Driver != rt.Driver {
		return "", fmt.Errorf("hunt diff: catalog targets must share one driver family")
	}
	return lt.Driver, nil
}
