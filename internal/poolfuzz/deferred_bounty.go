package poolfuzz

import (
	"context"
	"encoding/json"
	"strings"

	"hackme/internal/fuzzengine"
	"hackme/internal/fuzznative"
)

// flushDeferredBounties pays the first native-confirmed qualifying finding per campaign
// when bounty_requires_native blocked payout at submit time.
func (s *Service) flushDeferredBounties(ctx context.Context) error {
	if s == nil || s.DB == nil || s.Settler == nil {
		return nil
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT f.id, f.campaign_id, f.severity, f.detail_json
		 FROM fuzz_findings f
		 INNER JOIN fuzz_native_queue n ON n.finding_id = f.id
		   AND n.status IN ('confirmed', 'native_crash')
		 WHERE lower(f.severity) IN ('medium', 'high', 'critical')
		   AND NOT EXISTS (
		     SELECT 1 FROM fuzz_settle_outbox o
		     WHERE o.campaign_id = f.campaign_id AND o.kind = 'finding' AND o.status = 'applied'
		   )
		 ORDER BY f.created_at ASC
		 LIMIT 20`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var findingID, campaignID, severity, detailJSON string
		if err := rows.Scan(&findingID, &campaignID, &severity, &detailJSON); err != nil {
			return err
		}
		cfg, err := s.CampaignConfig(ctx, campaignID)
		if err != nil || cfg == nil || !escrowEnabled(cfg) {
			continue
		}
		// Same gate as PayRun enqueue: cancelled = admin kill, do not create undrainable
		// heads / pay escrow after origin close.
		if !s.campaignAcceptsSettle(ctx, campaignID) {
			continue
		}
		if fuzzengine.BountyRequiresNative(cfg) {
			ok, err := fuzznative.IsFindingNativeEligibleForBounty(ctx, s.DB, findingID)
			if err != nil || !ok {
				continue
			}
		}
		if !huntBountyEligible(cfg, severity) {
			continue
		}
		if strings.Contains(detailJSON, `"is_canary":true`) || strings.Contains(detailJSON, `"is_canary": true`) {
			continue
		}
		miner, itemID := minerAndItemFromFindingDetail(detailJSON)
		if itemID > 0 {
			canary, canaryErr := s.workItemIsCanary(ctx, campaignID, itemID)
			if canaryErr != nil || canary {
				continue
			}
		}
		if miner == "" {
			// Only the work item that produced this finding — never another finding's miner.
			miner = s.workItemMinerAddress(ctx, campaignID, itemID)
		}
		if miner == "" {
			continue
		}
		err = s.withCampaignSettle(campaignID, func() error {
			// Re-check under the settle lock: cancel can land between the outer gate and PayFinding.
			if !s.campaignAcceptsSettle(ctx, campaignID) {
				return nil
			}
			if itemID > 0 {
				_, _ = s.DB.ExecContext(ctx,
					`UPDATE fuzz_work_items
					 SET settle_finding_status='pending', settle_finding_severity=?,
					     miner_address=CASE WHEN miner_address='' THEN ? ELSE miner_address END
					 WHERE campaign_id=? AND id=? AND settle_finding_status IN ('','native_pending')`,
					strings.TrimSpace(severity), miner, campaignID, itemID)
				return s.flushPendingSettles(ctx, campaignID, itemID, cfg)
			}
			_, err := s.Settler.PayFinding(ctx, campaignID, miner, severity, 0, 0)
			return err
		})
		if err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "already paid") {
				continue
			}
			return err
		}
	}
	return rows.Err()
}

func minerAndItemFromFindingDetail(detailJSON string) (miner string, itemID int64) {
	var m map[string]any
	if json.Unmarshal([]byte(strings.TrimSpace(detailJSON)), &m) != nil {
		return "", 0
	}
	if addr, ok := m["miner_address"].(string); ok {
		miner = strings.TrimSpace(addr)
	}
	if miner == "" {
		if workerID, ok := m["worker_id"].(string); ok {
			miner = resolveWorkerPayoutAddress(workerID)
		}
	}
	switch x := m["item_id"].(type) {
	case float64:
		itemID = int64(x)
	case int64:
		itemID = x
	case int:
		itemID = int64(x)
	}
	return miner, itemID
}

// findingMinerAddress is used by settle replay and deferred bounty flush.
// workItemMinerAddress is the payout address recorded on the work item that produced a finding.
// The old fallback took the newest finding of the campaign, so a bounty for a finding without a
// miner in its detail went to whoever reported last (audit: bounty to the wrong finder).
func (s *Service) workItemMinerAddress(ctx context.Context, campaignID string, itemID int64) string {
	if itemID <= 0 {
		return ""
	}
	var addr string
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(miner_address,'') FROM fuzz_work_items WHERE campaign_id=? AND id=?`, campaignID, itemID).Scan(&addr); err != nil {
		return ""
	}
	addr = strings.TrimSpace(addr)
	if validPoolMinerAddress(addr) {
		return addr
	}
	return ""
}
