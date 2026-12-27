package poolfuzz

import (
	"context"
	"fmt"
	"strings"

	"hackme/internal/hunt"
)

// evalHuntMSANSubmitCheck coordinator-replays MSAN. Worker text alone never pays
// and never becomes a native_crash / bounty claim.
func (s *Service) evalHuntMSANSubmitCheck(ctx context.Context, campaignID string, cfg map[string]any, req SubmitRequest, expectedB []byte) (checkResult int32, trap string, pass bool, recordFinding bool, findingB []byte, findingOrigLen int, err error) {
	_ = campaignID
	if !huntReplayEnabled() {
		return 0, "", false, false, nil, 0, fmt.Errorf("poolfuzz: MSAN hunt replay required (worker MSAN text is untrusted)")
	}
	targetID := strings.TrimSpace(jsonString(cfg["upstream_target_id"]))
	if targetID == "" {
		return 0, "", false, false, nil, 0, fmt.Errorf("poolfuzz: hunt missing upstream_target_id")
	}
	workerTrap := strings.TrimSpace(req.Trap)
	workerClaims := req.CheckResult != 0 && (strings.HasPrefix(workerTrap, "hunt_crash:") || strings.HasPrefix(workerTrap, "hunt_sanitizer:") || strings.Contains(strings.ToLower(workerTrap), "msan") || strings.Contains(strings.ToLower(workerTrap), "memorysanitizer"))
	if !workerClaims {
		if req.CheckResult != 0 {
			return 0, workerTrap, false, false, nil, 0, nil
		}
		return 0, "", true, false, nil, 0, nil
	}
	release, err := acquireHuntReplaySlot(ctx)
	if err != nil {
		return 0, "", false, false, nil, 0, fmt.Errorf("poolfuzz: hunt replay slot: %w", err)
	}
	defer release()
	rep, rerr := hunt.ReplayMSANInput(ctx, hunt.RepoRoot(), targetID, expectedB)
	if rerr != nil {
		return 0, "", false, false, nil, 0, fmt.Errorf("poolfuzz: msan replay: %w", rerr)
	}
	if !rep.Crash {
		return 0, "hunt_replay_reject:fake_msan", false, false, nil, 0, nil
	}
	fb := expectedB
	origLen := len(expectedB)
	if len(rep.CrashInput) > 0 {
		fb = rep.CrashInput
		origLen = len(fb)
	}
	trap = strings.TrimSpace(rep.Trap)
	if trap == "" {
		trap = "hunt_sanitizer:msan/use-of-uninitialized-value"
	}
	if !strings.HasPrefix(trap, "hunt_sanitizer:") {
		trap = "hunt_sanitizer:msan/triage"
	}
	// Informational settle: recorded for triage, never a paid ASAN crash.
	return 0, trap, true, true, fb, origLen, nil
}

func huntMSANPoolClaimBlocked(cfg map[string]any) bool {
	return hunt.IsMSANHunt(cfg)
}
