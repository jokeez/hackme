package workerfuzzloop

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"hackme/internal/fuzzengine"
	"hackme/internal/hunt"
	"hackme/internal/netutil"
	"hackme/internal/poolfuzz"
)

// DetectHuntEngines returns locally available Hunt engines for claim advertising.
// Byte is included only when RunnerAvailable(byte) passes (Linux + working bwrap).
// Adds libfuzzer when clang is present; aflpp when afl-fuzz is bundled.
func DetectHuntEngines() []string {
	out := make([]string, 0, 3)
	if ok, _ := hunt.RunnerAvailable(hunt.EngineByte); ok {
		out = append(out, hunt.EngineByte)
	}
	if ok, _ := hunt.RunnerAvailable(hunt.EngineLibFuzzer); ok {
		out = append(out, hunt.EngineLibFuzzer)
	}
	if ok, _ := hunt.RunnerAvailable(hunt.EngineAFLPP); ok {
		out = append(out, hunt.EngineAFLPP)
	}
	return out
}

// HuntEnginesClaimCSV is the claim capability string.
func HuntEnginesClaimCSV() string {
	return strings.Join(DetectHuntEngines(), ",")
}

// HuntEngineResult is one coverage-guided Hunt shard outcome for submit.
type HuntEngineResult struct {
	CheckResult   int32
	DurationMS    int
	Trap          string
	ExecDone      int
	Engine        string
	EngineVersion string
	CorpusDeltas  int
	Crashes       int
	SeedsIn       int
	CorpusBefore  int
	CorpusAfter   int
	// Execs is stat::number_of_executed_units for this wall (fork parent
	// sum when -fork>1). Zero is a real result and does not change pay.
	Execs      int
	Subprocess bool
	SoftSkip   bool
	SkipReason string
}

// RunHuntEngineShard runs libFuzzer/AFL++ for the claim lease window, uploads corpus_delta,
// and returns a CLEAN (or crash-trap) submit posture. SoftSkip=true → release lease (no submit).
func RunHuntEngineShard(ctx context.Context, run ResearchSlotRun, cr ClaimResp) HuntEngineResult {
	defer hunt.WithForcedHuntCage()()
	engine := hunt.ParseHuntEngine(cr.HuntEngine)
	out := HuntEngineResult{Engine: engine, ExecDone: 1}
	if !hunt.IsCoverageEngine(engine) {
		out.SoftSkip = true
		out.SkipReason = "not_coverage_engine"
		return out
	}
	wall := cr.EngineLeaseSec
	if wall <= 0 {
		wall = hunt.EngineLeaseSecFromConfig(nil, engine)
	}
	start := time.Now()
	seedFiles := collectCoverageEngineSeeds(cr)
	out.SeedsIn = len(seedFiles)
	// Inventory packs are the bug oracle. Fuzzing {} boot starters and submitting
	// CLEAN hides a missed seed_byte_corpus (rc20 wrap-seed corpus=0).
	// Check before the engine binary: a missing runner must not hide an empty pack.
	if strings.EqualFold(strings.TrimSpace(cr.HuntSource), "inventory") && len(seedFiles) == 0 {
		out.SoftSkip = true
		out.SkipReason = "inventory_seeds_missing"
		return out
	}
	if ok, reason := hunt.RunnerAvailable(engine); !ok {
		out.SoftSkip = true
		out.SkipReason = reason
		return out
	}
	repoRoot := strings.TrimSpace(run.RepoRoot)
	if repoRoot == "" {
		repoRoot = hunt.RepoRoot()
	}
	targetID := strings.TrimSpace(cr.UpstreamTargetID)
	corpusDir := hunt.PersistentLibFuzzerCorpusDir(repoRoot, targetID)
	beforeHashes, _ := snapshotCorpusHashes(corpusDir)
	// Snapshot crash-dir content hashes before the wall (RunEngineShard clears the
	// dir). If clear fails, collectEngineDelta still drops those bytes as stale.
	if crashBefore, err := snapshotHuntCrashHashes(corpusDir); err == nil {
		if beforeHashes == nil {
			beforeHashes = crashBefore
		} else {
			for k, v := range crashBefore {
				beforeHashes[".hunt-crash:"+k] = v
			}
		}
	}
	dictBytes := coverageEngineDict(cr)
	var pull func(context.Context) ([][]byte, error)
	var publish func(context.Context, [][]byte) error
	var have atomic.Value
	if strings.EqualFold(strings.TrimSpace(cr.HuntSource), "catalog") && strings.TrimSpace(run.CoordURL) != "" {
		pull = func(pctx context.Context) ([][]byte, error) {
			prev, _ := have.Load().(string)
			gen, seeds, err := fetchCatalogLeaseSeeds(pctx, run, cr, prev)
			if err != nil {
				return nil, err
			}
			if gen != "" {
				have.Store(gen)
			}
			return seeds, nil
		}
		// Inventory and customer harnesses never get here. AFL has no shared
		// libFuzzer cache. The session itself waits until the wall is long
		// enough for a reload, and a failed post does not end the shard.
		if engine == hunt.EngineLibFuzzer {
			publish = func(pctx context.Context, units [][]byte) error {
				if err := postCatalogLeaseSeeds(pctx, run, cr, units); err != nil {
					fmt.Fprintf(os.Stderr, "hunt_engine: catalog_publish: %v\n", err)
					return err
				}
				return nil
			}
		}
	}
	res := hunt.RunEngineShard(ctx, hunt.EngineShardOpts{
		RepoRoot:             repoRoot,
		TargetID:             targetID,
		Engine:               engine,
		WallSec:              wall,
		SeedFiles:            seedFiles,
		DictBytes:            dictBytes,
		HarnessHash:          strings.TrimSpace(cr.HarnessHash),
		HarnessFetchURL:      huntFetchURL(cr),
		HarnessContentSHA256: strings.TrimSpace(cr.HarnessContentSHA256),
		PinPath:              strings.TrimSpace(cr.HuntPinPath),
		SourceRel:            strings.TrimSpace(cr.HuntSourceRel),
		RngSeed:              cr.InputN,
		PullSeeds:            pull,
		PublishSeeds:         publish,
	})
	out.EngineVersion = res.EngineVersion
	out.CorpusBefore = res.CorpusBefore
	out.CorpusAfter = res.CorpusAfter
	out.Execs = res.Execs
	out.Subprocess = res.Subprocess
	out.DurationMS = int(time.Since(start).Milliseconds())
	if !res.Ran && len(res.CrashFiles) == 0 {
		out.SoftSkip = true
		out.SkipReason = res.SkippedReason
		if res.Err != "" {
			out.SkipReason = res.SkippedReason + ":" + res.Err
		}
		return out
	}
	// Defense-in-depth: never submit CLEAN when wall clock ≪ lease (stale binaries /
	// race where Ran=true after a sub-second LF exit). Matches engine_runner floor.
	minMS := wall * 1000 * 3 / 4
	// Same floor as coordinator hunt_engine_wall (full MinEngineLeaseSec, not 75% of it).
	if floor := hunt.MinEngineLeaseSec * 1000; minMS < floor {
		minMS = floor
	}
	if out.DurationMS < minMS && len(res.CrashFiles) == 0 {
		out.SoftSkip = true
		out.SkipReason = fmt.Sprintf("lf_wall_short:elapsed_ms=%d want>=%d", out.DurationMS, minMS)
		return out
	}

	// Upload only files new since this lease window (not the whole persistent corpus).
	// 48 (was 32): short pool walls discover more units than one worker can upload
	// at the old cap, so the next miner's seed corpus stays shallow.
	// 96 matches the claim seed-file cap. 64 dropped units a forked wall
	// actually grew, so the next miner restarted shallow.
	deltas, crashes := collectEngineDelta(res, beforeHashes, 96)
	out.CorpusDeltas = len(deltas)
	out.Crashes = len(crashes)
	if len(deltas) > 0 || len(crashes) > 0 {
		ns := poolfuzz.ResearchNamespaceForTarget(cr.UpstreamTargetID)
		cl := run.HTTPClient
		if cl == nil {
			cl = netutil.HTTPClientPoolOriginDial(HTTPTimeoutFromEnv())
		}
		_, findings, crashesRejected, upErr := uploadResearchCorpusDelta(ctx, cl, run.CoordURL, run.Token, run.WorkerID, run.MinerAddr,
			cr.CampaignID, cr.ItemID, ns, deltas, crashes, out.Engine, out.EngineVersion, run.Priv, run.PubHex)
		if upErr != nil {
			fmt.Fprintf(os.Stderr, "hunt_engine: corpus_delta: campaign=%s item=%d %v\n", cr.CampaignID, cr.ItemID, upErr)
			// Any corpus_delta failure after wall spent: SoftSkip — otherwise CLEAN
			// submit pays run_floor without corpus/crash evidence (and findings stall).
			errText := strings.ToLower(upErr.Error())
			out.SoftSkip = true
			out.SkipReason = "corpus_delta_upload_failed"
			if strings.Contains(errText, "requires active lease") ||
				strings.Contains(errText, "lease_not_held") ||
				strings.Contains(errText, "not leased") {
				out.SkipReason = "lease_lost_during_engine"
			}
			return out
		}
		// Mark crashes this delta sent only when none were rejected. The next
		// wipe deletes marked files. A rejected crash stays for another try.
		if len(crashes) > 0 && crashesRejected == 0 {
			if nerr := hunt.NoteUploadedCrashBytes(corpusDir, crashes); nerr != nil {
				fmt.Fprintf(os.Stderr, "hunt_engine: note uploaded crashes: %v\n", nerr)
			}
		}
		if findings > 0 {
			out.CheckResult = 1
			out.Trap = "hunt_crash:engine_corpus_delta"
		}
	}
	return out
}

// trivialCorpusUnit is a boot starter. Uploading it burns a delta slot the
// next miner would rather spend on a unit this lease actually discovered.
func trivialCorpusUnit(b []byte) bool {
	switch string(b) {
	case "{}", "[]", "null":
		return true
	}
	return len(b) == 1 && (b[0] == 0x00 || b[0] == 0x80)
}

// crashSnapshotKnown reports whether this content hash was already a crash
// artifact before the lease. A seed with the same bytes is not a crash
// snapshot: the first time those bytes crash they still have to upload.
func crashSnapshotKnown(before map[string]string, hexSum string) bool {
	if before == nil || hexSum == "" {
		return false
	}
	_, ok := before[".hunt-crash:"+hexSum]
	return ok
}

func corpusReadRoot(roots []string, path string) string {
	for _, r := range roots {
		if r != "" && hunt.CorpusPathConfined(r, path) {
			return r
		}
	}
	return ""
}

func collectEngineDelta(res hunt.EngineShardResult, before map[string]string, maxFiles int) (seeds []fuzzengine.PoolCorpusSeed, crashes [][]byte) {
	if maxFiles < 1 {
		maxFiles = 32
	}
	if before == nil {
		before = map[string]string{}
	}
	dir := res.CorpusDir
	if dir == "" {
		return nil, nil
	}
	roots := res.CorpusCollectRoots
	if len(roots) == 0 {
		roots = []string{dir}
	}
	if !hunt.CorpusPathConfined(dir, dir) {
		return nil, nil
	}
	type fileHit struct {
		name string
		mod  time.Time
		b    []byte
	}
	var hits []fileHit
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil
	}
	seenBatch := map[string]struct{}{}
	for _, e := range ents {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		p := filepath.Join(dir, e.Name())
		// Hunt corpus: never follow symlinks planted in the RW persist bind.
		b, err := hunt.ReadRegularCorpusFileUnder(dir, p, 65536)
		if err != nil || len(b) == 0 {
			continue
		}
		sum := sha256.Sum256(b)
		hexSum := hex.EncodeToString(sum[:])
		// Two names, one input: a 32-byte prefix used to collapse a new unit
		// into an older one. Identity is the full hash, including this batch.
		if _, ok := seenBatch[hexSum]; ok {
			continue
		}
		if old, ok := before[e.Name()]; ok && old == hexSum {
			continue // unchanged from pre-lease snapshot
		}
		// Also skip if same content existed under another name before the lease.
		dup := false
		for _, h := range before {
			if h == hexSum {
				dup = true
				break
			}
		}
		if dup || trivialCorpusUnit(b) {
			continue
		}
		seenBatch[hexSum] = struct{}{}
		info, _ := e.Info()
		mod := time.Time{}
		if info != nil {
			mod = info.ModTime()
		}
		hits = append(hits, fileHit{name: e.Name(), mod: mod, b: append([]byte(nil), b...)})
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].mod.After(hits[j].mod) })
	if len(hits) > maxFiles {
		hits = hits[:maxFiles]
	}
	for _, h := range hits {
		seeds = append(seeds, fuzzengine.PoolCorpusSeed{
			Input:      fuzzengine.PackInputBytesToU64(h.b),
			InputBytes: h.b,
			Energy:     2, // neutral — coordinator ignores miner energy for Hunt pay (L2)
		})
	}
	seenCrash := map[string]struct{}{}
	for _, p := range res.CrashFiles {
		if len(crashes) >= 8 {
			break
		}
		root := corpusReadRoot(roots, p)
		if root == "" {
			continue
		}
		b, err := hunt.ReadRegularCorpusFileUnder(root, p, 65536)
		if err != nil || len(b) == 0 {
			continue
		}
		sum := sha256.Sum256(b)
		hexSum := hex.EncodeToString(sum[:])
		// Duplicate in this batch, or a crash artifact that already existed
		// before the lease. A pre-lease seed with the same bytes is not a
		// crash snapshot — those bytes still upload once as a crash.
		if _, ok := seenCrash[hexSum]; ok || crashSnapshotKnown(before, hexSum) {
			continue
		}
		seenCrash[hexSum] = struct{}{}
		crashes = append(crashes, b)
	}
	return seeds, crashes
}

// coverageEngineDict prefers the claim's published dict, then a target profile dict.
// Catalog campaigns often have mutator_dict for the byte path and no libfuzzer_dict,
// which left -dict= off and every worker on the generic libFuzzer schedule.
func coverageEngineDict(cr ClaimResp) []byte {
	if h := strings.TrimSpace(cr.LibFuzzerDictHex); h != "" {
		if b, err := decodeHex(h); err == nil && len(b) > 0 {
			return b
		}
	}
	if text := hunt.LibFuzzerDictTextForTarget(cr.UpstreamTargetID); text != "" {
		return []byte(text)
	}
	return nil
}

// fetchCatalogLeaseSeeds asks the coordinator for catalog units that landed
// after this shard started. A matching generation returns no bytes. Inventory
// claims never call this.
func fetchCatalogLeaseSeeds(ctx context.Context, run ResearchSlotRun, cr ClaimResp, haveGen string) (string, [][]byte, error) {
	base := strings.TrimRight(strings.TrimSpace(run.CoordURL), "/")
	if base == "" {
		return "", nil, nil
	}
	seedBody := map[string]any{
		"worker_id":   run.WorkerID,
		"campaign_id": cr.CampaignID,
		"item_id":     cr.ItemID,
		"have_gen":    haveGen,
		"input_n":     cr.InputN,
	}
	attachCorpusPoP(seedBody, "catalog_seeds", run.WorkerID, cr.CampaignID, cr.ItemID, poolfuzz.CatalogSeedsSignBody{
		HaveGen: haveGen, InputN: cr.InputN,
	}, run.Priv, run.PubHex, run.MinerAddr)
	body, err := json.Marshal(seedBody)
	if err != nil {
		return "", nil, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, base+"/api/fuzz/work/catalog_seeds", bytes.NewReader(body))
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if run.Token != "" {
		req.Header.Set("X-Hackme-Admin-Token", run.Token)
	}
	cl := run.HTTPClient
	if cl == nil {
		cl = netutil.HTTPClientPoolOriginDial(15 * time.Second)
	}
	res, err := cl.Do(req)
	if err != nil {
		return "", nil, err
	}
	defer res.Body.Close()
	raw, err := readCatalogSeedBody(res.Body)
	if err != nil {
		return "", nil, err
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return "", nil, fmt.Errorf("catalog_seeds HTTP %d", res.StatusCode)
	}
	var wrap struct {
		OK         bool     `json:"ok"`
		Unchanged  bool     `json:"unchanged"`
		Generation string   `json:"generation"`
		Seeds      []string `json:"seeds"`
	}
	if err := json.Unmarshal(raw, &wrap); err != nil {
		return "", nil, err
	}
	if !wrap.OK || wrap.Unchanged {
		return wrap.Generation, nil, nil
	}
	out := make([][]byte, 0, len(wrap.Seeds))
	for _, s := range wrap.Seeds {
		b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
		if err != nil || len(b) == 0 {
			continue
		}
		out = append(out, b)
		if len(out) >= 96 {
			break
		}
	}
	return wrap.Generation, out, nil
}

// catalogSeedResponseMaxBytes fits one claim window: 96 seeds of 64KiB,
// base64-encoded, plus the JSON wrapper. 96 * 64KiB * 4/3 is 8MiB of payload;
// the extra room is the wrapper. A larger body is an error, not a short read,
// so have_gen is left alone and the next tick does not pretend the window parsed.
const catalogSeedResponseMaxBytes = 12 << 20

func readCatalogSeedBody(r io.Reader) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r, catalogSeedResponseMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > catalogSeedResponseMaxBytes {
		return nil, fmt.Errorf("catalog_seeds response exceeds %d bytes", catalogSeedResponseMaxBytes)
	}
	return raw, nil
}

// catalogPublishHTTPError keeps the coordinator's reason. A bare status code
// hid "requires active lease", so the publish loop retried a dead lease every tick.
func catalogPublishHTTPError(status int, body []byte) error {
	var wrap struct {
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal(body, &wrap)
	reason := strings.TrimSpace(wrap.Reason)
	if reason == "" {
		return fmt.Errorf("catalog_publish HTTP %d", status)
	}
	return fmt.Errorf("catalog_publish HTTP %d: %s", status, reason)
}

// postCatalogLeaseSeeds shares units grown since the previous tick. The body
// stays inside the claim wire cap. Crashes and boot starters are not sent.
func postCatalogLeaseSeeds(ctx context.Context, run ResearchSlotRun, cr ClaimResp, seeds [][]byte) error {
	base := strings.TrimRight(strings.TrimSpace(run.CoordURL), "/")
	if base == "" || len(seeds) == 0 {
		return nil
	}
	payload := make([]map[string]string, 0, len(seeds))
	total := 0
	for _, b := range seeds {
		if len(b) == 0 || len(b) > 65536 || trivialCorpusUnit(b) {
			continue
		}
		if len(payload) >= hunt.LibFuzzerPublishTickItems {
			break
		}
		if total+len(b) > hunt.LibFuzzerPublishTickBytes && len(payload) > 0 {
			break
		}
		payload = append(payload, map[string]string{
			"input_bytes": base64.StdEncoding.EncodeToString(b),
		})
		total += len(b)
	}
	if len(payload) == 0 {
		return nil
	}
	pubSeeds := make([]poolfuzz.CatalogPublishSeedSign, 0, len(payload))
	for _, s := range payload {
		pubSeeds = append(pubSeeds, poolfuzz.CatalogPublishSeedSign{InputBytes: s["input_bytes"]})
	}
	pubBody := map[string]any{
		"worker_id":   run.WorkerID,
		"campaign_id": cr.CampaignID,
		"item_id":     cr.ItemID,
		"seeds":       payload,
	}
	attachCorpusPoP(pubBody, "catalog_publish", run.WorkerID, cr.CampaignID, cr.ItemID, poolfuzz.CatalogPublishSignBody{
		Seeds: pubSeeds,
	}, run.Priv, run.PubHex, run.MinerAddr)
	body, err := json.Marshal(pubBody)
	if err != nil {
		return err
	}
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, base+"/api/fuzz/work/catalog_publish", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if run.Token != "" {
		req.Header.Set("X-Hackme-Admin-Token", run.Token)
	}
	cl := run.HTTPClient
	if cl == nil {
		cl = netutil.HTTPClientPoolOriginDial(15 * time.Second)
	}
	res, err := cl.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return catalogPublishHTTPError(res.StatusCode, raw)
	}
	var wrap struct {
		OK        bool `json:"ok"`
		Received  int  `json:"received"`
		Written   int  `json:"written"`
		Duplicate int  `json:"duplicate"`
		Skipped   int  `json:"skipped"`
		Capped    int  `json:"capped"`
	}
	if err := json.Unmarshal(raw, &wrap); err != nil {
		return err
	}
	if !wrap.OK {
		return fmt.Errorf("catalog_publish rejected")
	}
	log.Printf("catalog publish tick campaign=%s received=%d written=%d duplicate=%d skipped=%d capped=%d",
		cr.CampaignID, wrap.Received, wrap.Written, wrap.Duplicate, wrap.Skipped, wrap.Capped)
	return nil
}

// collectCoverageEngineSeeds merges claim inputs for LF/AFL leases.
// seed_byte_corpus (pack / imported LF seeds) is reserved first. A fat guided
// snapshot used to fill the 64-file cap and the wrap seed never reached the
// engine, so libFuzzer reported corpus=0 and fuzzed only "{}" boot starters.
func collectCoverageEngineSeeds(cr ClaimResp) [][]byte {
	const maxSeed = 65536
	const maxFiles = 96
	seen := map[string]struct{}{}
	out := make([][]byte, 0, 16)
	add := func(b []byte) bool {
		if len(b) == 0 || len(b) > maxSeed || len(out) >= maxFiles {
			return false
		}
		sum := sha256.Sum256(b)
		key := hex.EncodeToString(sum[:])
		if _, ok := seen[key]; ok {
			return true
		}
		seen[key] = struct{}{}
		out = append(out, append([]byte(nil), b...))
		return true
	}
	if len(cr.SeedByteCorpus) > 0 {
		for _, b := range fuzzengine.ParseByteCorpus(map[string]any{"seed_byte_corpus": cr.SeedByteCorpus}) {
			if !add(b) {
				break
			}
		}
	}
	if h := strings.TrimSpace(cr.InputBytesHex); h != "" {
		if b, err := decodeHex(h); err == nil {
			add(b)
		}
	}
	// Havoc flags are byte-path metadata unless we plant the mutants in the LF corpus.
	appendHavocSeedBurst(out, add, cr)
	for _, m := range cr.CorpusSeeds {
		if b, ok := corpusSeedBytes(m); ok {
			if !add(b) {
				break
			}
		}
	}
	return out
}

// appendHavocSeedBurst adds a few deterministic mutants of the pack head so
// libFuzzer executes havoc_deep_v28/v210 bytes. The original seeds stay first.
func appendHavocSeedBurst(out [][]byte, add func([]byte) bool, cr ClaimResp) {
	if !cr.HavocDeepV28 && !cr.HavocDeepV210 {
		return
	}
	if len(out) == 0 {
		return
	}
	cfg := map[string]any{}
	if cr.HavocDeepV28 {
		cfg["havoc_deep_v28"] = true
	}
	if cr.HavocDeepV210 {
		cfg["havoc_deep_v210"] = true
	}
	if cr.PowerMutCap > 0 {
		cfg["power_mut_cap"] = cr.PowerMutCap
	}
	n := len(out)
	if n > 4 {
		n = 4
	}
	bases := make([][]byte, n)
	copy(bases, out[:n])
	// v210 may grow toward LF -max_len (65536). A 4096 cap never planted the
	// length class the fuzzer is allowed to execute.
	maxLen := 16384
	if cr.HavocDeepV210 {
		maxLen = 65536
	}
	for i, b := range bases {
		mut := fuzzengine.MutateBytesForHunt(b, fuzzengine.StageHavocBase, uint64(i+1)*0x9E3779B97F4A7C15, maxLen, cfg, bases)
		if !add(mut) {
			return
		}
	}
}

func corpusSeedBytes(m map[string]any) ([]byte, bool) {
	if m == nil {
		return nil, false
	}
	if h, ok := m["input_bytes_hex"].(string); ok {
		b, err := decodeHex(h)
		if err == nil && len(b) > 0 {
			return b, true
		}
	}
	switch raw := m["input_bytes"].(type) {
	case []byte:
		if len(raw) > 0 {
			return append([]byte(nil), raw...), true
		}
	case string:
		// Raw corpus bytes. Hex belongs in input_bytes_hex — "HWIR" is valid hex
		// and must not be decoded here.
		if raw != "" {
			return []byte(raw), true
		}
	}
	return nil, false
}

func decodeHex(h string) ([]byte, error) {
	h = strings.TrimSpace(h)
	if h == "" {
		return nil, fmt.Errorf("empty")
	}
	return hex.DecodeString(h)
}
