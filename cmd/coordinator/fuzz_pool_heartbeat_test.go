package main

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hackme/internal/store"
)

// insertSettledShard writes one settled shard the way the settle path leaves it.
// fuzz_work_items.input_n is NOT NULL and unique per campaign, created_at is NOT NULL,
// and the row references a campaign — so the helper creates the parent too.
func insertSettledShard(t *testing.T, db *sql.DB, camp string, n, edges, seeds, crashes int, updated int64) {
	t.Helper()
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `
		INSERT OR IGNORE INTO fuzz_campaigns (id, campaign_type, status, created_at)
		VALUES (?, 'hunt', 'running', ?)`, camp, updated); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO fuzz_work_items
		  (campaign_id, input_n, status, created_at, updated_at,
		   hunt_proven_edges, hunt_proven_seeds, hunt_proven_crashes)
		VALUES (?, ?, 'done', ?, ?, ?, ?, ?)`,
		camp, n, updated, updated, edges, seeds, crashes); err != nil {
		t.Fatal(err)
	}
}

func TestCollectPoolHeartbeatCountsZeroEdgeShards(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "hb.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	now := time.Now().Unix()
	since := now - 60

	// A saturated campaign: real seed work, no new coverage, so every shard pays floor.
	for i := 0; i < 8; i++ {
		insertSettledShard(t, db, "camp-floor", i, 0, 70, 0, now)
	}
	// A healthy one, with a single floor shard of its own: the zero-edge count is a
	// property of shards, not of campaigns, and must not round a mixed campaign either way.
	insertSettledShard(t, db, "camp-live", 1, 4, 20, 1, now)
	insertSettledShard(t, db, "camp-live", 2, 2, 15, 0, now)
	insertSettledShard(t, db, "camp-live", 3, 0, 10, 0, now)

	hb, err := collectPoolHeartbeat(ctx, db, since)
	if err != nil {
		t.Fatal(err)
	}
	if hb.shards != 11 {
		t.Fatalf("shards = %d, want 11", hb.shards)
	}
	if hb.floorRisk != 9 { // 8 from camp-floor + the one 0-edge camp-live shard
		t.Fatalf("zero-edge shards = %d, want 9", hb.floorRisk)
	}
	if hb.edges != 6 || hb.seeds != 605 || hb.crashes != 1 {
		t.Fatalf("edges/seeds/crashes = %d/%d/%d, want 6/605/1", hb.edges, hb.seeds, hb.crashes)
	}
	// The worst campaign must be named, not averaged away: camp-floor is 8/8 against
	// camp-live's 1/3.
	if hb.topCamp != "camp-floor" || hb.topShards != 8 || hb.topFloor != 8 {
		t.Fatalf("top floor campaign = %q %d/%d, want camp-floor 8/8", hb.topCamp, hb.topFloor, hb.topShards)
	}
}

// The regression this exists for: crashes confirmed and paid, no finding recorded.
func TestCollectPoolHeartbeatSeesCrashesWithoutFindings(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "hb2.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	now := time.Now().Unix()

	insertSettledShard(t, db, "camp-gpslib", 1, 3, 40, 269, now)
	hb, err := collectPoolHeartbeat(ctx, db, now-60)
	if err != nil {
		t.Fatal(err)
	}
	if hb.crashes != 269 {
		t.Fatalf("crashes = %d, want 269", hb.crashes)
	}
	if hb.findings != 0 {
		t.Fatalf("findings = %d, want 0 (the table is empty)", hb.findings)
	}
}

// Shards settled before the window must not be counted: the heartbeat reports an
// interval, and a cumulative count would make a dead fleet look busy forever.
func TestCollectPoolHeartbeatIgnoresOlderShards(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "hb3.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	now := time.Now().Unix()

	insertSettledShard(t, db, "camp-old", 1, 9, 99, 9, now-7200)
	hb, err := collectPoolHeartbeat(ctx, db, now-600)
	if err != nil {
		t.Fatal(err)
	}
	if hb.shards != 0 || hb.edges != 0 {
		t.Fatalf("shards/edges = %d/%d, want 0/0 for a shard outside the window", hb.shards, hb.edges)
	}
}

func TestPoolHeartbeatIntervalClamps(t *testing.T) {
	cases := []struct {
		env  string
		want time.Duration
	}{
		{"", heartbeatDefaultSec * time.Second},
		{"not-a-number", heartbeatDefaultSec * time.Second},
		{"0", 0},
		{"5", 60 * time.Second},       // clamped up
		{"99999", 3600 * time.Second}, // clamped down
		{"900", 900 * time.Second},
	}
	for _, c := range cases {
		if c.env == "" {
			os.Unsetenv("HACKME_POOL_HEARTBEAT_SEC")
		} else {
			os.Setenv("HACKME_POOL_HEARTBEAT_SEC", c.env)
		}
		if got := poolHeartbeatInterval(); got != c.want {
			t.Fatalf("HACKME_POOL_HEARTBEAT_SEC=%q → %s, want %s", c.env, got, c.want)
		}
	}
	os.Unsetenv("HACKME_POOL_HEARTBEAT_SEC")
}
