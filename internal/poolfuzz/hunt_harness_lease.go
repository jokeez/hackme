package poolfuzz

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"hackme/internal/hunt"
)

// LeaseBoundHarnessFetchURL stamps campaign, worker, and item onto a coordinator
// harness path so a worker that follows the claim URL proves its active lease.
func LeaseBoundHarnessFetchURL(fetchURL, campaignID, workerID string, itemID int64) string {
	fetchURL = strings.TrimSpace(fetchURL)
	campaignID = strings.TrimSpace(campaignID)
	workerID = strings.TrimSpace(workerID)
	if fetchURL == "" || campaignID == "" || workerID == "" || itemID <= 0 {
		return fetchURL
	}
	u, err := url.Parse(fetchURL)
	if err != nil {
		return fetchURL
	}
	q := u.Query()
	q.Set("campaign_id", campaignID)
	q.Set("worker_id", workerID)
	q.Set("item_id", strconv.FormatInt(itemID, 10))
	u.RawQuery = q.Encode()
	return u.String()
}

func validHuntLeaseCampaignID(id string) bool {
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 128 {
		return false
	}
	if strings.Contains(id, "/") || strings.Contains(id, "\\") || strings.Contains(id, "..") {
		return false
	}
	for _, c := range id {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '-', c == '_', c == '.', c == ':':
		default:
			return false
		}
	}
	return true
}

func huntHarnessHashMatchesCampaign(cfg map[string]any, hash string) bool {
	hash = strings.ToLower(strings.TrimSpace(hash))
	if hash == "" || cfg == nil {
		return false
	}
	asan := strings.ToLower(strings.TrimSpace(jsonString(cfg["harness_hash"])))
	if asan != "" && asan == hash {
		return true
	}
	cov := strings.ToLower(strings.TrimSpace(jsonString(cfg["coverage_harness_hash"])))
	if cov != "" && cov == hash {
		return true
	}
	if asan != "" && strings.ToLower(hunt.CoverageHarnessHash(asan)) == hash {
		return true
	}
	return false
}

// WorkerMayFetchHuntHarness is true only when workerID holds an unexpired lease
// on campaignID (and itemID when set) and hash is that campaign's published
// ASAN or coverage harness. Missing lease, wrong hash, or expiry fail closed.
func (s *Service) WorkerMayFetchHuntHarness(ctx context.Context, workerID, campaignID string, itemID int64, hash string, now int64) (bool, error) {
	if s == nil || s.DB == nil {
		return false, fmt.Errorf("poolfuzz: no database")
	}
	workerID = strings.TrimSpace(workerID)
	campaignID = strings.TrimSpace(campaignID)
	hash = strings.TrimSpace(hash)
	if workerID == "" || itemID <= 0 || !validHuntLeaseCampaignID(campaignID) || !hunt.ValidHarnessHash(hash) {
		return false, nil
	}
	if now <= 0 {
		return false, nil
	}
	var cfgJSON string
	if err := s.DB.QueryRowContext(ctx, `SELECT COALESCE(config_json,'{}') FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&cfgJSON); err != nil {
		return false, nil
	}
	cfg := parseConfigJSON(cfgJSON)
	if !huntHarnessHashMatchesCampaign(cfg, hash) {
		return false, nil
	}
	var owner, status string
	var until int64
	err := s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(lease_owner,''), COALESCE(status,''), COALESCE(lease_until,0)
		 FROM fuzz_work_items WHERE campaign_id=? AND id=?`,
		campaignID, itemID).Scan(&owner, &status, &until)
	if err != nil {
		return false, nil
	}
	if status != "leased" || owner != workerID || until < now {
		return false, nil
	}
	return true, nil
}
