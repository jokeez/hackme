package main

import (
	"os"
	"strings"
	"testing"
)

func TestDashboardStripSourceDoesNotFallbackWhenDeliveredWorkPresent(t *testing.T) {
	raw, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(raw)
	refresh := extractJSFunction(html, "refreshGlobalMetrics")
	if refresh == "" {
		t.Fatal("dashboard.html must define refreshGlobalMetrics")
	}
	if strings.Contains(refresh, "tm <= 0 || missingLocalTip") {
		t.Fatal("dashboard must not treat redacted target_mod or local tip #0 as a fallback trigger")
	}
	if !strings.Contains(refresh, "deliveredWorkStatsPresent") {
		t.Fatal("dashboard strip refresh must keep delivered work/stats as a present source")
	}
	if !strings.Contains(refresh, "canonical_tip_height") {
		t.Fatal("dashboard strip refresh must accept canonical tip when local tip is #0")
	}
	fallback := extractJSFunction(html, "applyApiFallback")
	if fallback == "" {
		// applyApiFallback is nested; extract by unique stamp instead.
		if !strings.Contains(html, "deliveredPresent") {
			t.Fatal("applyApiFallback must keep delivered work/stats from being labeled fallback")
		}
	}
	if !strings.Contains(html, "deliveredPresent") {
		t.Fatal("dashboard fallback path must check delivered work/stats before stamping fallback")
	}
	if !strings.Contains(html, "coordinator work/stats") {
		t.Fatal("dashboard strip source must name coordinator work/stats when delivered work is present")
	}
}

func TestDashboardOverviewMinersMetaUsesPoolMinersNotTrackedIDs(t *testing.T) {
	raw, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(raw)
	fn := extractJSFunction(html, "renderOverviewTopMiners")
	if fn == "" {
		t.Fatal("dashboard.html must define renderOverviewTopMiners")
	}
	if strings.Contains(fn, "fmtUInt(list.length)") {
		t.Fatal("overview miners meta must not use the raw worker-map length as the pool miner denominator")
	}
	if !strings.Contains(fn, "pool miners") {
		t.Fatal("overview miners meta must label the pool miner count")
	}
	if !strings.Contains(fn, "tracked IDs") {
		t.Fatal("overview miners meta must label workers_count as tracked IDs when shown")
	}
	if !strings.Contains(fn, "isFuzzPoolWorkerRow") {
		t.Fatal("overview miners filter must drop hashed fuzz-only rows, not only workerfuzz names")
	}
	if !strings.Contains(html, "last_fuzz_seen_unix") {
		t.Fatal("dashboard worker rows must keep last_fuzz_seen_unix so hashed fuzz-only IDs can be classified")
	}
	countFn := extractJSFunction(html, "poolWorkersCountFromWorkStats")
	if countFn == "" {
		t.Fatal("dashboard.html must define poolWorkersCountFromWorkStats")
	}
	if strings.Contains(countFn, "workers_count") {
		t.Fatal("pool miner headline must not fall back to workers_count")
	}
}
