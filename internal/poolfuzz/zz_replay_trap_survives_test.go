package poolfuzz

import (
	"context"
	"path/filepath"
	"testing"

	"hackme/internal/store"
)

// Completing a campaign used to fail every pending replay row, including the
// ones holding a crash signature — the pending native confirmation that
// releases the bounty. A short campaign could then find a real bug, record the
// finding, and still refund the bounty, because the evidence was discarded a
// moment before it was read.
func TestCompletingCampaignKeepsCrashVerifications(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx,
		`INSERT INTO fuzz_campaigns (id, campaign_type, status, title, budget_runs, budget_seconds, created_at)
		 VALUES ('camp-x','hunt','running','t',10,600,1)`); err != nil {
		t.Fatal(err)
	}
	// One routine row, one holding a crash signature.
	if _, err := db.ExecContext(ctx,
		`INSERT INTO fuzz_hunt_replay_queue (campaign_id,item_id,worker_id,miner_address,input_n,worker_check_result,worker_trap,status,created_at,updated_at)
		 VALUES ('camp-x',1,'w1','HMC-1',1,0,'','pending',1,1),
		        ('camp-x',2,'w2','HMC-2',2,1,'hunt_crash:stack-buffer-overflow pc=+0x1','pending',1,1)`); err != nil {
		t.Fatal(err)
	}

	s := &Service{DB: db}
	if err := s.SetCampaignStatus(ctx, "camp-x", "completed"); err != nil {
		t.Fatal(err)
	}

	var routine, crash string
	if err := db.QueryRowContext(ctx, `SELECT status FROM fuzz_hunt_replay_queue WHERE item_id=1`).Scan(&routine); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT status FROM fuzz_hunt_replay_queue WHERE item_id=2`).Scan(&crash); err != nil {
		t.Fatal(err)
	}
	if routine != "failed" {
		t.Fatalf("routine replay status = %q, want failed — nothing to verify after the campaign ends", routine)
	}
	if crash != "pending" {
		t.Fatalf("crash verification status = %q, want pending — this row is what pays the bounty", crash)
	}
}
