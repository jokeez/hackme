package poolfuzz

import (
	"context"
	"encoding/json"
	"strconv"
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
		itemID := workItemIDFromFinding(campaignID, findingID, detailJSON)
		if itemID <= 0 {
			continue
		}
		canary, canaryErr := s.workItemIsCanary(ctx, campaignID, itemID)
		if canaryErr != nil || canary {
			continue
		}
		miner, _ := minerAndItemFromFindingDetail(detailJSON)
		itemMiner := s.workItemMinerAddress(ctx, campaignID, itemID)
		if itemMiner != "" {
			if miner != "" && miner != itemMiner {
				continue
			}
			miner = itemMiner
		}
		if miner == "" {
			continue
		}
		err = s.withCampaignSettle(campaignID, func() error {
			// Re-check under the settle lock: cancel can land between the outer gate and PayFinding.
			if !s.campaignAcceptsSettle(ctx, campaignID) {
				return nil
			}
			_, _ = s.DB.ExecContext(ctx,
				`UPDATE fuzz_work_items
				 SET settle_finding_status='pending', settle_finding_severity=?,
				     miner_address=CASE WHEN miner_address='' THEN ? ELSE miner_address END
				 WHERE campaign_id=? AND id=? AND settle_finding_status IN ('','native_pending')`,
				strings.TrimSpace(severity), miner, campaignID, itemID)
			return s.flushPendingSettles(ctx, campaignID, itemID, cfg)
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
	itemID = jsonInt64(m["work_item_id"])
	if itemID <= 0 {
		// Legacy rows stored the pool work-item id in item_id. Production findings
		// now carry work_item_id; WasmCheckInputParts item_id must not be used
		// when work_item_id is present.
		if jsonInt64(m["work_item_id"]) <= 0 {
			itemID = jsonInt64(m["item_id"])
		}
	}
	return miner, itemID
}

func jsonInt64(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case int64:
		return x
	case int:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	default:
		return 0
	}
}

// workItemIDFromFinding resolves the pool shard that produced a finding.
// detail.item_id is the WasmCheckInputParts field and must not select a work item.
func workItemIDFromFinding(campaignID, findingID, detailJSON string) int64 {
	campaignID = strings.TrimSpace(campaignID)
	findingID = strings.TrimSpace(findingID)
	var m map[string]any
	if json.Unmarshal([]byte(strings.TrimSpace(detailJSON)), &m) == nil {
		if id := jsonInt64(m["work_item_id"]); id > 0 {
			return id
		}
	}
	prefix := "finding-pool-" + campaignID + "-"
	if campaignID != "" && strings.HasPrefix(findingID, prefix) {
		rest := strings.TrimPrefix(findingID, prefix)
		itemPart, _, ok := strings.Cut(rest, "-")
		if ok {
			if id, err := strconv.ParseInt(itemPart, 10, 64); err == nil && id > 0 {
				return id
			}
		}
	}
	_, itemID := minerAndItemFromFindingDetail(detailJSON)
	return itemID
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
