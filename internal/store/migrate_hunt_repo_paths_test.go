package store

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestScrubHuntCoordinatorRepoPaths(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "scrub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := `{
		"campaign_type":"hunt",
		"hunt_package":"hunt_lite",
		"hunt_source":"inventory",
		"hunt_pin_path":"/var/lib/hackme/hunt-repos/secret-customer",
		"hunt_git_url":"https://git.example.invalid/customer/private.git",
		"hunt_inventory_root":"/var/lib/hackme/hunt-repos/secret-customer",
		"hunt_source_rel":"fuzz/secret_target.c",
		"hunt_target_desc":"secret parser path /var/lib/customer",
		"harness_hash":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	}`
	if _, err := db.Exec(`INSERT INTO fuzz_campaigns
		(id, campaign_type, status, title, description, owner_ref, task_id, target_ref, budget_runs, budget_seconds, config_json, summary_json, created_at, started_at, completed_at)
		VALUES ('camp-scrub-paths', 'hunt', 'running', 'old', '', '', '', '', 8, 0, ?, '{}', 1, 1, 0)`, cfg); err != nil {
		t.Fatal(err)
	}
	if err := migrateScrubHuntCoordinatorRepoPaths(db); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := db.QueryRow(`SELECT config_json FROM fuzz_campaigns WHERE id='camp-scrub-paths'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"hunt_pin_path", "hunt_git_url", "hunt_inventory_root", "hunt_source_rel", "hunt_target_desc", "secret-customer", "secret_target", "git.example.invalid"} {
		if strings.Contains(stored, leak) {
			t.Fatalf("scrub left a coordinator path field")
		}
	}
	if !strings.Contains(stored, `"hunt_private_repo":true`) && !strings.Contains(stored, `"hunt_private_repo": true`) {
		t.Fatalf("scrubbed private hunt was not stamped payer-only")
	}
	if err := migrateScrubHuntCoordinatorRepoPaths(db); err != nil {
		t.Fatal(err)
	}
}
