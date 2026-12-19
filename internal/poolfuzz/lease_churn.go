package poolfuzz

import (
	"context"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"
)

// maxLeaseChurnAttempts is how many expired-lease reclaims a work item may survive
// before the coordinator force-completes it so near-done campaigns cannot pin the
// marketplace forever (lease → vanish → reclaim → lease loops).
func maxLeaseChurnAttempts() int {
	v := strings.TrimSpace(os.Getenv("HACKME_POOL_LEASE_CHURN_MAX_ATTEMPTS"))
	if v == "" {
		return 8
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 2 {
		return 8
	}
	if n > 64 {
		return 64
	}
	return n
}

// stalledNearDoneSec: when a running campaign has almost finished (≤2 remaining)
// but no work item progressed for this long, force-complete leftovers.
func stalledNearDoneSec() int64 {
	v := strings.TrimSpace(os.Getenv("HACKME_POOL_STALLED_NEAR_DONE_SEC"))
	if v == "" {
		return 1800 // 30m
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 120 {
		return 1800
	}
	if n > 86400 {
		return 86400
	}
	return n
}

// ForceCompleteLeaseChurnItems handles work items that exceeded reclaim churn.
// While a campaign still has real work left, the shard goes back to pending so
// another worker can run it. Marking those shards done used to fill Hunt
// budget_runs with empty lease_churn_exhausted rows and stop the search.
// Force-complete stays for the near-done tail and for a campaign whose time
// budget is about to end. result_ok=1 when Hunt already proved crashes or
// showmap edges on the shard; otherwise result_ok=0 with lease_churn_exhausted.
func (s *Service) ForceCompleteLeaseChurnItems(ctx context.Context, now int64, limit int) (int, error) {
	if s == nil || s.DB == nil {
		return 0, nil
	}
	if now <= 0 {
		now = time.Now().Unix()
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	maxAtt := maxLeaseChurnAttempts()
	// Replay rows are selected separately. A prefix of replay_pending used to fill
	// the whole limit and hide later churned shards in other campaigns.
	hits, err := s.listLeaseChurnHits(ctx, maxAtt, limit, false)
	if err != nil {
		return 0, err
	}
	replayHits, err := s.listLeaseChurnHits(ctx, maxAtt, limit, true)
	if err != nil {
		return 0, err
	}
	n := 0
	finalize := map[string]bool{}
	mayFinishOf := func(campID string) (bool, error) {
		if mayFinish, seen := finalize[campID]; seen {
			return mayFinish, nil
		}
		mayFinish, err := s.campaignLeaseChurnMayFinalize(ctx, campID, now)
		if err != nil {
			return false, err
		}
		finalize[campID] = mayFinish
		return mayFinish, nil
	}
	for _, h := range hits {
		mayFinish, err := mayFinishOf(h.campID)
		if err != nil {
			return n, err
		}
		if !mayFinish {
			changed, err := s.requeueOrHoldLeaseChurnItem(ctx, h, maxAtt, now)
			if err != nil {
				return n, err
			}
			if changed {
				n++
			}
			continue
		}
		crashes := h.crashes
		if crashes <= 0 && peekLeaseProven(h.campID, h.itemID).CrashesOK > 0 {
			crashes = peekLeaseProven(h.campID, h.itemID).CrashesOK
		}
		pass := crashes > 0 || h.edges > 0
		if err := s.forceCompleteWorkItem(ctx, h.campID, h.itemID, pass, "lease_churn_exhausted", now); err != nil {
			return n, err
		}
		n++
	}
	for _, h := range replayHits {
		mayFinish, err := mayFinishOf(h.campID)
		if err != nil {
			return n, err
		}
		if !mayFinish {
			// A replay still owns crash evidence. Leave it for the prover.
			continue
		}
		crashes := h.crashes
		if crashes <= 0 && peekLeaseProven(h.campID, h.itemID).CrashesOK > 0 {
			crashes = peekLeaseProven(h.campID, h.itemID).CrashesOK
		}
		pass := crashes > 0 || h.edges > 0
		if err := s.forceCompleteWorkItem(ctx, h.campID, h.itemID, pass, "lease_churn_exhausted", now); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// campaignLeaseChurnMayFinalize is true only when unfinished shards are the
// near-done tail, or the campaign time budget is inside the stall window.
func (s *Service) campaignLeaseChurnMayFinalize(ctx context.Context, campaignID string, now int64) (bool, error) {
	var unfinished int
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM fuzz_work_items WHERE campaign_id=? AND status IN ('pending','leased','replay_pending')`,
		campaignID).Scan(&unfinished); err != nil {
		return false, err
	}
	if unfinished <= 2 {
		return true, nil
	}
	var budgetSeconds int
	var startedAt int64
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(budget_seconds,0), COALESCE(started_at,0) FROM fuzz_campaigns WHERE id=?`,
		campaignID).Scan(&budgetSeconds, &startedAt); err != nil {
		return false, err
	}
	if budgetSeconds > 0 && startedAt > 0 && now+stalledNearDoneSec() >= startedAt+int64(budgetSeconds) {
		return true, nil
	}
	return false, nil
}

type leaseChurnHit struct {
	itemID     int64
	campID     string
	crashes    int
	edges      int
	status     string
	attempts   int
	leaseOwner string
	leaseUntil int64
	requeues   int
	lastError  string
}

func (s *Service) listLeaseChurnHits(ctx context.Context, maxAtt, limit int, replayOnly bool) ([]leaseChurnHit, error) {
	statusPred := `w.status IN ('pending','leased') AND (w.attempts >= ? OR COALESCE(w.last_error,'') = 'lease_churn_held')`
	args := []any{maxAtt, limit}
	if replayOnly {
		statusPred = `w.status = 'replay_pending' AND w.attempts >= ?`
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT w.id, w.campaign_id, COALESCE(w.hunt_proven_crashes,0), COALESCE(w.hunt_proven_edges,0),
		        COALESCE(w.status,''), COALESCE(w.attempts,0), COALESCE(w.lease_owner,''), COALESCE(w.lease_until,0),
		        COALESCE(w.lease_churn_requeues,0), COALESCE(w.last_error,'')
		 FROM fuzz_work_items w
		 JOIN fuzz_campaigns c ON c.id=w.campaign_id
		 WHERE c.status IN ('planned','running')
		   AND `+statusPred+`
		 ORDER BY w.updated_at ASC, w.id ASC
		 LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hits []leaseChurnHit
	for rows.Next() {
		var h leaseChurnHit
		if err := rows.Scan(&h.itemID, &h.campID, &h.crashes, &h.edges, &h.status, &h.attempts, &h.leaseOwner, &h.leaseUntil, &h.requeues, &h.lastError); err != nil {
			return nil, err
		}
		hits = append(hits, h)
	}
	return hits, rows.Err()
}

// requeueOrHoldLeaseChurnItem returns a churned shard to the queue only when the
// row is still the lease this sweep inspected. After enough requeues the shard is
// held instead of marked done, so a poison shard cannot consume the run budget
// and cannot spin forever. The write is fenced to status, attempts, and lease.
func (s *Service) requeueOrHoldLeaseChurnItem(ctx context.Context, h leaseChurnHit, maxAtt int, now int64) (bool, error) {
	if h.lastError == "lease_churn_held" {
		return false, nil
	}
	if h.requeues >= maxAtt {
		res, err := s.DB.ExecContext(ctx,
			`UPDATE fuzz_work_items
			 SET status='pending', attempts=?, lease_owner='', lease_until=0,
			     last_error='lease_churn_held', updated_at=?
			 WHERE id=? AND campaign_id=? AND status=? AND attempts=?
			   AND COALESCE(lease_owner,'')=? AND COALESCE(lease_until,0)=?
			   AND COALESCE(lease_churn_requeues,0)=?`,
			maxAtt, now, h.itemID, h.campID, h.status, h.attempts, h.leaseOwner, h.leaseUntil, h.requeues)
		if err != nil {
			return false, err
		}
		n, _ := res.RowsAffected()
		if n == 1 {
			s.clearEmptyClaimCache()
			return true, nil
		}
		return false, nil
	}
	res, err := s.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items
		 SET status='pending', attempts=0, lease_owner='', lease_until=0,
		     last_error='lease_churn_requeued', lease_churn_requeues=lease_churn_requeues+1, updated_at=?
		 WHERE id=? AND campaign_id=? AND status=? AND attempts=?
		   AND COALESCE(lease_owner,'')=? AND COALESCE(lease_until,0)=?
		   AND COALESCE(lease_churn_requeues,0)=?
		   AND status IN ('pending','leased')`,
		now, h.itemID, h.campID, h.status, h.attempts, h.leaseOwner, h.leaseUntil, h.requeues)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n == 1 {
		s.clearEmptyClaimCache()
		return true, nil
	}
	return false, nil
}

// ForceCompleteStalledNearDoneCampaigns completes leftover shards when a campaign is
// one-or-two runs from budget and has made no progress for stalledNearDoneSec.
// This is the marketplace "31/32 forever / ETA ~1s" failure mode.
func (s *Service) ForceCompleteStalledNearDoneCampaigns(ctx context.Context, now int64, limit int) (int, error) {
	if s == nil || s.DB == nil {
		return 0, nil
	}
	if now <= 0 {
		now = time.Now().Unix()
	}
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	staleSec := stalledNearDoneSec()
	rows, err := s.DB.QueryContext(ctx,
		`SELECT c.id, c.budget_runs,
		        COALESCE((SELECT COUNT(*) FROM fuzz_work_items w WHERE w.campaign_id=c.id AND w.status='done'),0) AS done_n,
		        COALESCE((SELECT MAX(w.updated_at) FROM fuzz_work_items w WHERE w.campaign_id=c.id AND w.status='done'),0) AS last_done
		 FROM fuzz_campaigns c
		 WHERE c.status='running'
		   AND c.budget_runs > 0
		   AND json_extract(c.config_json, '$.pool_distributed') IN (1, 'true', '1')
		 ORDER BY c.created_at ASC
		 LIMIT ?`, limit*4)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	type camp struct {
		id       string
		budget   int
		done     int
		lastDone int64
	}
	var camps []camp
	for rows.Next() {
		var c camp
		if err := rows.Scan(&c.id, &c.budget, &c.done, &c.lastDone); err != nil {
			return 0, err
		}
		remaining := c.budget - c.done
		if remaining < 1 || remaining > 2 {
			continue
		}
		if c.lastDone <= 0 || now-c.lastDone < staleSec {
			continue
		}
		camps = append(camps, c)
		if len(camps) >= limit {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	n := 0
	for _, c := range camps {
		itemRows, err := s.DB.QueryContext(ctx,
			`SELECT id, COALESCE(hunt_proven_crashes,0), COALESCE(hunt_proven_edges,0) FROM fuzz_work_items
			 WHERE campaign_id=? AND status IN ('pending','leased','replay_pending')`, c.id)
		if err != nil {
			return n, err
		}
		type leftover struct {
			id      int64
			crashes int
			edges   int
		}
		var left []leftover
		for itemRows.Next() {
			var L leftover
			if err := itemRows.Scan(&L.id, &L.crashes, &L.edges); err != nil {
				itemRows.Close()
				return n, err
			}
			left = append(left, L)
		}
		itemRows.Close()
		if err := itemRows.Err(); err != nil {
			return n, err
		}
		for _, L := range left {
			crashes := L.crashes
			if crashes <= 0 && peekLeaseProven(c.id, L.id).CrashesOK > 0 {
				crashes = peekLeaseProven(c.id, L.id).CrashesOK
			}
			pass := crashes > 0 || L.edges > 0
			if err := s.forceCompleteWorkItem(ctx, c.id, L.id, pass, "stalled_near_done_force_complete", now); err != nil {
				return n, err
			}
			n++
		}
	}
	return n, nil
}

func (s *Service) forceCompleteWorkItem(ctx context.Context, campaignID string, itemID int64, pass bool, reason string, now int64) error {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "force_complete"
	}
	return s.withCampaignSettle(campaignID, func() error {
		res, err := s.DB.ExecContext(ctx,
			`UPDATE fuzz_work_items
		 SET status='done', attempts=attempts+1, result_ok=?, duration_ms=CASE WHEN duration_ms>0 THEN duration_ms ELSE 0 END,
		     last_error=?, lease_owner='', lease_until=0, updated_at=?
		 WHERE id=? AND campaign_id=? AND status IN ('pending','leased','replay_pending')`,
			boolToInt(pass), reason, now, itemID, campaignID)
		if err != nil {
			return err
		}
		aff, _ := res.RowsAffected()
		if aff == 0 {
			return nil
		}
		// Drop any stale hunt replay row so async workers do not resurrect the shard —
		// but not one that carries a crash signature. Such a row is the pending native
		// confirmation of a real crash and it is what releases the bounty, so failing it
		// here throws away the evidence a moment before it is read, and the bounty
		// refunds instead of paying. The same guard is on the campaign-status path in
		// service.go; this path did not have it, and it is the one that fires on lease
		// churn, which is far more frequent than a campaign ending.
		//
		// Keeping the row cannot resurrect the shard: the submit path only replays an
		// item whose work status is replay_pending, and this item is now done, while the
		// async verifier handles an already-done item explicitly (settle-only, never
		// flipping result_ok).
		if _, err := s.DB.ExecContext(ctx,
			`UPDATE fuzz_hunt_replay_queue SET status='failed', last_error=?, updated_at=?
		 WHERE campaign_id=? AND item_id=? AND status IN ('pending','processing')
		   AND TRIM(COALESCE(worker_trap,'')) = ''`,
			reason, now, campaignID, itemID); err != nil && !strings.Contains(strings.ToLower(err.Error()), "no such table") {
			return err
		}
		// Say when a confirmation is left outstanding, so a bounty that has not paid yet
		// has a reason somebody can read instead of a silence.
		var heldOpen int
		if err := s.DB.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM fuzz_hunt_replay_queue
			  WHERE campaign_id=? AND item_id=? AND status IN ('pending','processing')
			    AND TRIM(COALESCE(worker_trap,'')) <> ''`,
			campaignID, itemID).Scan(&heldOpen); err == nil && heldOpen > 0 {
			log.Printf("poolfuzz: %s item %d of campaign %q kept %d crash verification(s) — bounty settlement depends on them",
				reason, itemID, campaignID, heldOpen)
		}

		var cfgJSON string
		_ = s.DB.QueryRowContext(ctx, `SELECT config_json FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&cfgJSON)
		cfg := parseConfigJSON(cfgJSON)
		// Flush PayRun/PayFinding before campaign Finalize so force-complete does not
		// strand settle outbox rows (audit tip 3415c68 H2: forceComplete→Finalize sans PayRun).
		if s.Settler != nil && escrowEnabled(cfg) {
			if err := s.flushPendingSettles(ctx, campaignID, itemID, cfg); err != nil {
				return fmt.Errorf("poolfuzz: flush settle after %s: %w", reason, err)
			}
		}
		completed, err := s.recomputeProgress(ctx, campaignID, now)
		if err != nil {
			return err
		}
		if completed && s.Settler != nil && escrowEnabled(cfg) {
			// tryFinalizeEscrow skips close while pending/pending_floor intents remain
			// (direct Finalize here previously risked undrainable closed-escrow heads).
			if err := s.tryFinalizeEscrowLocked(ctx, campaignID); err != nil {
				return fmt.Errorf("poolfuzz: finalize after %s: %w", reason, err)
			}
		}
		s.clearEmptyClaimCache()
		return nil
	})
}
