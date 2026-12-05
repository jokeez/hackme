package main

import (
	"context"
	"path/filepath"
	"testing"

	"hackme/internal/store"
)

// fuzz_runtime_samples had zero rows across 1165 campaigns: the only writer sat
// behind fuzzAutoRunnerTick, which drops any campaign with auto_runner="0" — set
// on every pool_distributed campaign. So the pool could not say how much work it
// had done. These pin that a pool campaign now leaves a trail, and that a quiet
// one does not flood the table.
func TestPoolRuntimeSampleRecordsProgress(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "chain.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx,
		`INSERT INTO fuzz_campaigns (id, campaign_type, status, title, budget_runs, budget_seconds, created_at)
		 VALUES ('camp-1','hunt','running','t',100,3600,1)`); err != nil {
		t.Fatal(err)
	}
	a := &app{db: db}

	count := func() int {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_runtime_samples WHERE campaign_id='camp-1'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// First sample is the baseline every later rate is measured from.
	a.recordPoolRuntimeSample(ctx, "camp-1", "running", coordinatorPoolCampaign{RunsDone: 10}, 1000)
	if got := count(); got != 1 {
		t.Fatalf("first sample: got %d rows, want 1", got)
	}

	// Progress moved: record it.
	a.recordPoolRuntimeSample(ctx, "camp-1", "running", coordinatorPoolCampaign{RunsDone: 25, Findings: 1}, 1060)
	if got := count(); got != 2 {
		t.Fatalf("after progress: got %d rows, want 2", got)
	}

	// Nothing moved: a campaign polled every minute must not fill the table and
	// push real history past the retention cap.
	for i := 0; i < 5; i++ {
		a.recordPoolRuntimeSample(ctx, "camp-1", "running", coordinatorPoolCampaign{RunsDone: 25, Findings: 1}, int64(1120+i*60))
	}
	if got := count(); got != 2 {
		t.Fatalf("quiet campaign: got %d rows, want 2", got)
	}

	// A status change is worth a row even with no new runs — it is how a
	// completion is visible in the series.
	a.recordPoolRuntimeSample(ctx, "camp-1", "completed", coordinatorPoolCampaign{RunsDone: 25, Findings: 1}, 1500)
	if got := count(); got != 3 {
		t.Fatalf("status change: got %d rows, want 3", got)
	}

	// 15 was never recorded, so only the stale guard can refuse it - a duplicate
	// check would let it through. A slow poll can return a counter lower than one
	// already stored: inserting
	// it would make the difference between consecutive rows negative, i.e. a
	// throughput that went backwards in the table meant to measure throughput.
	a.recordPoolRuntimeSample(ctx, "camp-1", "running", coordinatorPoolCampaign{RunsDone: 15}, 1600)
	if got := count(); got != 3 {
		t.Fatalf("stale counter must be refused: got %d rows, want 3", got)
	}

	// Forward progress after that still records.
	a.recordPoolRuntimeSample(ctx, "camp-1", "completed", coordinatorPoolCampaign{RunsDone: 40}, 1700)
	if got := count(); got != 4 {
		t.Fatalf("after real progress: got %d rows, want 4", got)
	}

	// The series must never step backwards.
	rows, err := db.QueryContext(ctx,
		`SELECT runs_done FROM fuzz_runtime_samples WHERE campaign_id='camp-1' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	prev := int64(-1)
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		if v < prev {
			t.Fatalf("runs_done went backwards: %d after %d", v, prev)
		}
		prev = v
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	var runs int64
	var status string
	if err := db.QueryRowContext(ctx,
		`SELECT runs_done, status FROM fuzz_runtime_samples WHERE campaign_id='camp-1' ORDER BY id DESC LIMIT 1`).
		Scan(&runs, &status); err != nil {
		t.Fatal(err)
	}
	if runs != 40 || status != "completed" {
		t.Fatalf("last sample runs=%d status=%s, want 40/completed", runs, status)
	}
}
