package poolfuzz

import (
	"context"
	"testing"

	"hackme/internal/hunt"
)

func TestWorkerMSANClaimWithoutReplayIsNotPaidCrash(t *testing.T) {
	prev := hunt.ReplayMSANInput
	hunt.ReplayMSANInput = func(ctx context.Context, repoRoot, targetID string, input []byte) (hunt.ReplayShardResult, error) {
		return hunt.ReplayShardResult{Crash: false}, nil
	}
	t.Cleanup(func() { hunt.ReplayMSANInput = prev })

	cfg := map[string]any{
		"hunt_package":           "hunt_msan",
		"hunt_sanitizer":         "msan",
		"hunt_sanitizer_profile": "msan",
		"upstream_target_id":     "jsmn",
		"triage_only":            true,
	}
	s := &Service{}
	req := SubmitRequest{CheckResult: 1, Trap: "hunt_sanitizer:msan/use-of-uninitialized-value MemorySanitizer"}
	cr, trap, pass, finding, _, _, err := s.evalHuntSubmitCheck(context.Background(), "c", 0, cfg, req, []byte("seed"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if cr != 0 || finding || pass || trap != "hunt_replay_reject:fake_msan" {
		t.Fatalf("unconfirmed MSAN claim cr=%d pass=%v finding=%v trap=%q", cr, pass, finding, trap)
	}
}

func TestCoordinatorMSANReplayRecordsTriageNotPaidCrash(t *testing.T) {
	prev := hunt.ReplayMSANInput
	hunt.ReplayMSANInput = func(ctx context.Context, repoRoot, targetID string, input []byte) (hunt.ReplayShardResult, error) {
		return hunt.ReplayShardResult{
			Crash: true,
			Trap:  "hunt_sanitizer:msan/use-of-uninitialized-value",
		}, nil
	}
	t.Cleanup(func() { hunt.ReplayMSANInput = prev })

	cfg := map[string]any{
		"hunt_package":       "hunt_msan",
		"hunt_sanitizer":     "msan",
		"upstream_target_id": "jsmn",
	}
	s := &Service{}
	req := SubmitRequest{CheckResult: 1, Trap: "hunt_crash:msan"}
	cr, trap, pass, finding, _, _, err := s.evalHuntSubmitCheck(context.Background(), "c", 0, cfg, req, []byte("seed"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if cr != 0 {
		t.Fatalf("MSAN must not be a paid crash checkResult=%d", cr)
	}
	if !pass || !finding {
		t.Fatalf("coordinator MSAN hit should record triage pass=%v finding=%v trap=%q", pass, finding, trap)
	}
	ft, _, _ := classifyHuntFinding(cfg, SubmitRequest{Trap: trap})
	if ft != "sanitizer_informational" {
		t.Fatalf("finding type=%s", ft)
	}
}

func TestMSANCampaignSkipsShowmapProve(t *testing.T) {
	s := &Service{}
	n, err := s.ProveHuntCorpusSeedEdges(context.Background(), "c", map[string]any{
		"work_kind":      "hunt_shard",
		"hunt_package":   "hunt_msan",
		"hunt_sanitizer": "msan",
	}, nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("MSAN prove edges=%d", n)
	}
}

func TestMSANHuntNeverBountyEligible(t *testing.T) {
	cfg := map[string]any{
		"work_kind":              "hunt_shard",
		"hunt_package":           "hunt_msan",
		"hunt_sanitizer":         "msan",
		"hunt_sanitizer_profile": "msan",
	}
	if huntBountyEligible(cfg, "critical") || huntBountyEligible(cfg, "high") {
		t.Fatal("MSAN must not unlock bounty")
	}
	ft, sev, _ := classifyHuntFinding(cfg, SubmitRequest{Trap: "hunt_crash:signal"})
	if ft != "sanitizer_informational" || sev != "info" {
		t.Fatalf("MSAN classify %s/%s", ft, sev)
	}
}

func TestASANHuntSubmitPathUnchangedWithoutMSAN(t *testing.T) {
	cfg := map[string]any{
		"work_kind":            "hunt_shard",
		"iterations_per_shard": 2,
		"upstream_target_id":   "jsmn",
	}
	if hunt.IsMSANHunt(cfg) {
		t.Fatal("plain hunt cfg must not be MSAN")
	}
	if !huntBountyEligible(cfg, "high") {
		t.Fatal("ASAN Hunt high must stay bounty eligible")
	}
}
