package poolfuzz

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"hackme/internal/hunt"
)

// IsCorpusObjectMarker reports whether stored corpus bytes are an @obj: disk marker.
func IsCorpusObjectMarker(b []byte) bool {
	return isCorpusObjMarker(b)
}

// LoadDeliverableCorpus reads unique hydrated inputs for one campaign.
// Missing @obj objects fail closed so callers never export marker text.
func LoadDeliverableCorpus(ctx context.Context, db *sql.DB, campaignID string) ([]hunt.CorpusUnit, bool, error) {
	if db == nil {
		return nil, false, fmt.Errorf("poolfuzz: no database")
	}
	campaignID = strings.TrimSpace(campaignID)
	if campaignID == "" {
		return nil, false, fmt.Errorf("poolfuzz: campaign id required")
	}
	rows, err := db.QueryContext(ctx,
		`SELECT input_bytes, is_crash FROM fuzz_pool_corpus WHERE campaign_id=? ORDER BY is_crash DESC, energy DESC, last_seen_at DESC LIMIT ?`,
		campaignID, hunt.DeliverableCorpusScanLimit)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var raw []hunt.CorpusUnit
	scanned := 0
	for rows.Next() {
		scanned++
		var b []byte
		var crash int
		if err := rows.Scan(&b, &crash); err != nil {
			return nil, false, err
		}
		hydrated, herr := HydrateCorpusBytes(b)
		if herr != nil {
			return nil, false, herr
		}
		if IsCorpusObjectMarker(hydrated) {
			return nil, false, fmt.Errorf("poolfuzz corpus object: marker leaked for campaign %s", campaignID)
		}
		if len(hydrated) == 0 {
			continue
		}
		raw = append(raw, hunt.CorpusUnit{Bytes: append([]byte(nil), hydrated...), Crash: crash != 0})
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	units, truncated := hunt.UniqueCorpusUnits(raw)
	if scanned >= hunt.DeliverableCorpusScanLimit {
		truncated = true
	}
	return units, truncated, nil
}

// CampaignDeliverableConfig loads campaign type and config for a coverage re-check.
func (s *Service) CampaignDeliverableConfig(ctx context.Context, campaignID string) (campaignType string, cfg map[string]any, err error) {
	if s == nil || s.DB == nil {
		return "", nil, fmt.Errorf("poolfuzz: no database")
	}
	campaignID = strings.TrimSpace(campaignID)
	if campaignID == "" {
		return "", nil, fmt.Errorf("poolfuzz: campaign id required")
	}
	var cfgJSON string
	err = s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(campaign_type,''), COALESCE(config_json,'{}') FROM fuzz_campaigns WHERE id=?`,
		campaignID).Scan(&campaignType, &cfgJSON)
	if err != nil {
		return "", nil, err
	}
	return campaignType, parseConfigJSON(cfgJSON), nil
}
