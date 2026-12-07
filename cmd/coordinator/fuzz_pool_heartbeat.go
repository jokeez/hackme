package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"hackme/internal/poolfuzz"
)

// The pool fuzz heartbeat exists because this coordinator was silent.
//
// Two defects lived in production for about a month each, and neither produced a single
// log line. The first: no campaign could resolve an AFL-instrumented harness, so every
// shard proved zero edges and settled at the floor — the customer paid the package rate
// for coverage work that was never measured, and the miner was paid a tenth of it. The
// second: confirmed non-crash sanitizer findings were replayed, paid for, and then
// dropped without a row, an artifact or a repro command. Both were found by hand, by
// reading SQLite over SSH and noticing a column of zeroes. The unit test suite stayed
// green throughout, because both failures were in what the code *declined* to do.
//
// So this logs the few numbers whose shape gives those failures away: what fraction of
// settled shards proved no edges (a campaign stuck at the floor reads as 100%), how many
// findings were written (a pipeline that confirms crashes but records nothing reads as
// crashes>0 with findings=0), and what the fleet actually produced. It is deliberately
// one line per interval: a quiet journal is what hid the problem, and a loud one would
// hide it just as well.
//
// Read-only. Failures here are reported and dropped, never propagated: an observability
// query must not be able to take the pool down.

const heartbeatDefaultSec = 600

func poolHeartbeatInterval() time.Duration {
	raw := strings.TrimSpace(os.Getenv("HACKME_POOL_HEARTBEAT_SEC"))
	if raw == "" {
		return heartbeatDefaultSec * time.Second
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return heartbeatDefaultSec * time.Second
	}
	if n <= 0 {
		return 0 // explicitly disabled
	}
	if n < 60 {
		n = 60
	}
	if n > 3600 {
		n = 3600
	}
	return time.Duration(n) * time.Second
}

type poolHeartbeat struct {
	shards    int
	floorRisk int // settled shards that proved no edges at all
	edges     int
	seeds     int
	crashes   int
	findings  int
	running   int
	topCamp   string
	topFloor  int
	topShards int
}

func collectPoolHeartbeat(ctx context.Context, db *sql.DB, since int64) (poolHeartbeat, error) {
	var hb poolHeartbeat
	if db == nil {
		return hb, fmt.Errorf("nil db")
	}
	row := db.QueryRowContext(ctx, `
		SELECT COUNT(*),
		       COALESCE(SUM(CASE WHEN COALESCE(hunt_proven_edges,0)=0 THEN 1 ELSE 0 END),0),
		       COALESCE(SUM(hunt_proven_edges),0),
		       COALESCE(SUM(hunt_proven_seeds),0),
		       COALESCE(SUM(hunt_proven_crashes),0)
		  FROM fuzz_work_items
		 WHERE status='done' AND updated_at > ?`, since)
	if err := row.Scan(&hb.shards, &hb.floorRisk, &hb.edges, &hb.seeds, &hb.crashes); err != nil {
		return hb, err
	}
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM fuzz_findings WHERE created_at > ?`, since).Scan(&hb.findings); err != nil {
		return hb, err
	}
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM fuzz_campaigns WHERE status IN ('running','active')`).Scan(&hb.running); err != nil {
		return hb, err
	}
	// The worst campaign by floor share, so one line names the suspect instead of
	// averaging it away across a healthy fleet.
	err := db.QueryRowContext(ctx, `
		SELECT campaign_id,
		       SUM(CASE WHEN COALESCE(hunt_proven_edges,0)=0 THEN 1 ELSE 0 END) AS zero_edge,
		       COUNT(*) AS n
		  FROM fuzz_work_items
		 WHERE status='done' AND updated_at > ?
		 GROUP BY campaign_id
		HAVING n >= 5
		 ORDER BY (zero_edge * 1.0 / n) DESC, n DESC
		 LIMIT 1`, since).Scan(&hb.topCamp, &hb.topFloor, &hb.topShards)
	if err != nil && err != sql.ErrNoRows {
		return hb, err
	}
	return hb, nil
}

func startPoolFuzzHeartbeat(ctx context.Context, pf *poolfuzz.Service) {
	if pf == nil || pf.DB == nil {
		return
	}
	every := poolHeartbeatInterval()
	if every <= 0 {
		log.Printf("poolfuzz: heartbeat disabled (HACKME_POOL_HEARTBEAT_SEC=0)")
		return
	}
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		since := time.Now().Unix()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				now := time.Now().Unix()
				hb, err := collectPoolHeartbeat(ctx, pf.DB, since)
				if err != nil {
					log.Printf("poolfuzz: heartbeat query failed: %v", err)
					since = now
					continue
				}
				since = now
				if hb.shards == 0 {
					log.Printf("poolfuzz: heartbeat campaigns_running=%d no shards settled in the last %s",
						hb.running, every)
					continue
				}
				floorPct := 100.0 * float64(hb.floorRisk) / float64(hb.shards)
				log.Printf("poolfuzz: heartbeat shards=%d zero_edge=%d (%.0f%%) edges=%d seeds=%d crashes=%d findings=%d campaigns_running=%d",
					hb.shards, hb.floorRisk, floorPct, hb.edges, hb.seeds, hb.crashes, hb.findings, hb.running)
				// A confirmed crash that leaves no finding behind is the exact shape of the
				// bug that paid for 281 crashes and recorded none of them.
				if hb.crashes > 0 && hb.findings == 0 {
					log.Printf("poolfuzz: heartbeat WARN %d crash(es) proven but 0 findings recorded — "+
						"the finding path is dropping confirmed work", hb.crashes)
				}
				if hb.topShards >= 5 && hb.topFloor == hb.topShards {
					log.Printf("poolfuzz: heartbeat WARN campaign=%s proved no edges on any of its last %d settled shards — "+
						"every one of them pays the floor rate", hb.topCamp, hb.topShards)
				}
			}
		}
	}()
}
