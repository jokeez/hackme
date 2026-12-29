package poolfuzz

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"hackme/internal/fuzzengine"
	"hackme/internal/fuzzescrow"
	"hackme/internal/fuzzupstream"
	"hackme/internal/hunt"
)

// IsHuntCampaign reports pool Hunt shard work (not Dig WASM).
func IsHuntCampaign(cfg map[string]any) bool {
	if cfg == nil {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(jsonString(cfg["work_kind"])), "hunt_shard") {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(jsonString(cfg["campaign_type"])), "hunt")
}

func huntIterationsPerShard(cfg map[string]any) int {
	return hunt.ShardIterationsPer(cfg)
}

// HuntShardInputBytes derives deterministic anchor input for one Hunt shard (exec 0).
func HuntShardInputBytes(campaignID string, inputN uint64, cfg map[string]any) []byte {
	return hunt.ShardAnchorBytes(campaignID, inputN, cfg)
}

func (s *Service) buildHuntClaimedWork(ctx context.Context, campaignID string, itemID int64, inputN uint64, cfg map[string]any, workerID string) (ClaimedWork, error) {
	_ = workerID
	hash := strings.TrimSpace(jsonString(cfg["harness_hash"]))
	if hash == "" {
		return ClaimedWork{}, fmt.Errorf("poolfuzz: hunt harness_hash required")
	}
	contentSHA := huntHarnessContentSHA256(ctx, s, hash, cfg)
	if !hunt.ValidContentSHA256(contentSHA) {
		return ClaimedWork{}, fmt.Errorf("poolfuzz: hunt harness_content_sha256 unavailable for %s (publish harness binary first)", hash)
	}
	if err := hunt.HarnessArtifactReady(ctx, s.DB, hash); err != nil {
		return ClaimedWork{}, fmt.Errorf("poolfuzz: hunt harness not ready: %w", err)
	}
	iter := huntIterationsPerShard(cfg)
	// Snapshot mutation scheduling before guided seeding: a seed merge can touch
	// the in-memory cfg, but the claim must mirror the persisted campaign config
	// the verification replay will use, so both sides derive identical inputs.
	mutCap := fuzzengine.PowerMutCap(cfg)
	deepV28 := fuzzengine.DeepHavocV28(cfg)
	deepV210 := fuzzengine.DeepHavocV210(cfg)
	digGPU := fuzzengine.DigGPUMutatorsEnabled(cfg)
	exploreV2 := fuzzengine.CorpusExploreV2Enabled(cfg)
	now := time.Now().Unix()
	var inputB []byte
	var inputU uint64
	var corpusSeeds []fuzzengine.PoolCorpusSeed
	var corpusSHA string
	if hunt.HuntCorpusGuided(cfg) {
		var err error
		inputU, inputB, corpusSeeds, err = s.lockHuntGuidedWorkItem(ctx, campaignID, itemID, inputN, cfg, now)
		if err != nil {
			return ClaimedWork{}, err
		}
		if _, corpusSHA, err = fuzzengine.EncodeCorpusSnapshot(corpusSeeds); err != nil {
			return ClaimedWork{}, err
		}
	} else {
		spreadCatalogClaimSeeds(cfg, inputN)
		inputB = HuntShardInputBytes(campaignID, inputN, cfg)
		inputU = fuzzengine.PackInputBytesToU64(inputB)
		if err := s.storeExpectedInputs(ctx, campaignID, itemID, inputU, inputB); err != nil {
			return ClaimedWork{}, err
		}
	}
	// Capture seed_byte_corpus after guided L2 merge so the worker cfg matches
	// async replay (which also merges from the same on-disk L2 cache).
	// Trim for claim JSON size; replay applies the same helper after merge.
	var seedCorpus []any
	if raw, ok := cfg["seed_byte_corpus"]; ok && raw != nil {
		if list, ok := raw.([]any); ok && len(list) > 0 {
			seedCorpus = TrimSeedByteCorpusForWire(list)
		}
	}
	engine := hunt.EngineByte
	leaseSec := 0
	profile := ""
	execPer := iter
	covKind := huntCoverageKind(cfg, iter)
	if HuntEngineEnabled() {
		engine = hunt.HuntEngineFromConfig(cfg)
		profile = hunt.EngineProfileFromConfig(cfg)
		if hunt.IsCoverageEngine(engine) {
			leaseSec = hunt.EngineLeaseSecFromConfig(cfg, engine)
			execPer = 1 // coverage shard = one engine window, not L1 iteration chain
			covKind = hunt.CoverageKindForEngine(engine)
		} else {
			engine = hunt.EngineByte
		}
	}
	work := ClaimedWork{
		WorkID:               fmt.Sprintf("%s:%d", campaignID, itemID),
		CampaignID:           campaignID,
		ItemID:               itemID,
		InputN:               inputN,
		ActualInput:          inputU,
		InputBytes:           inputB,
		InputMode:            string(fuzzengine.InputModeBytes),
		CheckSemantics:       "native_crash",
		DepthTier:            string(fuzzengine.DepthOSSCVE),
		PerRunHMC:            perShardHMCFromConfig(cfg),
		ExecPerUnit:          execPer,
		MaxInputBytes:        hunt.HuntMaxInputBytes(cfg),
		CoverageKind:         covKind,
		CorpusSeeds:          corpusSeeds,
		CorpusSnapshotSHA256: corpusSHA,
		TaskClass:            "hunt",
		WorkKind:             "hunt_shard",
		HarnessHash:          hash,
		UpstreamTargetID:     strings.TrimSpace(jsonString(cfg["upstream_target_id"])),
		HuntSource:           strings.TrimSpace(jsonString(cfg["hunt_source"])),
		HuntPinPath:          huntClaimPinPath(cfg),
		HuntSourceRel:        huntClaimSourceRel(cfg),
		HarnessFetchURL:      huntHarnessFetchURL(cfg),
		HarnessContentSHA256: contentSHA,
		IterationsPerShard:   iter,
		HuntDetectLeaks:      hunt.DetectLeaksFromConfig(cfg),
		PowerMutCap:          mutCap,
		HavocDeepV28:         deepV28,
		HavocDeepV210:        deepV210,
		DigGPUMutators:       digGPU,
		CorpusExploreV2:      exploreV2,
		SeedByteCorpus:       seedCorpus,
		MutatorDict:          fuzzengine.ParseMutatorDict(cfg),
		LibFuzzerDict:        hunt.LibFuzzerDictFromConfig(cfg),
		HuntEngine:           engine,
		EngineLeaseSec:       leaseSec,
		EngineProfile:        profile,
	}
	if shouldInjectHuntCanary(campaignID, itemID, cfg) {
		if err := s.applyHuntCanary(ctx, &work, cfg); err != nil {
			_ = err // soft-fail: keep normal claim
		}
	}
	return work, nil
}

// ApplyHuntEngineByteFallback rewrites a coverage-engine claim to legacy byte Hunt
// when the worker cannot run libFuzzer/AFL++ but byte fallback is allowed.
func ApplyHuntEngineByteFallback(work *ClaimedWork, cfg map[string]any) {
	if work == nil || !hunt.IsCoverageEngine(work.HuntEngine) {
		return
	}
	iter := work.IterationsPerShard
	if iter < 1 {
		iter = huntIterationsPerShard(cfg)
	}
	work.HuntEngine = hunt.EngineByte
	work.EngineLeaseSec = 0
	work.ExecPerUnit = iter
	work.CoverageKind = huntCoverageKind(cfg, iter)
}

func huntCoverageKind(cfg map[string]any, iter int) string {
	if hunt.HuntCorpusGuided(cfg) {
		return "hunt_corpus_guided"
	}
	if hunt.ShardSegmentMutating(cfg) && iter > 1 {
		return "hunt_segment_mutating"
	}
	return "input_fingerprint"
}

// huntClaimPinPath keeps catalog claims unchanged. Private-repo Hunts omit the
// customer pin so workers cannot rebuild from the payer's tree; they fetch the
// published harness on the authenticated coordinator path.
func huntClaimPinPath(cfg map[string]any) string {
	if hunt.WorkerClaimOmitsRepoPaths(cfg) {
		return ""
	}
	return strings.TrimSpace(jsonString(cfg["hunt_pin_path"]))
}

func huntClaimSourceRel(cfg map[string]any) string {
	if hunt.WorkerClaimOmitsRepoPaths(cfg) {
		return ""
	}
	return strings.TrimSpace(jsonString(cfg["hunt_source_rel"]))
}

func huntHarnessFetchURL(cfg map[string]any) string {
	// Prefer relative coordinator paths. Absolute URLs must pass SafeHarnessFetchURL
	// (coordinator host only — no arbitrary public HTTPS).
	if v := strings.TrimSpace(jsonString(cfg["harness_fetch_path"])); v != "" {
		if hunt.SafeHarnessFetchURL(v) {
			return v
		}
	}
	if v := strings.TrimSpace(jsonString(cfg["harness_fetch_url"])); v != "" {
		if hunt.SafeHarnessFetchURL(v) {
			return v
		}
	}
	return hunt.HarnessFetchURL(strings.TrimSpace(jsonString(cfg["harness_hash"])))
}

func huntHarnessContentSHA256(ctx context.Context, s *Service, hash string, cfg map[string]any) string {
	// Report #34: published artifact fingerprint wins. Config attestation may only
	// agree or fill a gap — never override DB bytes (harness_hash bind attack).
	cfgFP := strings.TrimSpace(strings.ToLower(jsonString(cfg["harness_content_sha256"])))
	if cfgFP != "" && !hunt.ValidContentSHA256(cfgFP) {
		cfgFP = ""
	}
	hash = strings.TrimSpace(strings.ToLower(hash))
	dbFP := ""
	if hash != "" && s != nil && s.DB != nil {
		if fp, err := hunt.GetHarnessContentSHA256(ctx, s.DB, hash); err == nil {
			dbFP = strings.TrimSpace(strings.ToLower(fp))
		}
	}
	if dbFP != "" && cfgFP != "" && dbFP != cfgFP {
		return ""
	}
	if dbFP != "" {
		return dbFP
	}
	return cfgFP
}

func huntCrashSeverity(san string) string {
	switch {
	case strings.Contains(san, "heap-buffer-overflow"),
		strings.Contains(san, "use-after-free"),
		strings.Contains(san, "double-free"),
		strings.Contains(san, "heap-use-after-free"):
		return "critical"
	default:
		return "high"
	}
}

func huntBountyEligible(cfg map[string]any, sev string) bool {
	if hunt.IsMSANHunt(cfg) {
		return false
	}
	if !IsHuntCampaign(cfg) {
		return bountySeverity(sev)
	}
	switch strings.TrimSpace(strings.ToLower(sev)) {
	case "critical", "high":
		return true
	default:
		return false
	}
}

func perShardHMCFromConfig(cfg map[string]any) float64 {
	if cfg == nil {
		return 0
	}
	budget := floatFromJSON(cfg["budget_hmc"])
	shards := intFromJSON(cfg["budget_shards"])
	if shards <= 0 {
		shards = intFromJSON(cfg["budget_runs"])
	}
	if budget <= 0 || shards < fuzzescrow.HuntMinShards {
		return 0
	}
	share := 0.20
	if strings.TrimSpace(jsonString(cfg["escrow_split"])) == fuzzescrow.EscrowSplit5050 {
		share = 0.50
	}
	return (budget * share) / float64(shards)
}

func huntReplayEnabled() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_POOL_HUNT_REPLAY")))
	return v == "" || v == "1" || v == "true" || v == "yes" || v == "on"
}

func (s *Service) evalHuntSubmitCheck(ctx context.Context, campaignID string, inputN uint64, cfg map[string]any, req SubmitRequest, expectedB []byte, seeds []fuzzengine.PoolCorpusSeed) (checkResult int32, trap string, pass bool, recordFinding bool, findingB []byte, findingOrigLen int, err error) {
	return s.evalHuntSubmitCheckProgress(ctx, campaignID, inputN, cfg, req, expectedB, seeds, nil)
}

// huntSubmitExecExpected is segment_exec_done required for Hunt submit.
// Coverage engines use 1 (one engine window); byte Hunt uses iterations_per_shard.
// Empty req.HuntEngine → byte/L1 semantics (legacy workers); never infer libfuzzer from cfg alone.
func huntSubmitExecExpected(cfg map[string]any, req SubmitRequest) int {
	engine := strings.TrimSpace(req.HuntEngine)
	if HuntEngineEnabled() && engine != "" && hunt.IsCoverageEngine(engine) {
		return 1
	}
	return huntIterationsPerShard(cfg)
}

// huntEngineSubmitMode is true only when the worker explicitly declared a coverage engine.
// SubmitWithOutcome binds a coverage lease onto req.HuntEngine before this check.
func huntEngineSubmitMode(req SubmitRequest) bool {
	engine := strings.TrimSpace(req.HuntEngine)
	return HuntEngineEnabled() && engine != "" && hunt.IsCoverageEngine(engine)
}

// bindHuntSubmitEngine makes the leased claim engine authoritative.
// A coverage lease cannot drop to byte or omit the engine and take a full CLEAN PayRun.
func (s *Service) bindHuntSubmitEngine(ctx context.Context, cfg map[string]any, req *SubmitRequest) error {
	if s == nil || req == nil || !HuntEngineEnabled() || !IsHuntCampaign(cfg) {
		return nil
	}
	stamp := ""
	if s.DB != nil && req.ItemID > 0 {
		_ = s.DB.QueryRowContext(ctx,
			`SELECT COALESCE(hunt_proven_engine,'') FROM fuzz_work_items WHERE id=? AND campaign_id=?`,
			req.ItemID, req.CampaignID).Scan(&stamp)
	}
	stamp = strings.TrimSpace(stamp)
	campaignEng := hunt.HuntEngineFromConfig(cfg)
	got := strings.TrimSpace(req.HuntEngine)
	// A later corpus_delta must not downgrade a coverage lease to byte.
	// Byte is accepted only when the coordinator stamped that lease as byte fallback.
	byteLease := hunt.ParseHuntEngine(stamp) == hunt.EngineByte && HuntEngineAllowByteFallbackForConfig(cfg)
	if hunt.IsCoverageEngine(campaignEng) && !byteLease {
		if got != "" && hunt.ParseHuntEngine(got) != campaignEng {
			return fmt.Errorf("poolfuzz: hunt_engine mismatch")
		}
		req.HuntEngine = campaignEng
		return nil
	}
	if got != "" && hunt.IsCoverageEngine(got) {
		return fmt.Errorf("poolfuzz: hunt_engine mismatch")
	}
	req.HuntEngine = hunt.EngineByte
	return nil
}

func (s *Service) stampClaimedHuntEngine(ctx context.Context, campaignID string, itemID int64, workerID, engine string) {
	if s == nil || s.DB == nil || itemID <= 0 {
		return
	}
	engine = strings.TrimSpace(engine)
	if engine == "" {
		return
	}
	_, _ = s.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items SET hunt_proven_engine=? WHERE id=? AND campaign_id=? AND status='leased' AND lease_owner=?`,
		engine, itemID, campaignID, strings.TrimSpace(workerID))
}

// StampClaimedHuntEngine records the engine the coordinator actually handed to the worker.
func (s *Service) StampClaimedHuntEngine(ctx context.Context, campaignID string, itemID int64, workerID, engine string) {
	s.stampClaimedHuntEngine(ctx, campaignID, itemID, workerID, engine)
}

func (s *Service) evalHuntSubmitCheckProgress(ctx context.Context, campaignID string, inputN uint64, cfg map[string]any, req SubmitRequest, expectedB []byte, seeds []fuzzengine.PoolCorpusSeed, onProgress func(int)) (checkResult int32, trap string, pass bool, recordFinding bool, findingB []byte, findingOrigLen int, err error) {
	if hunt.IsMSANHunt(cfg) {
		return s.evalHuntMSANSubmitCheck(ctx, campaignID, cfg, req, expectedB)
	}
	iter := huntSubmitExecExpected(cfg, req)
	if req.SegmentExecDone != iter {
		return 0, "", false, false, nil, 0, nil
	}
	// Coverage-guided engine shard: do not re-run the L1 mutator chain.
	// CLEAN → pass; crash claims → single-input ASAN replay (same cage as research).
	if huntEngineSubmitMode(req) {
		return s.evalHuntEngineSubmitCheck(ctx, campaignID, cfg, req, expectedB)
	}
	if !huntReplayEnabled() {
		// Fail closed when escrow/bounty is on — never trust worker crash claims for payouts.
		if escrowEnabled(cfg) {
			return 0, "", false, false, nil, 0, fmt.Errorf("poolfuzz: hunt replay required when escrow enabled (HACKME_POOL_HUNT_REPLAY=0)")
		}
		cr, tr, p, rf := s.evalHuntSubmitTrusted(cfg, req, expectedB)
		orig := len(expectedB)
		if rf && orig > 0 {
			return cr, tr, p, rf, expectedB, orig, nil
		}
		return cr, tr, p, rf, nil, 0, nil
	}
	targetID := strings.TrimSpace(jsonString(cfg["upstream_target_id"]))
	if targetID == "" {
		return 0, "", false, false, nil, 0, fmt.Errorf("poolfuzz: hunt missing upstream_target_id")
	}
	release, err := acquireHuntReplaySlot(ctx)
	if err != nil {
		return 0, "", false, false, nil, 0, fmt.Errorf("poolfuzz: hunt replay slot: %w", err)
	}
	defer release()
	maxB := hunt.HuntMaxInputBytes(cfg)
	// Same slice the claim shipped for this input_n. A later stamp fold must
	// not make replay mutate a different corpus than the worker did.
	spreadCatalogClaimSeeds(cfg, inputN)
	rep, err := hunt.ReplayShard(ctx, hunt.ReplayShardOpts{
		RepoRoot:             hunt.RepoRoot(),
		Spec:                 hunt.HarnessSpecFromConfig(cfg),
		TargetID:             targetID,
		HarnessHash:          strings.TrimSpace(jsonString(cfg["harness_hash"])),
		HarnessFetchURL:      huntHarnessFetchURL(cfg),
		HarnessContentSHA256: huntHarnessContentSHA256(ctx, s, strings.TrimSpace(jsonString(cfg["harness_hash"])), cfg),
		ArtifactDB:           s.DB,
		CampaignID:           campaignID,
		InputN:               inputN,
		Config:               cfg,
		CorpusSeeds:          seeds,
		Input:                expectedB,
		MaxInput:             maxB,
		ExecPer:              iter,
		OnExecProgress:       onProgress,
	})
	if err != nil {
		return 0, "", false, false, nil, 0, fmt.Errorf("poolfuzz: hunt replay: %w", err)
	}
	workerTrap := strings.TrimSpace(req.Trap)
	workerClaims := req.CheckResult != 0 && (strings.HasPrefix(workerTrap, "hunt_crash:") || strings.HasPrefix(workerTrap, "hunt_sanitizer:"))
	fb := expectedB
	origLen := rep.CrashInputOriginalLen
	if len(rep.CrashInput) > 0 {
		fb = rep.CrashInput
	}
	if origLen <= 0 && len(fb) > 0 {
		origLen = len(fb)
	}
	if rep.Crash {
		if rep.SanitizerInfo.Security {
			if !workerClaims || !strings.HasPrefix(workerTrap, "hunt_crash:") {
				return 0, rep.Trap, false, false, nil, 0, nil
			}
			return 1, rep.Trap, true, true, fb, origLen, nil
		}
		if !workerClaims || !strings.HasPrefix(workerTrap, "hunt_sanitizer:") {
			return 0, rep.Trap, true, false, nil, 0, nil
		}
		return 0, rep.Trap, true, true, fb, origLen, nil
	}
	if workerClaims && strings.HasPrefix(workerTrap, "hunt_crash:") {
		return 0, "hunt_replay_reject:fake_crash", false, false, nil, 0, nil
	}
	if workerClaims && strings.HasPrefix(workerTrap, "hunt_sanitizer:") {
		return 0, "hunt_replay_reject:fake_sanitizer", false, false, nil, 0, nil
	}
	return 0, "", true, false, nil, 0, nil
}

func (s *Service) evalHuntEngineSubmitCheck(ctx context.Context, campaignID string, cfg map[string]any, req SubmitRequest, expectedB []byte) (checkResult int32, trap string, pass bool, recordFinding bool, findingB []byte, findingOrigLen int, err error) {
	workerTrap := strings.TrimSpace(req.Trap)
	workerClaims := req.CheckResult != 0 && (strings.HasPrefix(workerTrap, "hunt_crash:") || strings.HasPrefix(workerTrap, "hunt_sanitizer:"))
	// CLEAN coverage submits return here. Do not compile a harness or run
	// showmap on the submit handler; edge prove already ran on corpus_delta.
	if !workerClaims {
		if req.CheckResult != 0 {
			return 0, workerTrap, false, false, nil, 0, nil
		}
		return 0, "", true, false, nil, 0, nil
	}
	// Prefer crash bytes from trap path artifacts; else expected anchor (reject likely).
	// Crash artifacts are primarily verified on corpus_delta; submit-time claims
	// re-check the claim anchor (engine uploads do not rewrite claim input_bytes).
	crashB := expectedB
	ok, replayTrap, rerr := researchCrashReplayer(ctx, s, campaignID, cfg, crashB)
	if rerr != nil {
		return 0, "", false, false, nil, 0, rerr
	}
	if !ok {
		// Lease already proved a crash via corpus_delta — accept CLEAN settle with prior finding.
		if peekLeaseProven(campaignID, req.ItemID).CrashesOK > 0 {
			return 0, "", true, false, nil, 0, nil
		}
		return 0, "hunt_replay_reject:fake_crash", false, false, nil, 0, nil
	}
	if strings.HasPrefix(workerTrap, "hunt_crash:") {
		info, _ := fuzzupstream.ParseHuntTrap(replayTrap)
		if info.Security {
			return 1, replayTrap, true, true, crashB, len(crashB), nil
		}
		return 0, replayTrap, true, false, nil, 0, nil
	}
	return 0, replayTrap, true, true, crashB, len(crashB), nil
}

func (s *Service) evalHuntSubmitTrusted(cfg map[string]any, req SubmitRequest, expectedB []byte) (checkResult int32, trap string, pass bool, recordFinding bool) {
	iter := huntSubmitExecExpected(cfg, req)
	if req.SegmentExecDone != iter {
		return 0, "", false, false
	}
	trap = strings.TrimSpace(req.Trap)
	if strings.HasPrefix(trap, "hunt_crash:") && req.CheckResult != 0 {
		return req.CheckResult, trap, true, true
	}
	if strings.HasPrefix(trap, "hunt_sanitizer:") && req.CheckResult != 0 {
		return req.CheckResult, trap, true, true
	}
	if req.CheckResult != 0 {
		return req.CheckResult, trap, false, false
	}
	return 0, "", true, false
}

func classifyHuntFinding(cfg map[string]any, req SubmitRequest) (ft, sev, title string) {
	trap := strings.TrimSpace(req.Trap)
	target := strings.TrimSpace(jsonString(cfg["upstream_target_id"]))
	if hunt.IsMSANHunt(cfg) {
		ft = "sanitizer_informational"
		sev = "info"
		title = fmt.Sprintf("Hunt MSAN triage on %s", target)
		if info, ok := fuzzupstream.ParseHuntTrap(trap); ok && strings.TrimSpace(info.Label) != "" {
			title = fmt.Sprintf("Hunt %s on %s", info.Label, target)
		}
		return ft, sev, title
	}
	if info, ok := fuzzupstream.ParseHuntTrap(trap); ok {
		if info.Security {
			ft = "native_crash"
			sev = huntCrashSeverity(info.Subtype)
			title = fmt.Sprintf("Hunt %s on %s", info.Label, target)
			return ft, sev, title
		}
		ft = "sanitizer_informational"
		sev = fuzzupstream.InformationalSeverity(info)
		if sev == "" {
			sev = "info"
		}
		title = fmt.Sprintf("Hunt %s on %s", info.Label, target)
		return ft, sev, title
	}
	ft, sev, title = fuzzengine.ClassifyCheckFail(req.ActualInput, false, fuzzengine.SemanticsDetector)
	if title == "" {
		title = "Hunt shard on " + target
	}
	return ft, sev, title
}
