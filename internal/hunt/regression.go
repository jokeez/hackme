package hunt

// Hunt CI regression: replay a frozen corpus against the current harness and
// fail only when a crash-class bucket is absent from the baseline.
//
// This is a local smoke. CLEAN means the frozen inputs produced no new
// crash-class finding. It is not a proof that the repository is safe.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"hackme/internal/fuzzengine"
	"hackme/internal/fuzzupstream"
)

const (
	RegressPackageKey     = "hunt_regress"
	regressMaxFiles       = DeliverableMaxCorpus
	regressMaxFileBytes   = 64 << 10
	regressMaxTotalBytes  = 4 << 20
	regressDefaultWallSec = 180
)

var reBaselineID = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// RegressionBaseline is the frozen corpus and known crash-class set for one target.
type RegressionBaseline struct {
	ID            string   `json:"id"`
	TargetID      string   `json:"target_id"`
	CampaignID    string   `json:"campaign_id,omitempty"`
	HarnessSource string   `json:"harness_source"` // catalog | inventory
	PinPath       string   `json:"pin_path,omitempty"`
	SourceRel     string   `json:"source_rel,omitempty"`
	CommitSHA     string   `json:"commit_sha,omitempty"`
	KnownBuckets  []string `json:"known_buckets"`
	CorpusSHA256  string   `json:"corpus_sha256"`
	CorpusFiles   int      `json:"corpus_files"`
	CreatedAt     int64    `json:"created_at"`
	Note          string   `json:"note"`
	Sanitizer     string   `json:"sanitizer,omitempty"` // empty/asan = default CI ASAN replay
}

// RegressionHit is one replayed input.
type RegressionHit struct {
	InputSHA256 string `json:"input_sha256"`
	Bucket      string `json:"bucket,omitempty"`
	Trap        string `json:"trap,omitempty"`
	New         bool   `json:"new,omitempty"`
	Known       bool   `json:"known,omitempty"`
	Hygiene     bool   `json:"hygiene,omitempty"`
}

// RegressionResult is the coordinator-side replay of one frozen corpus.
type RegressionResult struct {
	BaselineID    string          `json:"baseline_id"`
	TargetID      string          `json:"target_id"`
	HarnessPath   string          `json:"harness_path,omitempty"`
	Replayed      int             `json:"replayed"`
	CorpusFiles   int             `json:"corpus_files"`
	Complete      bool            `json:"complete"`
	NewCrashes    int             `json:"new_crashes"`
	KnownCrashes  int             `json:"known_crashes"`
	Hygiene       int             `json:"hygiene"`
	NewBuckets    []string        `json:"new_buckets,omitempty"`
	KnownBuckets  []string        `json:"known_buckets,omitempty"`
	Hits          []RegressionHit `json:"hits,omitempty"`
	AssuranceNote string          `json:"assurance_note"`
}

const regressAssurance = "Hunt regression replays a frozen corpus on the current harness. Pass means no new crash-class bucket versus the baseline. Known baseline crashes stay in the report and do not fail the gate. CLEAN is a smoke of those inputs, not a proof that the repository is safe."

// RegressionStoreDir is {dataDir}/hunt-regression.
func RegressionStoreDir(dataDir string) (string, error) {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return "", fmt.Errorf("hunt regress: data dir required")
	}
	return SafeJoinUnder(dataDir, "hunt-regression")
}

// ValidBaselineID reports whether id is a safe store key.
func ValidBaselineID(id string) bool {
	return reBaselineID.MatchString(strings.TrimSpace(id))
}

// NewBaselineID returns a store key.
func NewBaselineID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "hunt-regress-" + hex.EncodeToString(b[:]), nil
}

// FreezeRegressionBaseline copies a corpus and writes the baseline manifest.
func FreezeRegressionBaseline(dataDir, repoRoot string, spec RegressionBaseline, corpusDir string) (RegressionBaseline, error) {
	defer withForcedHuntCage()()
	var zero RegressionBaseline
	if spec.ID == "" {
		id, err := NewBaselineID()
		if err != nil {
			return zero, err
		}
		spec.ID = id
	}
	spec.ID = strings.TrimSpace(strings.ToLower(spec.ID))
	if !ValidBaselineID(spec.ID) {
		return zero, fmt.Errorf("hunt regress: invalid baseline id")
	}
	spec.TargetID = strings.TrimSpace(spec.TargetID)
	if spec.TargetID == "" {
		return zero, fmt.Errorf("hunt regress: target_id required")
	}
	src := strings.TrimSpace(strings.ToLower(spec.HarnessSource))
	if src == "" {
		if strings.TrimSpace(spec.PinPath) != "" {
			src = "inventory"
		} else {
			src = "catalog"
		}
	}
	if src != "catalog" && src != "inventory" {
		return zero, fmt.Errorf("hunt regress: harness_source must be catalog or inventory")
	}
	spec.HarnessSource = src
	if src == "inventory" {
		if strings.TrimSpace(spec.PinPath) == "" || strings.TrimSpace(spec.SourceRel) == "" {
			return zero, fmt.Errorf("hunt regress: inventory baseline needs pin_path and source_rel")
		}
		pin, err := resolveInventoryRoot(repoRoot, spec.PinPath)
		if err != nil {
			return zero, err
		}
		spec.PinPath = pin
		if _, err := resolveInventorySource(spec.PinPath, spec.SourceRel); err != nil {
			return zero, err
		}
	}
	corpusDir, err := resolveRegressionCorpusDir(repoRoot, dataDir, spec.TargetID, corpusDir)
	if err != nil {
		return zero, err
	}
	files, err := loadRegressionCorpus(corpusDir)
	if err != nil {
		return zero, err
	}
	if len(files) == 0 {
		return zero, fmt.Errorf("hunt regress: corpus is empty")
	}
	store, err := RegressionStoreDir(dataDir)
	if err != nil {
		return zero, err
	}
	if err := fsMkdirAll(store, 0o755); err != nil {
		return zero, err
	}
	baseDir, err := SafeJoinUnder(store, spec.ID)
	if err != nil {
		return zero, err
	}
	if err := fsMkdir(baseDir, 0o755); err != nil {
		if os.IsExist(err) {
			return zero, fmt.Errorf("hunt regress: baseline %s already exists", spec.ID)
		}
		return zero, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = fsRemoveAll(baseDir)
		}
	}()
	corpusOut, err := SafeJoinUnder(baseDir, "corpus")
	if err != nil {
		return zero, err
	}
	if err := fsMkdir(corpusOut, 0o755); err != nil {
		return zero, err
	}
	for _, f := range files {
		name := f.sha
		dst, err := SafeJoinUnder(corpusOut, name)
		if err != nil {
			return zero, err
		}
		if err := fsWriteFile(dst, f.bytes, 0o644); err != nil {
			return zero, err
		}
	}
	spec.KnownBuckets = usableKnownBuckets(spec.KnownBuckets)
	spec.Sanitizer = strings.TrimSpace(strings.ToLower(spec.Sanitizer))
	if spec.Sanitizer == "asan" {
		spec.Sanitizer = ""
	}
	if spec.Sanitizer != "" && spec.Sanitizer != "msan" {
		return zero, fmt.Errorf("hunt regress: sanitizer must be asan or msan")
	}
	spec.CorpusSHA256 = corpusDigest(files)
	spec.CorpusFiles = len(files)
	spec.CreatedAt = time.Now().Unix()
	if spec.Note == "" {
		spec.Note = regressAssurance
	}
	raw, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		return zero, err
	}
	man, err := SafeJoinUnder(baseDir, "manifest.json")
	if err != nil {
		return zero, err
	}
	if err := fsWriteFile(man, raw, 0o644); err != nil {
		return zero, err
	}
	ok = true
	return spec, nil
}

// LoadRegressionBaseline reads a frozen baseline.
func LoadRegressionBaseline(dataDir, id string) (RegressionBaseline, string, error) {
	var zero RegressionBaseline
	id = strings.TrimSpace(strings.ToLower(id))
	if !ValidBaselineID(id) {
		return zero, "", fmt.Errorf("hunt regress: invalid baseline id")
	}
	store, err := RegressionStoreDir(dataDir)
	if err != nil {
		return zero, "", err
	}
	baseDir, err := SafeJoinUnder(store, id)
	if err != nil {
		return zero, "", err
	}
	man, err := SafeJoinUnder(baseDir, "manifest.json")
	if err != nil {
		return zero, "", err
	}
	raw, err := fsReadFile(man)
	if err != nil {
		return zero, "", fmt.Errorf("hunt regress: baseline not found")
	}
	var spec RegressionBaseline
	if err := json.Unmarshal(raw, &spec); err != nil {
		return zero, "", fmt.Errorf("hunt regress: baseline manifest invalid")
	}
	if spec.ID != id {
		return zero, "", fmt.Errorf("hunt regress: baseline id mismatch")
	}
	corpusDir, err := SafeJoinUnder(baseDir, "corpus")
	if err != nil {
		return zero, "", err
	}
	if err := VerifyFrozenCorpus(spec, corpusDir); err != nil {
		return zero, "", err
	}
	spec.KnownBuckets = usableKnownBuckets(spec.KnownBuckets)
	return spec, corpusDir, nil
}

// VerifyFrozenCorpus fail-closes when the on-disk corpus no longer matches the manifest.
func VerifyFrozenCorpus(spec RegressionBaseline, corpusDir string) error {
	files, err := loadRegressionCorpus(corpusDir)
	if err != nil {
		return err
	}
	if spec.CorpusFiles > 0 && len(files) != spec.CorpusFiles {
		return fmt.Errorf("hunt regress: frozen corpus file count mismatch")
	}
	if spec.CorpusSHA256 != "" && corpusDigest(files) != spec.CorpusSHA256 {
		return fmt.Errorf("hunt regress: frozen corpus hash mismatch")
	}
	return nil
}

// ResolveRegressionHarness rebuilds the current catalog or inventory harness.
// A frozen baseline never pins the old binary: the point of the replay is the
// harness built from the source that is on the node now.
func ResolveRegressionHarness(ctx context.Context, repoRoot string, spec RegressionBaseline) (string, error) {
	defer withForcedHuntCage()()
	if repoRoot == "" {
		repoRoot = RepoRoot()
	}
	if strings.EqualFold(strings.TrimSpace(spec.Sanitizer), "msan") {
		t, err := CatalogTarget(repoRoot, spec.TargetID)
		if err != nil {
			return "", err
		}
		bin, _, err := EnsureMSANHarness(ctx, repoRoot, t)
		if err != nil {
			return "", fmt.Errorf("hunt regress: MSAN harness build failed (no ASAN fallback): %w", err)
		}
		return bin, nil
	}
	switch spec.HarnessSource {
	case "inventory":
		pinPath, err := resolveInventoryRoot(repoRoot, spec.PinPath)
		if err != nil {
			return "", err
		}
		if _, err := resolveInventorySource(pinPath, spec.SourceRel); err != nil {
			return "", err
		}
		pin := &RepoPinResult{Path: pinPath, CommitSHA: spec.CommitSHA}
		build, err := BuildInventoryHarness(ctx, repoRoot, HarnessBuildRequest{
			Pin: pin, SourceRel: spec.SourceRel, TemplateAccept: true,
		})
		if err != nil {
			return "", err
		}
		if build == nil || strings.TrimSpace(build.BinaryPath) == "" {
			return "", fmt.Errorf("hunt regress: inventory harness build returned no binary")
		}
		return build.BinaryPath, nil
	default:
		hash, err := CatalogHarnessHash(repoRoot, spec.TargetID)
		if err != nil {
			return "", err
		}
		return EnsureHarnessBinary(ctx, repoRoot, spec.TargetID, hash)
	}
}

// ReplayRegressionCorpus runs each frozen input once under the Hunt isolate runner.
func ReplayRegressionCorpus(ctx context.Context, harness string, corpusDir string, known []string, wall time.Duration) (RegressionResult, error) {
	defer withForcedHuntCage()()
	out := RegressionResult{AssuranceNote: regressAssurance}
	harness = strings.TrimSpace(harness)
	if harness == "" {
		return out, fmt.Errorf("hunt regress: harness required")
	}
	files, err := loadRegressionCorpus(corpusDir)
	if err != nil {
		return out, err
	}
	out.CorpusFiles = len(files)
	if wall <= 0 {
		wall = time.Duration(regressDefaultWallSec) * time.Second
	}
	deadline := time.Now().Add(wall)
	knownSet := map[string]struct{}{}
	for _, b := range usableKnownBuckets(known) {
		knownSet[b] = struct{}{}
	}
	opts := fuzzupstream.DefaultRunInputOpts()
	opts.Runner = IsolatedHarnessRunner()
	opts.DetectLeaks = true
	newSet := map[string]struct{}{}
	knownHit := map[string]struct{}{}
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if !time.Now().Before(deadline) {
			out.Complete = false
			return out, nil
		}
		crash, info, _, runErr := fuzzupstream.RunInputDetailed(ctx, harness, f.bytes, opts)
		if runErr != nil && !crash {
			return out, fmt.Errorf("hunt regress: replay %s: %w", f.sha[:12], runErr)
		}
		out.Replayed++
		hit := RegressionHit{InputSHA256: f.sha}
		if !crash {
			out.Hits = append(out.Hits, hit)
			continue
		}
		trap := fuzzupstream.FormatHuntTrap(info)
		hit.Trap = trap
		if regressionHygiene(info) {
			hit.Hygiene = true
			out.Hygiene++
			out.Hits = append(out.Hits, hit)
			continue
		}
		bucket := regressionCrashBucket(info, trap)
		hit.Bucket = bucket
		if usableKnownBucket(bucket) {
			if _, ok := knownSet[bucket]; ok {
				hit.Known = true
				knownHit[bucket] = struct{}{}
				out.KnownCrashes++
				out.Hits = append(out.Hits, hit)
				continue
			}
		}
		hit.New = true
		newSet[bucket] = struct{}{}
		out.NewCrashes++
		out.Hits = append(out.Hits, hit)
	}
	out.Complete = out.Replayed == out.CorpusFiles && out.CorpusFiles > 0
	out.NewBuckets = keysSorted(newSet)
	out.KnownBuckets = keysSorted(knownHit)
	return out, nil
}

// KnownBucketsFromFindingDetail extracts a crash-class bucket from a stored finding.
func KnownBucketsFromFindingDetail(findingType string, detail map[string]any) string {
	ft := strings.TrimSpace(strings.ToLower(findingType))
	if ft == "sanitizer_informational" || ft == "" {
		return ""
	}
	if detail != nil {
		if k := strings.TrimSpace(fmt.Sprint(detail["stable_crash_key"])); usableKnownBucket(k) {
			return k
		}
		if trap := strings.TrimSpace(fmt.Sprint(detail["trap"])); trap != "" && trap != "<nil>" {
			if info, ok := fuzzupstream.ParseHuntTrap(trap); ok && regressionHygiene(info) {
				return ""
			}
			if b := fuzzengine.StableCrashBucket("native_crash", trap); usableKnownBucket(b) {
				return b
			}
		}
	}
	return ""
}

type regressFile struct {
	sha   string
	bytes []byte
}

// LoadCorpusFilesForDeliverable reads unique corpus inputs from a directory.
func LoadCorpusFilesForDeliverable(dir string) ([][]byte, error) {
	files, err := loadRegressionCorpus(dir)
	if err != nil {
		return nil, err
	}
	out := make([][]byte, 0, len(files))
	for _, f := range files {
		out = append(out, f.bytes)
	}
	return out, nil
}

func loadRegressionCorpus(dir string) ([]regressFile, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, fmt.Errorf("hunt regress: corpus dir required")
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, fmt.Errorf("hunt regress: corpus dir: %w", err)
	}
	resolved, err = filepath.Abs(filepath.Clean(resolved))
	if err != nil {
		return nil, err
	}
	resolved, err = allowlistedAbs(resolved)
	if err != nil {
		return nil, fmt.Errorf("hunt regress: corpus dir: %w", err)
	}
	entries, err := fsReadDir(resolved)
	if err != nil {
		return nil, fmt.Errorf("hunt regress: corpus dir: %w", err)
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	out := make([]regressFile, 0, len(names))
	seen := map[string]struct{}{}
	total := 0
	for _, name := range names {
		path := filepath.Join(resolved, name)
		raw, err := ReadRegularCorpusFileUnder(resolved, path, regressMaxFileBytes)
		if err != nil {
			// Empty placeholders are not replay inputs. Anything else —
			// oversized, unreadable, symlink, escape — must not be skipped:
			// a truncated freeze/replay can complete CLEAN without the omitted seed.
			if strings.Contains(err.Error(), "hunt corpus: empty") {
				continue
			}
			return nil, fmt.Errorf("hunt regress: corpus file %s: %w", name, err)
		}
		sum := sha256.Sum256(raw)
		sha := hex.EncodeToString(sum[:])
		if _, ok := seen[sha]; ok {
			continue
		}
		if len(out) >= regressMaxFiles {
			return nil, fmt.Errorf("hunt regress: corpus exceeds %d files", regressMaxFiles)
		}
		if total+len(raw) > regressMaxTotalBytes {
			return nil, fmt.Errorf("hunt regress: corpus exceeds %d bytes", regressMaxTotalBytes)
		}
		seen[sha] = struct{}{}
		total += len(raw)
		out = append(out, regressFile{sha: sha, bytes: raw})
	}
	return out, nil
}

func resolveRegressionCorpusDir(repoRoot, dataDir, targetID, corpusDir string) (string, error) {
	corpusDir = strings.TrimSpace(corpusDir)
	if corpusDir == "" {
		if repoRoot == "" {
			repoRoot = RepoRoot()
		}
		corpusDir = PersistentLibFuzzerCorpusDir(repoRoot, targetID)
	}
	abs, err := filepath.Abs(filepath.Clean(corpusDir))
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("hunt regress: corpus dir not found")
	}
	resolved, err = filepath.Abs(filepath.Clean(resolved))
	if err != nil {
		return "", err
	}
	if !corpusDirAllowed(resolved, repoRoot, dataDir) {
		return "", fmt.Errorf("hunt regress: corpus_dir must stay under the repo or data dir")
	}
	resolved, err = allowlistedAbs(resolved)
	if err != nil {
		return "", fmt.Errorf("hunt regress: corpus dir not found")
	}
	st, err := fsStat(resolved)
	if err != nil || !st.IsDir() {
		return "", fmt.Errorf("hunt regress: corpus dir not found")
	}
	return resolved, nil
}

func corpusDirAllowed(abs, repoRoot, dataDir string) bool {
	for _, root := range []string{repoRoot, dataDir} {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		absRoot, err := filepath.Abs(filepath.Clean(root))
		if err != nil {
			continue
		}
		if resolvedRoot, rerr := filepath.EvalSymlinks(absRoot); rerr == nil {
			absRoot = resolvedRoot
		}
		if abs == absRoot || strings.HasPrefix(abs, absRoot+string(os.PathSeparator)) {
			return true
		}
	}
	return false
}

func resolveInventorySource(pinPath, sourceRel string) (string, error) {
	pinPath = strings.TrimSpace(pinPath)
	sourceRel = strings.TrimSpace(sourceRel)
	if pinPath == "" || sourceRel == "" {
		return "", fmt.Errorf("hunt regress: pin_path and source_rel required")
	}
	if filepath.IsAbs(sourceRel) || strings.Contains(sourceRel, "..") {
		return "", fmt.Errorf("hunt regress: source_rel rejected")
	}
	absPin, err := filepath.Abs(filepath.Clean(pinPath))
	if err != nil {
		return "", err
	}
	src, err := resolveSourceFile("", absPin, sourceRel)
	if err != nil {
		return "", fmt.Errorf("hunt regress: inventory source not found")
	}
	return src, nil
}

func corpusDigest(files []regressFile) string {
	ordered := append([]regressFile(nil), files...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].sha < ordered[j].sha })
	sum := sha256.New()
	for _, f := range ordered {
		_, _ = sum.Write([]byte(f.sha))
		_, _ = sum.Write(f.bytes)
	}
	return hex.EncodeToString(sum.Sum(nil))
}

func usableKnownBucket(b string) bool {
	b = strings.TrimSpace(b)
	if b == "" || b == "<nil>" || b == "crash|generic" {
		return false
	}
	if strings.HasPrefix(b, "hygiene|") {
		return false
	}
	return true
}

func usableKnownBuckets(in []string) []string {
	var filtered []string
	for _, s := range in {
		if usableKnownBucket(s) {
			filtered = append(filtered, strings.TrimSpace(s))
		}
	}
	return uniqueSorted(filtered)
}

func uniqueSorted(in []string) []string {
	seen := map[string]struct{}{}
	var out []string
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func regressionHygiene(info fuzzupstream.SanitizerInfo) bool {
	if info.Security {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(info.Class)) {
	case "ubsan", "lsan", "msan":
		return true
	default:
		return false
	}
}

func regressionCrashBucket(info fuzzupstream.SanitizerInfo, trap string) string {
	if info.Security {
		if b := fuzzengine.StableCrashBucket("native_crash", trap); usableKnownBucket(b) {
			return b
		}
		return "crash|unkeyed|" + strings.TrimSpace(info.Subtype)
	}
	class := strings.TrimSpace(info.Class)
	sub := strings.TrimSpace(info.Subtype)
	if class == "" {
		class = "signal"
	}
	if sub == "" {
		sub = "needs_triage"
	}
	return "crash|" + class + "|" + sub
}

func keysSorted(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
