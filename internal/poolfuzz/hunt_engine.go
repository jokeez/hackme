package poolfuzz

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hackme/internal/fuzzengine"
	"hackme/internal/fuzzupstream"
	"hackme/internal/hunt"
	"hackme/internal/logsafe"
)

// Hunt engine pay kinds (coordinator-proven only — miner edges_touched ignored).
const (
	HuntEnginePayNone  = "none"  // reject / no settle
	HuntEnginePayFloor = "floor" // CLEAN without proven delta — fractional run_floor (default 10% BPS)
	HuntEnginePayEdges = "edges" // proven new coverage edges
	HuntEnginePayCrash = "crash" // ASAN-verified crash
)

// leaseProvenTrack accumulates coordinator-proven novelty while a Hunt lease is held.
type leaseProvenTrack struct {
	SeedsAccepted int
	ProvenEdges   int
	CrashesOK     int
	Engine        string
	EngineVersion string
}

var (
	leaseProven   sync.Map // key campaignID:itemID → *leaseProvenTrack
	leaseProvenMu sync.Mutex
)

func leaseProvenKey(campaignID string, itemID int64) string {
	return fmt.Sprintf("%s:%d", strings.TrimSpace(campaignID), itemID)
}

func noteLeaseProven(campaignID string, itemID int64, seeds, edges, crashes int, engine, version string) {
	key := leaseProvenKey(campaignID, itemID)
	leaseProvenMu.Lock()
	defer leaseProvenMu.Unlock()
	var tr *leaseProvenTrack
	if v, ok := leaseProven.Load(key); ok {
		tr = v.(*leaseProvenTrack)
	} else {
		tr = &leaseProvenTrack{}
		leaseProven.Store(key, tr)
	}
	tr.SeedsAccepted += seeds
	tr.ProvenEdges += edges
	tr.CrashesOK += crashes
	if engine != "" {
		tr.Engine = engine
	}
	if version != "" {
		tr.EngineVersion = version
	}
}

// noteLeaseProvenPersist updates in-memory track and durable fuzz_work_items columns (M3).
// Writes are bound to the active lease_owner so a stolen/expired lease cannot credit
// predecessor prove into a successor PayRun (release / re-lease zero counters).
func (s *Service) noteLeaseProvenPersist(ctx context.Context, campaignID string, itemID int64, leaseOwner string, seeds, edges, crashes int, engine, version string) {
	leaseOwner = strings.TrimSpace(leaseOwner)
	if s == nil || s.DB == nil || itemID <= 0 || leaseOwner == "" {
		return
	}
	now := time.Now().Unix()
	res, err := s.DB.ExecContext(ctx, `
		UPDATE fuzz_work_items
		   SET hunt_proven_seeds = hunt_proven_seeds + ?,
		       hunt_proven_edges = hunt_proven_edges + ?,
		       hunt_proven_crashes = hunt_proven_crashes + ?,
		       hunt_proven_engine = CASE WHEN ? != '' THEN ? ELSE hunt_proven_engine END,
		       hunt_proven_engine_ver = CASE WHEN ? != '' THEN ? ELSE hunt_proven_engine_ver END
		 WHERE campaign_id = ? AND id = ? AND status = 'leased' AND lease_owner = ? AND lease_until >= ?`,
		seeds, edges, crashes, engine, engine, version, version, campaignID, itemID, leaseOwner, now)
	if err != nil {
		return
	}
	aff, _ := res.RowsAffected()
	if aff == 0 {
		return
	}
	// Re-check ownership before memory note: release/re-lease may have cleared
	// between UPDATE and here; pending claim only zeros DB columns.
	var owner, status string
	var leaseUntil int64
	if s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(lease_owner,''), COALESCE(status,''), COALESCE(lease_until,0) FROM fuzz_work_items
		  WHERE campaign_id=? AND id=?`, campaignID, itemID).Scan(&owner, &status, &leaseUntil) != nil ||
		status != "leased" || owner != leaseOwner || leaseUntil < time.Now().Unix() {
		return
	}
	noteLeaseProven(campaignID, itemID, seeds, edges, crashes, engine, version)
}

func takeLeaseProven(campaignID string, itemID int64) leaseProvenTrack {
	key := leaseProvenKey(campaignID, itemID)
	leaseProvenMu.Lock()
	defer leaseProvenMu.Unlock()
	v, ok := leaseProven.LoadAndDelete(key)
	if !ok {
		return leaseProvenTrack{}
	}
	return *v.(*leaseProvenTrack)
}

// takeLeaseProvenPersist merges durable DB counters with in-memory track and clears
// the in-memory map only. DB columns stay as the audit stamp for the finished shard
// (do not zero — empty hunt_proven_* after CLEAN was a reporting hole).
func (s *Service) takeLeaseProvenPersist(ctx context.Context, campaignID string, itemID int64) leaseProvenTrack {
	mem := takeLeaseProven(campaignID, itemID)
	if s == nil || s.DB == nil || itemID <= 0 {
		return mem
	}
	var edges, seeds, crashes int
	var engine, ver string
	_ = s.DB.QueryRowContext(ctx, `
		SELECT hunt_proven_edges, hunt_proven_seeds, hunt_proven_crashes,
		       COALESCE(hunt_proven_engine,''), COALESCE(hunt_proven_engine_ver,'')
		  FROM fuzz_work_items WHERE campaign_id=? AND id=?`,
		campaignID, itemID).Scan(&edges, &seeds, &crashes, &engine, &ver)
	if edges > mem.ProvenEdges {
		mem.ProvenEdges = edges
	}
	if seeds > mem.SeedsAccepted {
		mem.SeedsAccepted = seeds
	}
	if crashes > mem.CrashesOK {
		mem.CrashesOK = crashes
	}
	if mem.Engine == "" {
		mem.Engine = engine
	}
	if mem.EngineVersion == "" {
		mem.EngineVersion = ver
	}
	return mem
}

// stampHuntProvenOnSubmit writes final lease prove fields after engine submit
// (worker hunt_engine / engine_version + coordinator-proven counters).
// Bound to an unexpired lease_owner so a late predecessor submit cannot write
// after the lease clock expired, even if reclaim has not yet changed status.
func (s *Service) stampHuntProvenOnSubmit(ctx context.Context, campaignID string, itemID int64, leaseOwner string, proven leaseProvenTrack, engine, version string) {
	leaseOwner = strings.TrimSpace(leaseOwner)
	if s == nil || s.DB == nil || itemID <= 0 || leaseOwner == "" {
		return
	}
	eng := strings.TrimSpace(engine)
	if eng == "" {
		eng = proven.Engine
	}
	ver := strings.TrimSpace(version)
	if ver == "" {
		ver = proven.EngineVersion
	}
	now := time.Now().Unix()
	_, _ = s.DB.ExecContext(ctx, `
		UPDATE fuzz_work_items
		   SET hunt_proven_edges=?,
		       hunt_proven_seeds=?,
		       hunt_proven_crashes=CASE
		         WHEN COALESCE(hunt_proven_crashes,0) > ? THEN hunt_proven_crashes
		         ELSE ?
		       END,
		       hunt_proven_engine=?,
		       hunt_proven_engine_ver=?
		 WHERE campaign_id=? AND id=? AND status='leased' AND lease_owner=? AND lease_until >= ?`,
		proven.ProvenEdges, proven.SeedsAccepted, proven.CrashesOK, proven.CrashesOK, eng, ver, campaignID, itemID, leaseOwner, now)
}

func peekLeaseProven(campaignID string, itemID int64) leaseProvenTrack {
	key := leaseProvenKey(campaignID, itemID)
	leaseProvenMu.Lock()
	defer leaseProvenMu.Unlock()
	v, ok := leaseProven.Load(key)
	if !ok {
		return leaseProvenTrack{}
	}
	return *v.(*leaseProvenTrack)
}

func clearLeaseProven(campaignID string, itemID int64) {
	leaseProvenMu.Lock()
	defer leaseProvenMu.Unlock()
	leaseProven.Delete(leaseProvenKey(campaignID, itemID))
}

// DecideHuntEnginePay chooses settle posture from coordinator-proven work only.
// Miner-reported edges_touched must not influence this decision.
func DecideHuntEnginePay(provenEdges, seedsAccepted, crashesOK int, minerEdges int, minerEdgesOK bool) (kind string, fullPay bool) {
	_ = minerEdges
	_ = minerEdgesOK // explicitly untrusted
	if crashesOK > 0 {
		return HuntEnginePayCrash, true
	}
	if provenEdges > 0 {
		return HuntEnginePayEdges, true
	}
	if seedsAccepted > 0 && provenEdges == 0 {
		// Seeds accepted but no new edges after coordinator replay — floor.
		return HuntEnginePayFloor, false
	}
	// CLEAN without corpus delta — pennies / floor (no full shard PayRun).
	return HuntEnginePayFloor, false
}

// huntEdgePayFloorOnly is true when campaign config stamps hunt_edge_pay=floor_only
// (pool-attached / non–afl-cc inventory): edges must not unlock full PayRun.
func huntEdgePayFloorOnly(cfg map[string]any) bool {
	if cfg == nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(jsonString(cfg["hunt_edge_pay"])), "floor_only")
}

// DecideHuntEnginePayForConfig applies DecideHuntEnginePay, then enforces floor_only:
// ASAN crashes still full-pay; coordinator-proven edges alone stay on floor.
func DecideHuntEnginePayForConfig(cfg map[string]any, provenEdges, seedsAccepted, crashesOK int, minerEdges int, minerEdgesOK bool) (kind string, fullPay bool) {
	kind, fullPay = DecideHuntEnginePay(provenEdges, seedsAccepted, crashesOK, minerEdges, minerEdgesOK)
	if !huntEdgePayFloorOnly(cfg) {
		return kind, fullPay
	}
	if kind == HuntEnginePayCrash && fullPay {
		return kind, fullPay
	}
	return HuntEnginePayFloor, false
}

// huntEngineServerWallMS returns milliseconds since the work item was leased
// (updated_at on claim). Fail-closed if the lease row is missing, owned by
// another worker, or already past lease_until.
func (s *Service) huntEngineServerWallMS(ctx context.Context, campaignID string, itemID int64, workerID string, now int64) (int64, error) {
	if s == nil || s.DB == nil {
		return 0, fmt.Errorf("poolfuzz: hunt_engine_wall: no db")
	}
	var updatedAt, leaseUntil int64
	var status, owner string
	err := s.DB.QueryRowContext(ctx,
		`SELECT status, COALESCE(lease_owner,''), COALESCE(lease_until,0), updated_at FROM fuzz_work_items WHERE campaign_id=? AND id=?`,
		campaignID, itemID).Scan(&status, &owner, &leaseUntil, &updatedAt)
	if err != nil {
		return 0, fmt.Errorf("poolfuzz: hunt_engine_wall: lease lookup: %w", err)
	}
	if strings.TrimSpace(status) != "leased" {
		return 0, fmt.Errorf("poolfuzz: hunt_engine_wall: item not leased (status=%s)", status)
	}
	workerID = strings.TrimSpace(workerID)
	if workerID == "" || strings.TrimSpace(owner) != workerID {
		return 0, fmt.Errorf("poolfuzz: hunt_engine_wall: item not leased by worker")
	}
	if now <= 0 {
		now = time.Now().Unix()
	}
	if leaseUntil < now {
		return 0, fmt.Errorf("poolfuzz: work item lease expired")
	}
	if updatedAt <= 0 || now < updatedAt {
		return 0, nil
	}
	return (now - updatedAt) * 1000, nil
}

// checkHuntEngineWallFloor rejects coverage-engine CLEAN submits that never spent
// the lease wall. Wall is measured on the coordinator (serverWallMS = now − lease
// updated_at). Miner DurationMS is ignored for the floor (forgeable).
// Escape: HACKME_HUNT_ENGINE_MIN_WALL_MS=0. Default floor ≈ 75% of engine_lease_sec
// (min 15s) so instant claim→submit cannot settle as CLEAN.
func checkHuntEngineWallFloor(req SubmitRequest, cfg map[string]any, serverWallMS int64) error {
	if !huntEngineSubmitMode(req) {
		return nil
	}
	wallMS := serverWallMS
	if wallMS < 0 {
		wallMS = 0
	}
	if v := strings.TrimSpace(os.Getenv("HACKME_HUNT_ENGINE_MIN_WALL_MS")); v != "" {
		if v == "0" || strings.EqualFold(v, "off") || strings.EqualFold(v, "false") {
			return nil
		}
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			if wallMS < int64(n) {
				return fmt.Errorf("poolfuzz: hunt_engine_wall_too_short server_wall_ms=%d want>=%d", wallMS, n)
			}
			return nil
		}
	}
	leaseSec := hunt.EngineLeaseSecFromConfig(cfg, req.HuntEngine)
	if leaseSec < hunt.MinEngineLeaseSec {
		leaseSec = hunt.MinEngineLeaseSec
	}
	minMS := int64(leaseSec * 1000 * 3 / 4)
	if minMS < int64(hunt.MinEngineLeaseSec*1000) {
		minMS = int64(hunt.MinEngineLeaseSec * 1000)
	}
	if wallMS < minMS {
		return fmt.Errorf("poolfuzz: hunt_engine_wall_too_short server_wall_ms=%d want>=%d (lease_sec=%d)", wallMS, minMS, leaseSec)
	}
	return nil
}

// HuntEngineEnabled is true unless HACKME_HUNT_COVERAGE_ENGINE=0.
func HuntEngineEnabled() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_HUNT_COVERAGE_ENGINE")))
	if v == "" {
		return true
	}
	switch v {
	case "0", "false", "no", "off":
		return false
	default:
		return true
	}
}

// HuntEngineAllowByteFallback is true when coverage engine soft-skip may fall back to byte Hunt.
// Default OFF — coverage-guided SKU must not silently dilute into mutational Hunt (audit M2).
// Set HACKME_HUNT_ENGINE_BYTE_FALLBACK=1 to re-enable legacy fleets without clang.
func HuntEngineAllowByteFallback() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_HUNT_ENGINE_BYTE_FALLBACK")))
	if v == "" {
		return false
	}
	switch v {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// HuntEngineAllowByteFallbackForConfig denies byte fallback on Deep/Heavy even if env enables it,
// unless HACKME_HUNT_ENGINE_BYTE_FALLBACK_DEEP=1 (escape hatch).
func HuntEngineAllowByteFallbackForConfig(cfg map[string]any) bool {
	if !HuntEngineAllowByteFallback() {
		return false
	}
	if hunt.EngineProfileFromConfig(cfg) == hunt.EngineProfileDeep {
		v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_HUNT_ENGINE_BYTE_FALLBACK_DEEP")))
		return v == "1" || v == "true" || v == "yes" || v == "on"
	}
	return true
}

// WorkerHuntEngines parses claim capability list (comma-separated).
func WorkerHuntEngines(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	seen := map[string]bool{}
	for _, p := range parts {
		e := hunt.ParseHuntEngine(p)
		if seen[e] {
			continue
		}
		seen[e] = true
		out = append(out, e)
	}
	return out
}

// WorkerSupportsHuntEngine reports whether advertised engines include want.
func WorkerSupportsHuntEngine(advertised []string, want string) bool {
	want = hunt.ParseHuntEngine(want)
	if len(advertised) == 0 {
		// Legacy workers: libfuzzer_oneshot harness implies byte + oneshot ASAN,
		// not necessarily coverage LF shard. Only byte is assumed.
		return want == hunt.EngineByte
	}
	for _, e := range advertised {
		if hunt.ParseHuntEngine(e) == want {
			return true
		}
	}
	return false
}

// resolveCoverageHarness builds (or loads) the showmap binary. Tests replace it:
// the default compiles afl-cc and must not run on crash-only corpus-delta uploads.
// A cached afl-cc binary is a stat inside BuildTargetAFL — no git fetch, no compiler.
var resolveCoverageHarness = hunt.ResolveCoverageHarness

// showmapCoverageBitmap is coordinator afl-showmap. Tests replace it.
var showmapCoverageBitmap = hunt.ShowmapCoverageBitmap

// proveBudget caps coordinator showmap/replay work on one corpus_delta.
// Seeds past the budget stay stored. Pay rules are unchanged for edges that
// were actually proven. Override: HACKME_HUNT_ENGINE_PROVE_BUDGET_MS (1s–30s).
var proveBudget = func() time.Duration {
	ms := envIntClamped("HACKME_HUNT_ENGINE_PROVE_BUDGET_MS", 12000, 1000, 30000)
	return time.Duration(ms) * time.Millisecond
}

// ProveHuntCorpusSeedEdges ASAN-oneshots each seed under the campaign Hunt harness
// (content_sha256-bound), then records coverage only from coordinator-derived afl-showmap
// bitmaps. Structural/fingerprint buckets alone never unlock pay (audit H1).
// Miner edges_touched is never consulted.
// Cap: HACKME_HUNT_ENGINE_PROVE_MAX (default 32) — extra seeds still store, may not all pay edges (L1).
var coverageHarnessMissOnce sync.Map // campaignID → struct{}

// logCoverageHarnessMiss reports an unusable coverage harness once per campaign per
// process. Rate-limited on purpose: this runs on the claim-upload path, which a busy
// fleet hits several times a second.
func logCoverageHarnessMiss(campaignID, targetID, covHarness string, err error) {
	if _, dup := coverageHarnessMissOnce.LoadOrStore(campaignID, struct{}{}); dup {
		return
	}
	// campaignID, targetID and covHarness come off the claim-upload path, so a crafted
	// value could forge or inject log lines. logsafe.ID strips CR/LF and control bytes;
	// it is the barrier CodeQL recognises (go/log-injection).
	reason := "no instrumented harness"
	if err != nil {
		reason = logsafe.Err(err)
	} else if covHarness != "" {
		reason = "harness " + logsafe.ID(covHarness) + " is not afl-instrumented"
	}
	log.Printf("poolfuzz: hunt coverage prove DISABLED campaign=%s target=%s: %s "+
		"(every shard will settle at the floor rate until this builds)",
		logsafe.ID(campaignID), logsafe.ID(targetID), reason)
}

func (s *Service) ProveHuntCorpusSeedEdges(ctx context.Context, campaignID string, cfg map[string]any, seeds []fuzzengine.PoolCorpusSeed, now int64) (provenEdges int, err error) {
	if s == nil || !IsHuntCampaign(cfg) {
		return 0, nil
	}
	if hunt.IsMSANHunt(cfg) {
		// MSAN is not an ASAN coverage-prove path. Showmap stays the coverage deliverable.
		return 0, nil
	}
	maxProve := envIntClamped("HACKME_HUNT_ENGINE_PROVE_MAX", 32, 1, 64)
	provable := 0
	for _, seed := range seeds {
		if len(seed.InputBytes) == 0 {
			continue
		}
		provable++
		if provable >= maxProve {
			break
		}
	}
	// Crash-only deltas have nothing to showmap. Resolving the harness here
	// compiles a catalog afl-cc binary (jsmn and friends) and stalls the upload.
	if provable == 0 {
		return 0, nil
	}
	targetID := strings.TrimSpace(jsonString(cfg["upstream_target_id"]))
	hash := strings.TrimSpace(jsonString(cfg["harness_hash"]))
	covHarness, instrumented, covErr := resolveCoverageHarness(ctx, hunt.RepoRoot(), targetID, hunt.CoverageHarnessOpts{
		HarnessHash:          hash,
		HarnessFetchURL:      huntHarnessFetchURL(cfg),
		HarnessContentSHA256: huntHarnessContentSHA256(ctx, s, hash, cfg),
		ArtifactDB:           s.DB,
		CoverageHarnessHash:  strings.TrimSpace(jsonString(cfg["coverage_harness_hash"])),
		PinPath:              strings.TrimSpace(jsonString(cfg["hunt_pin_path"])),
		SourceRel:            strings.TrimSpace(jsonString(cfg["hunt_source_rel"])),
		TemplateAccept:       true,
	})
	// Say it out loud, once per campaign. A campaign that cannot resolve an
	// instrumented harness proves no edges, so every shard settles at the floor
	// instead of the edge rate — the customer pays for coverage work that is never
	// measured and the miner is paid a tenth of the package price. That failure was
	// invisible for a month (2026-11-08 → 2026-12-06) because this error was dropped
	// on the floor and the only symptom was a column of zeroes in hunt_proven_edges.
	if !instrumented || covHarness == "" {
		logCoverageHarnessMiss(campaignID, targetID, covHarness, covErr)
	}

	// One upload must not run maxProve showmaps (8s each) on the HTTP handler.
	// There is no background queue: past the budget we stop and keep the seeds.
	deadline := time.Now().Add(proveBudget())
	n := 0
	for _, seed := range seeds {
		if n >= maxProve || !time.Now().Before(deadline) {
			break
		}
		b := seed.InputBytes
		if len(b) == 0 {
			continue
		}
		n++
		executed, crashed, trap, xerr := huntEngineSeedExec(ctx, s, campaignID, cfg, b)
		if xerr != nil {
			// Infra / slot pressure: fail closed for this seed (no novelty pay).
			continue
		}
		if !executed {
			continue
		}
		// Crash novelty is paid via CrashesOK / ASAN finding path — still record
		// coverage for CLEAN executions only so crash uploads cannot double-dip edges.
		// Informational UBSan/LSan still ran the input. Standard pool walls keep
		// UBSAN halt_on_error=0, so a ubiquitous upstream runtime error must not
		// skip showmap and floor-pay every shard.
		if crashed && !huntProveInformationalTrap(trap) {
			continue
		}
		u := seed.Input
		if u == 0 {
			u = fuzzengine.PackInputBytesToU64(b)
		}
		// H1: require real showmap bitmap from instrumented (or best-effort) harness.
		var edgeBitmap []byte
		if covHarness != "" {
			edgeBitmap, _ = showmapCoverageBitmap(ctx, covHarness, b)
		}
		if !fuzzengine.BitmapHasCoverageSignal(edgeBitmap) {
			// No structural fallback for pay — CLEAN without map → floor.
			_ = instrumented
			continue
		}
		// Keep the coarse edge/path buckets for scheduling and reports.
		// Pay novelty is the unique coordinator bitmap, not the 257-slot fingerprint.
		if _, _, cerr := s.recordCoverage(ctx, campaignID, cfg, u, b, edgeBitmap, now); cerr != nil {
			return provenEdges, cerr
		}
		novel, err := s.recordProvenShowmap(ctx, campaignID, edgeBitmap, now)
		if err != nil {
			return provenEdges, err
		}
		if novel {
			provenEdges++
		}
	}
	return provenEdges, nil
}

// recordProvenShowmap stores one coordinator showmap under kind proven_edge.
// The bucket is a hash of the bitmap, not the 257-value fingerprint space.
// novel is true only when this campaign has not stored that bitmap hash yet.
func (s *Service) recordProvenShowmap(ctx context.Context, campaignID string, edgeBitmap []byte, now int64) (bool, error) {
	if s == nil || s.DB == nil || !fuzzengine.BitmapHasCoverageSignal(edgeBitmap) {
		return false, nil
	}
	sum := sha256.Sum256(edgeBitmap)
	bucket := int(binary.BigEndian.Uint32(sum[:4]) & 0x7fffffff)
	return s.coverageBucketNew(ctx, campaignID, "proven_edge", bucket, now)
}

// huntProveInformationalTrap is true when replay halted on UBSan/LSan hygiene.
// Those executions still have a showmap; security crashes stay off the edge path.
func huntProveInformationalTrap(trap string) bool {
	info, ok := fuzzupstream.ParseHuntTrap(trap)
	if !ok || info.Security {
		return false
	}
	class := strings.ToLower(strings.TrimSpace(info.Class))
	return class == "ubsan" || class == "lsan"
}

// huntEngineSeedExec runs one seed through the Hunt ASAN harness (ExecPer=1).
// Overridable in tests. Fail closed when HACKME_POOL_HUNT_REPLAY=0.
var huntEngineSeedExec = defaultHuntEngineSeedExec

func defaultHuntEngineSeedExec(ctx context.Context, s *Service, campaignID string, cfg map[string]any, input []byte) (executed, crashed bool, trap string, err error) {
	_ = campaignID
	if !huntReplayEnabled() {
		return false, false, "", fmt.Errorf("poolfuzz: hunt replay required for engine seed prove")
	}
	targetID := strings.TrimSpace(jsonString(cfg["upstream_target_id"]))
	if targetID == "" {
		return false, false, "", fmt.Errorf("poolfuzz: hunt missing upstream_target_id")
	}
	release, err := acquireHuntReplaySlot(ctx)
	if err != nil {
		return false, false, "", err
	}
	defer release()
	maxB := hunt.HuntMaxInputBytes(cfg)
	if len(input) > maxB {
		return false, false, "", fmt.Errorf("poolfuzz: hunt seed exceeds native max_input_bytes")
	}
	rep, err := hunt.ReplayShard(ctx, hunt.ReplayShardOpts{
		RepoRoot:             hunt.RepoRoot(),
		Spec:                 hunt.HarnessSpecFromConfig(cfg),
		TargetID:             targetID,
		HarnessHash:          strings.TrimSpace(jsonString(cfg["harness_hash"])),
		HarnessFetchURL:      huntHarnessFetchURL(cfg),
		HarnessContentSHA256: huntHarnessContentSHA256(ctx, s, strings.TrimSpace(jsonString(cfg["harness_hash"])), cfg),
		ArtifactDB:           s.DB,
		Input:                input,
		MaxInput:             maxB,
		ExecPer:              1,
		Config:               cfg,
		CoverageProve:        true,
	})
	if err != nil {
		return false, false, "", err
	}
	return true, rep.Crash, rep.Trap, nil
}

// huntEnginePayStats exposed for pool stats / soak.
var (
	huntEnginePayFloorN atomic.Uint64
	huntEnginePayFullN  atomic.Uint64
)

func noteHuntEnginePay(kind string, full bool) {
	if full {
		huntEnginePayFullN.Add(1)
	} else if kind == HuntEnginePayFloor {
		huntEnginePayFloorN.Add(1)
	}
}

// huntEngineFloorPayRunEnabled reports whether CLEAN coverage-engine shards (floor pay)
// enqueue PayRun. Default ON: submit already passed hunt_engine_wall_too_short.
// Opt out: HACKME_HUNT_ENGINE_FLOOR_PAY_RUN=0 (lab / soak without run-pool debit).
func huntEngineFloorPayRunEnabled() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_HUNT_ENGINE_FLOOR_PAY_RUN")))
	switch v {
	case "0", "false", "no", "off":
		return false
	case "1", "true", "yes", "on":
		return true
	default:
		return true
	}
}

// HuntEnginePayStats returns counters for ops.
func HuntEnginePayStats() map[string]any {
	return map[string]any{
		"coverage_engine_enabled": HuntEngineEnabled(),
		"byte_fallback":           HuntEngineAllowByteFallback(),
		"pay_floor_n":             huntEnginePayFloorN.Load(),
		"pay_full_n":              huntEnginePayFullN.Load(),
	}
}
