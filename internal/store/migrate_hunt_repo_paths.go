package store

import (
	"database/sql"
	"encoding/json"
	"strings"
)

// huntCoordinatorPathKeys are customer tree locations that must not remain on
// coordinator campaign rows. Values are never logged.
var huntCoordinatorPathKeys = []string{
	"hunt_pin_path",
	"hunt_git_url",
	"hunt_git_ref",
	"hunt_inventory_root",
	"hunt_inventory_path",
	"hunt_source_rel",
	"hunt_diff_left_harness",
	"hunt_diff_right_harness",
	"corpus_dir",
	"hunt_diff_corpus_dir",
	"hunt_target_desc",
	"hunt_hire_source_rel",
	"source_rel",
}

// migrateScrubHuntCoordinatorRepoPaths removes leftover payer path fields from
// Hunt campaign configs written before coordinator register started stripping
// them. Idempotent. Does not print stored values.
func migrateScrubHuntCoordinatorRepoPaths(db *sql.DB) error {
	if db == nil {
		return nil
	}
	var name string
	err := db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name='fuzz_campaigns'`).Scan(&name)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	rows, err := db.Query(`SELECT id, COALESCE(campaign_type,''), COALESCE(config_json,'{}'), COALESCE(summary_json,'{}') FROM fuzz_campaigns`)
	if err != nil {
		return err
	}
	defer rows.Close()

	type row struct {
		id, ctype, cfg, sum string
	}
	var list []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.ctype, &r.cfg, &r.sum); err != nil {
			return err
		}
		list = append(list, r)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, r := range list {
		if !huntCampaignRow(r.ctype, r.cfg) {
			continue
		}
		cfg, cfgChanged, hadPath := scrubHuntPathJSON(r.cfg)
		sum, sumChanged, sumPath := scrubHuntPathJSON(r.sum)
		if sumPath {
			hadPath = true
		}
		if !cfgChanged && !sumChanged {
			continue
		}
		if hadPath {
			cfg = stampPrivateAfterPathScrub(cfg)
		}
		if _, err := db.Exec(`UPDATE fuzz_campaigns SET config_json=?, summary_json=? WHERE id=?`, cfg, sum, r.id); err != nil {
			return err
		}
	}
	return nil
}

func huntCampaignRow(ctype, cfgJSON string) bool {
	if strings.EqualFold(strings.TrimSpace(ctype), "hunt") {
		return true
	}
	return strings.Contains(cfgJSON, `"hunt_package"`) || strings.Contains(cfgJSON, `"campaign_type":"hunt"`)
}

func scrubHuntPathJSON(raw string) (string, bool, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return raw, false, false
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil || m == nil {
		return raw, false, false
	}
	changed := false
	hadPath := false
	for _, key := range huntCoordinatorPathKeys {
		if _, ok := m[key]; ok {
			delete(m, key)
			changed = true
			hadPath = true
		}
	}
	if !changed {
		return raw, false, false
	}
	out, err := json.Marshal(m)
	if err != nil {
		return raw, false, hadPath
	}
	return string(out), true, hadPath
}

func stampPrivateAfterPathScrub(cfgJSON string) string {
	var m map[string]any
	if err := json.Unmarshal([]byte(cfgJSON), &m); err != nil || m == nil {
		return cfgJSON
	}
	m["hunt_private_repo"] = true
	m["public_proof"] = false
	out, err := json.Marshal(m)
	if err != nil {
		return cfgJSON
	}
	return string(out)
}
