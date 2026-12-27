package fuzznative

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"hackme/internal/store"
)

func TestEvalReproDupInputsConfirmed(t *testing.T) {
	// duplicate byte at positions 0 and 1
	input := []byte{0x42, 0x42, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06}
	res := EvalRepro("bitcoin", "bitcoin_tx_dup_inputs", input, nil)
	if res.Status != StatusConfirmed {
		t.Fatalf("expected confirmed, got %s note=%s", res.Status, res.Note)
	}
}

func TestEvalReproDupInputsRejected(t *testing.T) {
	input := []byte{1, 2, 3, 4, 5, 6, 7, 8}
	res := EvalRepro("bitcoin", "bitcoin_tx_dup_inputs", input, nil)
	if res.Status != StatusRejected {
		t.Fatalf("expected rejected, got %s", res.Status)
	}
}

func TestNativeQueueAndProcess(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(dir + "/fuzz.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	input := []byte{0x42, 0x42, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06}
	sha := "abc123"
	if _, err := db.ExecContext(ctx, `INSERT INTO fuzz_campaigns(id, campaign_type, status, title, created_at) VALUES ('camp-1','property','running','t',1)`); err != nil {
		t.Fatal(err)
	}
	if err := QueueJob(ctx, db, "finding-test-1", "camp-1", sha, input, "bitcoin", "bitcoin_tx_dup_inputs", 100); err != nil {
		t.Fatal(err)
	}
	n, err := ProcessPending(ctx, db, nil, 5)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("processed %d", n)
	}
	ok, err := IsFindingNativeConfirmed(ctx, db, "finding-test-1")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("expected native confirmed")
	}
}

func TestProcessPendingSkipsTerminalCampaignJobs(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(dir + "/fuzz-term.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `INSERT INTO fuzz_campaigns(id, campaign_type, status, title, created_at) VALUES ('camp-done','property','completed','t',1)`); err != nil {
		t.Fatal(err)
	}
	input := []byte{0x42, 0x42, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06}
	if err := QueueJob(ctx, db, "finding-term-1", "camp-done", "abc123", input, "bitcoin", "bitcoin_tx_dup_inputs", 100); err != nil {
		t.Fatal(err)
	}
	n, err := ProcessPending(ctx, db, nil, 5)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("processed %d terminal-campaign jobs, want 0", n)
	}
	var st string
	if err := db.QueryRowContext(ctx, `SELECT status FROM fuzz_native_queue WHERE finding_id=?`, "finding-term-1").Scan(&st); err != nil {
		t.Fatal(err)
	}
	if st != "pending" {
		t.Fatalf("terminal leftover status=%q, want pending (ignored, not rewritten)", st)
	}
}

func TestProcessPendingDrainsLiveJobsBesideTerminalLeftovers(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(dir + "/fuzz-live.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `INSERT INTO fuzz_campaigns(id, campaign_type, status, title, created_at) VALUES
		('camp-done','property','completed','done',1),
		('camp-live','property','running','live',2)`); err != nil {
		t.Fatal(err)
	}
	dup := []byte{0x42, 0x42, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06}
	for i := 0; i < 40; i++ {
		fid := fmt.Sprintf("finding-term-%d", i)
		if err := QueueJob(ctx, db, fid, "camp-done", "abc123", dup, "bitcoin", "bitcoin_tx_dup_inputs", int64(100+i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := QueueJob(ctx, db, "finding-live-1", "camp-live", "abc123", dup, "bitcoin", "bitcoin_tx_dup_inputs", 200); err != nil {
		t.Fatal(err)
	}
	n, err := ProcessPending(ctx, db, nil, 5)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("processed %d, want 1 live job", n)
	}
	ok, err := IsFindingNativeConfirmed(ctx, db, "finding-live-1")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("live pending job was not processed")
	}
	var leftover int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_native_queue WHERE campaign_id='camp-done' AND status='pending'`).Scan(&leftover); err != nil {
		t.Fatal(err)
	}
	if leftover != 40 {
		t.Fatalf("terminal leftovers rewritten: pending=%d want 40", leftover)
	}
}

func TestProcessPendingStopsWhenCampaignBecomesTerminal(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(dir + "/fuzz-flip.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `INSERT INTO fuzz_campaigns(id, campaign_type, status, title, created_at) VALUES ('camp-flip','property','running','t',1)`); err != nil {
		t.Fatal(err)
	}
	input := []byte{0x42, 0x42, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06}
	if err := QueueJob(ctx, db, "finding-flip-1", "camp-flip", "abc123", input, "bitcoin", "bitcoin_tx_dup_inputs", 100); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE fuzz_campaigns SET status='cancelled' WHERE id='camp-flip'`); err != nil {
		t.Fatal(err)
	}
	n, err := ProcessPending(ctx, db, nil, 5)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("processed %d jobs after campaign became terminal, want 0", n)
	}
	var st string
	if err := db.QueryRowContext(ctx, `SELECT status FROM fuzz_native_queue WHERE finding_id=?`, "finding-flip-1").Scan(&st); err != nil {
		t.Fatal(err)
	}
	if st != "pending" {
		t.Fatalf("status=%q, want pending after campaign became terminal", st)
	}
}

func TestPendingLiveNativeQueryPlanJoinsCampaigns(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(dir + "/fuzz-plan.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `INSERT INTO fuzz_campaigns(id, campaign_type, status, title, created_at) VALUES
		('camp-done','property','completed','done',1),
		('camp-live','property','running','live',2)`); err != nil {
		t.Fatal(err)
	}
	dup := []byte{0x42, 0x42, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06}
	for i := 0; i < 80; i++ {
		fid := fmt.Sprintf("finding-plan-%d", i)
		if err := QueueJob(ctx, db, fid, "camp-done", "abc123", dup, "bitcoin", "bitcoin_tx_dup_inputs", int64(100+i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := QueueJob(ctx, db, "finding-plan-live", "camp-live", "abc123", dup, "bitcoin", "bitcoin_tx_dup_inputs", 300); err != nil {
		t.Fatal(err)
	}

	assertPlan := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		rows, err := db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+sql, args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var plan []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		joined := strings.Join(plan, " | ")
		if !strings.Contains(joined, "idx_fuzz_native_queue_campaign_status") {
			t.Fatalf("drain plan does not use campaign_id index: %s", joined)
		}
		if strings.Contains(joined, "idx_fuzz_native_queue_status") {
			t.Fatalf("drain plan still walks pending status index: %s", joined)
		}
	}
	assertPlan(t, pendingLiveNativeCountSQL)
	assertPlan(t, pendingLiveNativeSelectSQL, 5)

	var pendingLive int
	if err := db.QueryRowContext(ctx, pendingLiveNativeCountSQL).Scan(&pendingLive); err != nil {
		t.Fatal(err)
	}
	if pendingLive != 1 {
		t.Fatalf("live pending count=%d want 1", pendingLive)
	}
	var leftover int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_native_queue WHERE status='pending'`).Scan(&leftover); err != nil {
		t.Fatal(err)
	}
	if leftover != 81 {
		t.Fatalf("query rewrote leftover rows: pending=%d want 81", leftover)
	}
}
