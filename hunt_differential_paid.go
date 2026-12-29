package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"hackme/internal/hunt"
	"hackme/internal/poolsync"
)

func (a *app) publishPaidDiffCommitHarnesses(ctx context.Context, cfg map[string]any) error {
	if cfg == nil || !truthy(cfg["hunt_diff_commit_build"]) {
		return nil
	}
	if a == nil || a.db == nil {
		return fmt.Errorf("hunt diff: harness store required")
	}
	root := a.repoRoot()
	publish := func(hashKey, shaKey string) error {
		hash := strings.ToLower(strings.TrimSpace(toString(cfg[hashKey])))
		want := strings.ToLower(strings.TrimSpace(toString(cfg[shaKey])))
		if hash == "" || want == "" {
			return fmt.Errorf("hunt diff: commit build missing harness hash")
		}
		cachePath, err := hunt.SafeCacheFile(root, "hunt-harness", hash, "bin")
		if err != nil {
			return err
		}
		if err := hunt.PublishHarnessFile(ctx, a.db, hash, cachePath, "diff-commit"); err != nil {
			return err
		}
		blob, err := hunt.GetHarnessArtifact(ctx, a.db, hash)
		if err != nil || len(blob) == 0 {
			return fmt.Errorf("hunt diff: published harness missing")
		}
		sum := sha256.Sum256(blob)
		if hex.EncodeToString(sum[:]) != want {
			return fmt.Errorf("hunt diff: published harness content mismatch")
		}
		coord := poolsync.ResolveCoordinatorURL()
		token := poolsync.AdminToken()
		if coord == "" || token == "" {
			return nil
		}
		if err := poolsync.UploadHuntHarness(ctx, coord, token, hash, blob, "diff-commit"); err != nil {
			if poolsync.IsHarnessAlreadyBound(err) {
				ok, remote := poolsync.CoordinatorHarnessProbe(ctx, coord, token, hash)
				if ok && strings.EqualFold(strings.TrimSpace(remote), want) {
					return nil
				}
			}
			return err
		}
		return nil
	}
	if err := publish("left_harness_hash", "left_harness_content_sha256"); err != nil {
		return fmt.Errorf("hunt diff: left harness publish: %w", err)
	}
	if err := publish("right_harness_hash", "right_harness_content_sha256"); err != nil {
		return fmt.Errorf("hunt diff: right harness publish: %w", err)
	}
	return nil
}

func (a *app) ensurePaidDiffHarnessesReady(ctx context.Context, cfg map[string]any) error {
	if cfg == nil {
		return fmt.Errorf("hunt diff: campaign config required")
	}
	leftHash := strings.TrimSpace(toString(cfg["left_harness_hash"]))
	rightHash := strings.TrimSpace(toString(cfg["right_harness_hash"]))
	if leftHash == "" && rightHash == "" {
		return nil
	}
	if a == nil || a.db == nil {
		return fmt.Errorf("hunt diff: harness store required")
	}
	load := func(hash string) ([]byte, error) {
		return hunt.GetHarnessArtifact(ctx, a.db, hash)
	}
	leftBlob, err := load(leftHash)
	if err != nil || len(leftBlob) == 0 {
		return fmt.Errorf("hunt diff: left harness not found")
	}
	rightBlob, err := load(rightHash)
	if err != nil || len(rightBlob) == 0 {
		return fmt.Errorf("hunt diff: right harness not found")
	}
	if want := strings.ToLower(strings.TrimSpace(toString(cfg["left_harness_content_sha256"]))); want != "" {
		sum := sha256.Sum256(leftBlob)
		if hex.EncodeToString(sum[:]) != want {
			return fmt.Errorf("hunt diff: left harness content mismatch")
		}
	}
	if want := strings.ToLower(strings.TrimSpace(toString(cfg["right_harness_content_sha256"]))); want != "" {
		sum := sha256.Sum256(rightBlob)
		if hex.EncodeToString(sum[:]) != want {
			return fmt.Errorf("hunt diff: right harness content mismatch")
		}
	}
	return nil
}

func (a *app) huntDiffAutorunTick(ctx context.Context, c fuzzAutoCampaign, cfg map[string]any, now int64) error {
	summary := parseMapJSON(c.SummaryJSON)
	if truthy(summary["hunt_diff_done"]) {
		_, err := a.db.ExecContext(ctx,
			`UPDATE fuzz_campaigns
			 SET status='completed', completed_at=CASE WHEN completed_at=0 THEN ? ELSE completed_at END
			 WHERE id=? AND status<>'completed'`,
			now, c.ID)
		if err != nil {
			return err
		}
		a.tryCloseFuzzEscrowForStatus(ctx, c.ID, "completed")
		return nil
	}
	dataDir := a.huntRegressDataDir()
	if dataDir == "" {
		return fmt.Errorf("hunt diff: data dir required")
	}
	wall := time.Duration(envIntOr("HACKME_HUNT_DIFF_WALL_SEC", 90)) * time.Second
	if wall < 15*time.Second {
		wall = 15 * time.Second
	}
	if wall > 5*time.Minute {
		wall = 5 * time.Minute
	}
	runCtx, cancel := context.WithTimeout(ctx, wall+30*time.Second)
	defer cancel()

	load := func(hash string) ([]byte, error) {
		if a.db == nil {
			return nil, fmt.Errorf("hunt diff: harness store required")
		}
		return hunt.GetHarnessArtifact(runCtx, a.db, hash)
	}
	left, right, err := hunt.ResolvePaidDiffHarnesses(runCtx, a.repoRoot(), dataDir, load, cfg)
	if err != nil {
		return a.storePaidDiffIncomplete(ctx, c, summary, now, err)
	}
	files, err := hunt.PaidDiffFilesFromConfig(cfg)
	if err != nil {
		return a.storePaidDiffIncomplete(ctx, c, summary, now, err)
	}
	rep, err := hunt.ReplayDifferential(runCtx, left, right, files, wall, nil)
	rep.Family = strings.TrimSpace(toString(cfg["hunt_diff_family"]))
	rep.LeftTargetID = strings.TrimSpace(toString(cfg["left_target_id"]))
	rep.RightTargetID = strings.TrimSpace(toString(cfg["right_target_id"]))
	rep.CorpusSHA256 = strings.TrimSpace(toString(cfg["hunt_diff_corpus_sha256"]))
	rep.CorpusFiles = len(files)
	rep.PoolDistributed = false
	rep.BudgetHMC = 0
	rep.WorkerReportIgnored = true
	rep.AssuranceNote = hunt.PaidDiffAssurance()
	if err != nil || !rep.Complete || rep.Verdict == "" || rep.Verdict == "incomplete" {
		if err == nil {
			err = fmt.Errorf("hunt diff: coordinator replay did not finish")
		}
		return a.storePaidDiffIncomplete(ctx, c, summary, now, err)
	}
	cust := hunt.CustomerDiffResult(rep)
	summary["hunt_differential"] = cust
	summary["verdict"] = rep.Verdict
	summary["hunt_diff_done"] = true
	summary["runs_done"] = rep.Replayed
	summary["assurance_note"] = hunt.PaidDiffAssurance()
	summary["equivalent"] = false
	summary["coordinator_recheck"] = true
	summary["worker_report_ignored"] = true
	_, err = a.db.ExecContext(ctx,
		`UPDATE fuzz_campaigns
		 SET status='completed',
		     started_at=CASE WHEN started_at=0 THEN ? ELSE started_at END,
		     summary_json=?,
		     completed_at=CASE WHEN completed_at=0 THEN ? ELSE completed_at END
		 WHERE id=?`,
		now, marshalMapJSON(summary), now, c.ID)
	if err != nil {
		return err
	}
	a.tryCloseFuzzEscrowForStatus(ctx, c.ID, "completed")
	return nil
}

func (a *app) storePaidDiffIncomplete(ctx context.Context, c fuzzAutoCampaign, summary map[string]any, now int64, runErr error) error {
	if summary == nil {
		summary = map[string]any{}
	}
	summary["verdict"] = "incomplete"
	summary["equivalent"] = false
	summary["coordinator_recheck"] = true
	summary["hunt_diff_done"] = false
	summary["assurance_note"] = hunt.PaidDiffAssurance()
	if runErr != nil {
		summary["hunt_diff_error"] = "coordinator replay failed closed"
	}
	_, err := a.db.ExecContext(ctx,
		`UPDATE fuzz_campaigns SET summary_json=?, started_at=CASE WHEN started_at=0 THEN ? ELSE started_at END WHERE id=?`,
		marshalMapJSON(summary), now, c.ID)
	if err != nil {
		return err
	}
	if runErr != nil {
		return runErr
	}
	return fmt.Errorf("hunt diff: coordinator replay did not finish")
}

func huntDiffReportOverride(c fuzzCampaign, verdict string) (string, string, bool) {
	if c.Config == nil || !hunt.IsDiffHunt(c.Config) {
		return "", "", false
	}
	note := hunt.PaidDiffAssurance()
	sum := c.Summary
	if sum == nil {
		return "incomplete", note, true
	}
	got := strings.TrimSpace(toString(sum["verdict"]))
	if got == "" {
		got = strings.TrimSpace(verdict)
	}
	switch got {
	case "divergence", "no_divergence_on_inputs", "incomplete":
		return got, note, true
	default:
		return "incomplete", note, true
	}
}
