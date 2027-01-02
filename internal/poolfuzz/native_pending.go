package poolfuzz

import (
	"context"
	"strings"

	"hackme/internal/fuzznative"
)

// reconcileNativePendingStamps clears native_pending when native repro is no
// longer an open bounty gate: rejected/skipped/failed jobs, ineligible findings,
// cancelled campaigns, or a campaign whose finding bounty is already applied.
func (s *Service) reconcileNativePendingStamps(ctx context.Context) error {
	if s == nil || s.DB == nil {
		return nil
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT DISTINCT campaign_id FROM fuzz_work_items WHERE settle_finding_status='native_pending'`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var camps []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		camps = append(camps, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, campaignID := range camps {
		if err := s.reconcileCampaignNativePending(ctx, campaignID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) reconcileCampaignNativePending(ctx context.Context, campaignID string) error {
	campaignID = strings.TrimSpace(campaignID)
	if campaignID == "" {
		return nil
	}
	var campStatus, cfgJSON string
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(status,''), COALESCE(config_json,'{}') FROM fuzz_campaigns WHERE id=?`,
		campaignID).Scan(&campStatus, &cfgJSON); err != nil {
		return err
	}
	campStatus = strings.ToLower(strings.TrimSpace(campStatus))
	cfg := parseConfigJSON(cfgJSON)
	if campStatus == "cancelled" {
		// Cancel stops native repro. Leftover pending/running queue rows and
		// native_pending stamps are no longer a bounty gate, and they must not
		// keep unused escrow locked after the customer cancels.
		_, err := s.DB.ExecContext(ctx,
			`UPDATE fuzz_work_items SET settle_finding_status=''
			 WHERE campaign_id=? AND settle_finding_status='native_pending'`,
			campaignID)
		return err
	}

	var paidFinding int
	_ = s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM fuzz_settle_outbox WHERE campaign_id=? AND kind='finding' AND status='applied'`,
		campaignID).Scan(&paidFinding)

	fRows, err := s.DB.QueryContext(ctx,
		`SELECT f.id, f.severity, f.detail_json, COALESCE(n.status,'')
		 FROM fuzz_findings f
		 LEFT JOIN fuzz_native_queue n ON n.finding_id = f.id
		 WHERE f.campaign_id=?`, campaignID)
	if err != nil {
		return err
	}
	defer fRows.Close()

	openItems := map[int64]bool{}
	clearItems := map[int64]bool{}
	for fRows.Next() {
		var findingID, severity, detail, nativeSt string
		if err := fRows.Scan(&findingID, &severity, &detail, &nativeSt); err != nil {
			return err
		}
		itemID := workItemIDFromFinding(campaignID, findingID, detail)
		if itemID <= 0 {
			continue
		}
		nativeSt = strings.ToLower(strings.TrimSpace(nativeSt))
		openNative := nativeSt == "pending" || nativeSt == "running" || nativeSt == ""
		eligible, _ := fuzznative.IsFindingNativeEligibleForBounty(ctx, s.DB, findingID)
		keep := openNative || (eligible && huntBountyEligible(cfg, severity) && paidFinding == 0 && campStatus != "cancelled")
		if keep {
			openItems[itemID] = true
			continue
		}
		clearItems[itemID] = true
	}
	if err := fRows.Err(); err != nil {
		return err
	}
	for itemID := range clearItems {
		if openItems[itemID] {
			continue
		}
		if _, err := s.DB.ExecContext(ctx,
			`UPDATE fuzz_work_items SET settle_finding_status=''
			 WHERE campaign_id=? AND id=? AND settle_finding_status='native_pending'`,
			campaignID, itemID); err != nil {
			return err
		}
	}
	return nil
}
