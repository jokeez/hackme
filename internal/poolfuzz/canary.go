package poolfuzz

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"time"

	"hackme/internal/fuzzengine"
	"hackme/internal/hunt"
	"hackme/internal/sandbox"
)

// Dig / Hunt canary / challenge shards: coordinator occasionally locks a known
// detector-hit (Dig) or known-crash (Hunt) input so a worker that returns CLEAN
// without hitting it is rejected (canary_miss). Honest workers that report the
// crash/finding take the normal full-replay path.
//
// Env:
//
//	HACKME_POOL_CANARY_PCT   percent of Dig claims to mark as canary (default 2; 0=off)
//	HACKME_HUNT_CANARY_PCT   percent of Hunt claims (default 2; 0=off; falls back to POOL)
//	HACKME_POOL_CANARY       0/false/off disables Dig+Hunt even when pct>0
//
// Hunt also requires campaign config `canary_input_hex` or `hunt_canary_input_hex`
// (hex of a known crashing seed). Without it, Hunt canaries stay off.

func canaryEnabled() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_POOL_CANARY")))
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

func canaryPct() int {
	if !canaryEnabled() {
		return 0
	}
	return envIntClamped("HACKME_POOL_CANARY_PCT", 2, 0, 100)
}

func huntCanaryPct() int {
	if !canaryEnabled() {
		return 0
	}
	if v := strings.TrimSpace(os.Getenv("HACKME_HUNT_CANARY_PCT")); v != "" {
		return envIntClamped("HACKME_HUNT_CANARY_PCT", 2, 0, 100)
	}
	return canaryPct()
}

// digCanaryPayload returns a pack-known detector-hit input, or nil if unavailable.
func digCanaryPayload(cfg map[string]any) (u64 uint64, bytesIn []byte, ok bool) {
	pack := strings.TrimSpace(strings.ToLower(jsonString(cfg["guard_pack"])))
	if pack == "" {
		pack = strings.TrimSpace(strings.ToLower(jsonString(cfg["guard_name"])))
	}
	switch pack {
	case "secrets":
		b := []byte("AWS_ACCESS_KEY_ID=AKIAIOSFODNN7EXAMPLE")
		return fuzzengine.PackInputBytesToU64(b), b, true
	case "filter_utf8":
		b := []byte{0xc7, '='}
		return fuzzengine.PackInputBytesToU64(b), b, true
	case "script_bounds":
		u := uint64(0x4c | (521 << 8))
		return u, nil, true
	case "parser_expat":
		b := []byte("<root><child")
		return fuzzengine.PackInputBytesToU64(b), b, true
	default:
		return 0, nil, false
	}
}

func shouldInjectDigCanary(campaignID string, itemID int64, cfg map[string]any) bool {
	if IsHuntCampaign(cfg) || !poolDistributed(cfg) {
		return false
	}
	// Canary locks a known-hit seed into the guided corpus so exec 0 hits it.
	if !fuzzengine.GuidedSchedulingEnabled(cfg) {
		return false
	}
	pct := canaryPct()
	if pct <= 0 {
		return false
	}
	_, _, ok := digCanaryPayload(cfg)
	if !ok {
		return false
	}
	// Separate hash namespace from replay samples so canary shards are not a
	// subset of audit/deep sample (those always Full-replay and skipped miss check).
	return canarySampleHit(campaignID, itemID, pct)
}

// canarySampleHit mirrors replaySampleHit but with a distinct salt so the sets diverge.
func canarySampleHit(campaignID string, itemID int64, pct int) bool {
	if pct <= 0 {
		return false
	}
	if pct >= 100 {
		return true
	}
	seed := strings.TrimSpace(os.Getenv("HACKME_POOL_REPLAY_SAMPLE_SEED"))
	sum := sha256.Sum256([]byte(fmt.Sprintf("canary|%s|%d|%s", strings.TrimSpace(campaignID), itemID, seed)))
	n := binary.BigEndian.Uint32(sum[:4]) % 100
	return int(n) < pct
}

func (s *Service) markWorkCanary(ctx context.Context, campaignID string, itemID int64) error {
	if s == nil || s.DB == nil {
		return fmt.Errorf("poolfuzz: no database")
	}
	_, err := s.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items SET is_canary=1, updated_at=? WHERE id=? AND campaign_id=?`,
		time.Now().Unix(), itemID, campaignID)
	return err
}

func (s *Service) workItemIsCanary(ctx context.Context, campaignID string, itemID int64) (bool, error) {
	if s == nil || s.DB == nil {
		return false, nil
	}
	var n int
	err := s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(is_canary,0) FROM fuzz_work_items WHERE id=? AND campaign_id=?`,
		itemID, campaignID).Scan(&n)
	if err != nil {
		// Column may be missing on ancient DBs mid-migrate — treat as non-canary.
		if strings.Contains(strings.ToLower(err.Error()), "no such column") {
			return false, nil
		}
		return false, err
	}
	return n != 0, nil
}

// applyDigCanary locks a known-hit input onto the claim so honest workers report it.
func (s *Service) applyDigCanary(ctx context.Context, work *ClaimedWork, cfg map[string]any) error {
	if work == nil {
		return fmt.Errorf("poolfuzz: nil work")
	}
	u, b, ok := digCanaryPayload(cfg)
	if !ok {
		return fmt.Errorf("poolfuzz: no canary payload")
	}
	if err := s.storeExpectedInputs(ctx, work.CampaignID, work.ItemID, u, b); err != nil {
		return err
	}
	work.ActualInput = u
	work.InputBytes = append([]byte(nil), b...)
	if fuzzengine.GuidedSchedulingEnabled(cfg) || len(work.CorpusSeeds) > 0 {
		sum := sha256.Sum256([]byte(fmt.Sprintf("canary-slot|%s|%d", work.CampaignID, work.ItemID)))
		energy := 40 + int(sum[0])%180
		seed := fuzzengine.PoolCorpusSeed{Input: u, InputBytes: append([]byte(nil), b...), Energy: energy}
		base := append([]fuzzengine.PoolCorpusSeed(nil), work.CorpusSeeds...)
		slot := int(sum[1]) % (len(base) + 1)
		seeds := make([]fuzzengine.PoolCorpusSeed, 0, len(base)+1)
		seeds = append(seeds, base[:slot]...)
		seeds = append(seeds, seed)
		seeds = append(seeds, base[slot:]...)
		if err := s.storeCorpusSnapshot(ctx, work.CampaignID, work.ItemID, seeds); err != nil {
			return err
		}
		work.CorpusSeeds = seeds
		if _, sha, err := fuzzengine.EncodeCorpusSnapshot(seeds); err == nil {
			work.CorpusSnapshotSHA256 = sha
		}
	}
	if err := s.markWorkCanary(ctx, work.CampaignID, work.ItemID); err != nil {
		return err
	}
	work.IsCanary = true
	return nil
}

// huntCanaryPayload returns campaign-configured known-crash bytes for Hunt canaries.
func huntCanaryPayload(cfg map[string]any) (u64 uint64, bytesIn []byte, ok bool) {
	hexStr := strings.TrimSpace(jsonString(cfg["canary_input_hex"]))
	if hexStr == "" {
		hexStr = strings.TrimSpace(jsonString(cfg["hunt_canary_input_hex"]))
	}
	if hexStr == "" {
		return 0, nil, false
	}
	b, err := hex.DecodeString(hexStr)
	if err != nil || len(b) == 0 {
		return 0, nil, false
	}
	return fuzzengine.PackInputBytesToU64(b), b, true
}

func shouldInjectHuntCanary(campaignID string, itemID int64, cfg map[string]any) bool {
	if !IsHuntCampaign(cfg) || !poolDistributed(cfg) {
		return false
	}
	pct := huntCanaryPct()
	if pct <= 0 {
		return false
	}
	if _, _, ok := huntCanaryPayload(cfg); !ok {
		return false
	}
	return canarySampleHit(campaignID, itemID, pct)
}

// applyHuntCanary locks a known-crash seed onto the Hunt claim corpus.
// Canary is shuffled into a non-fixed corpus slot with non-constant Energy so
// miners cannot fingerprint canaries as always corpus[0] + Energy 1000.
func (s *Service) applyHuntCanary(ctx context.Context, work *ClaimedWork, cfg map[string]any) error {
	if work == nil {
		return fmt.Errorf("poolfuzz: nil work")
	}
	u, b, ok := huntCanaryPayload(cfg)
	if !ok {
		return fmt.Errorf("poolfuzz: no hunt canary payload")
	}
	if err := s.storeExpectedInputs(ctx, work.CampaignID, work.ItemID, u, b); err != nil {
		return err
	}
	work.ActualInput = u
	work.InputBytes = append([]byte(nil), b...)
	sum := sha256.Sum256([]byte(fmt.Sprintf("canary-slot|%s|%d", work.CampaignID, work.ItemID)))
	energy := 40 + int(sum[0])%180 // 40..219 — never a magic 1000
	seed := fuzzengine.PoolCorpusSeed{Input: u, InputBytes: append([]byte(nil), b...), Energy: energy}
	base := append([]fuzzengine.PoolCorpusSeed(nil), work.CorpusSeeds...)
	slot := int(sum[1]) % (len(base) + 1)
	seeds := make([]fuzzengine.PoolCorpusSeed, 0, len(base)+1)
	seeds = append(seeds, base[:slot]...)
	seeds = append(seeds, seed)
	seeds = append(seeds, base[slot:]...)
	if err := s.storeCorpusSnapshot(ctx, work.CampaignID, work.ItemID, seeds); err != nil {
		return err
	}
	work.CorpusSeeds = seeds
	if _, sha, err := fuzzengine.EncodeCorpusSnapshot(seeds); err == nil {
		work.CorpusSnapshotSHA256 = sha
	}
	if err := s.markWorkCanary(ctx, work.CampaignID, work.ItemID); err != nil {
		return err
	}
	work.IsCanary = true
	return nil
}

// rejectCanaryMissIfNeeded rejects CLEAN hygiene when the locked canary input is a real hit.
// Dig: WASM-prove the challenge. Hunt: CLEAN without a crash/sanitizer claim is a miss.
func (s *Service) rejectCanaryMissIfNeeded(ctx context.Context, cfg map[string]any, req SubmitRequest, expectedU uint64, expectedB []byte) error {
	isCanary, err := s.workItemIsCanary(ctx, req.CampaignID, req.ItemID)
	if err != nil || !isCanary {
		return err
	}
	// Hunt first: CheckResult 0 means CLEAN (Dig PoW gate treats 0 as a finding).
	if IsHuntCampaign(cfg) {
		trap := strings.TrimSpace(req.Trap)
		if req.CheckResult != 0 && (strings.HasPrefix(trap, "hunt_crash:") || strings.HasPrefix(trap, "hunt_sanitizer:")) {
			return nil
		}
		// Corpus-guided and mutating shards do not execute the locked canary
		// bytes. CLEAN is a miss only when this shard actually ran those bytes.
		ran, err := s.huntShardExecutedCanary(ctx, cfg, req, expectedB)
		if err != nil {
			return err
		}
		if !ran {
			return nil
		}
		return fmt.Errorf("poolfuzz: canary_miss: Hunt CLEAN missed known crash seed")
	}
	// Dig: worker already claimed a finding/crash — handled on full-replay path.
	if submitClaimsFinding(fuzzengine.ParseCheckSemantics(cfg), req) {
		return nil
	}
	wasmHex := wasmHexFromConfig(cfg)
	if wasmHex == "" {
		return fmt.Errorf("poolfuzz: canary_miss: canary item missing wasm_check_hex")
	}
	raw, err := hex.DecodeString(wasmHex)
	if err != nil || len(raw) == 0 {
		return fmt.Errorf("poolfuzz: canary_miss: invalid canary wasm")
	}
	sem := fuzzengine.ParseCheckSemantics(cfg)
	var check int32
	var execErr error
	if len(expectedB) > 0 {
		out, err := sandbox.InvokeCheckOutcomeInput(ctx, raw, expectedB)
		execErr = err
		if err == nil {
			check = out.CheckI32()
		}
	} else {
		out, err := sandbox.InvokeCheckOutcome(ctx, raw, expectedU)
		execErr = err
		if err == nil {
			check = out.CheckI32()
		}
	}
	_, record := fuzzengine.EvalCheck(sem, check, execErr)
	if record {
		return fmt.Errorf("poolfuzz: canary_miss: CLEAN submit missed known challenge input")
	}
	return nil
}

// huntShardExecutedCanary reports whether this Hunt submit actually ran the locked
// canary bytes. Byte replay follows replayInputForExec. A coverage engine also
// runs the claim seed and the corpus snapshot, which is where the canary is planted.
func (s *Service) huntShardExecutedCanary(ctx context.Context, cfg map[string]any, req SubmitRequest, expectedB []byte) (bool, error) {
	_, canary, _ := huntCanaryPayload(cfg)
	if len(canary) == 0 {
		canary = expectedB
	}
	if len(canary) == 0 || s == nil || s.DB == nil {
		return false, nil
	}
	seeds, err := s.loadCorpusSnapshot(ctx, req.CampaignID, req.ItemID)
	if err != nil {
		return false, err
	}
	if huntEngineSubmitMode(req) {
		if bytes.Equal(expectedB, canary) {
			return true, nil
		}
		for _, seed := range seeds {
			if bytes.Equal(seed.InputBytes, canary) {
				return true, nil
			}
		}
		return false, nil
	}
	var inputN uint64
	if err := s.DB.QueryRowContext(ctx, `SELECT input_n FROM fuzz_work_items WHERE id=? AND campaign_id=?`, req.ItemID, req.CampaignID).Scan(&inputN); err != nil {
		return false, err
	}
	iter := hunt.ShardIterationsPer(cfg)
	if iter < 1 {
		iter = 1
	}
	// Same rule as hunt.replayInputForExec: mutating or guided shards ignore the
	// locked claim bytes and re-derive every exec. A plain shard replays the lock.
	derived := req.CampaignID != "" && (hunt.ShardSegmentMutating(cfg) || hunt.HuntCorpusGuided(cfg))
	for exec := 0; exec < iter; exec++ {
		var in []byte
		switch {
		case derived:
			in = hunt.ShardSegmentExecInput(req.CampaignID, inputN, uint64(exec), cfg, seeds)
		case len(expectedB) > 0:
			in = expectedB
		case req.CampaignID != "":
			in = hunt.ShardSegmentExecInput(req.CampaignID, inputN, uint64(exec), cfg, seeds)
		}
		if bytes.Equal(in, canary) {
			return true, nil
		}
	}
	return false, nil
}
