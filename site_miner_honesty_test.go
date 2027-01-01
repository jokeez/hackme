package main

import (
	"os"
	"strings"
	"testing"
)

func TestHomepageDoesNotHeadlineWorkersCountAsPoolMiners(t *testing.T) {
	raw, err := os.ReadFile("web/site/assets/app.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	if strings.Contains(src, "work.workers_count") || strings.Contains(src, "global.work.workers_count") {
		t.Fatal("homepage must not use workers_count as the public pool miner headline")
	}
	if strings.Contains(src, "pd.workers_count") {
		t.Fatal("homepage must not fall through pool_display.workers_count for the public miner headline")
	}
	if !strings.Contains(src, "work.workers_online") || !strings.Contains(src, "work.miners") {
		t.Fatal("homepage must prefer miners/workers_online for the public pool miner headline")
	}
}

func TestExplorerLiteLabelsTrackedIDsSeparatelyFromLiveMiners(t *testing.T) {
	raw, err := os.ReadFile("web/site/assets/explorer-lite.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	if strings.Contains(src, "parts.push('workers ' + count)") {
		t.Fatal("explorer-lite must not print workers_count as unlabeled workers")
	}
	if !strings.Contains(src, "tracked IDs") {
		t.Fatal("explorer-lite must label workers_count as tracked IDs")
	}
	if !strings.Contains(src, "j.workers_online") || !strings.Contains(src, "j.miners") {
		t.Fatal("explorer-lite must keep workers_online/miners as the live/pool miner count")
	}
}

func TestFullExplorerPoolLaneUsesKnownMiners(t *testing.T) {
	raw, err := os.ReadFile("explorer.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	if strings.Contains(src, "payout addrs") {
		t.Fatal("full explorer pool lane must not label live miners as payout addrs")
	}
	if strings.Contains(src, "miners: Number(s.pool_total_miners || 0)") {
		t.Fatal("full explorer must not treat a missing pool_total_miners as miners n/a")
	}
	if !strings.Contains(src, "s.pool_workers_count") || !strings.Contains(src, "s.workers_online") || !strings.Contains(src, "s.miners") {
		t.Fatal("full explorer must fall back to miners/workers_online/pool_workers_count")
	}
	if !strings.Contains(src, "j.miners") || !strings.Contains(src, "j.workers_online") {
		t.Fatal("full explorer work/stats paint must prefer miners/workers_online")
	}
	if !strings.Contains(src, "'miners ' + miners") {
		t.Fatal("full explorer pool lane must paint miners N when the count is known")
	}
}

func TestFullExplorerHeadingDoesNotCallTrackedOfflineIDsLive(t *testing.T) {
	html, err := os.ReadFile("explorer.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(html)
	if strings.Contains(page, "Coordinator workers (live)") {
		t.Fatal("full explorer heading must not call the tracked worker table live")
	}
	if !strings.Contains(page, `id="workers-heading"`) {
		t.Fatal("full explorer must keep a workers heading the script can relabel")
	}
	raw, err := os.ReadFile("explorer.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	if strings.Contains(src, "Coordinator workers (live)") {
		t.Fatal("full explorer script must not restore the live-only workers heading")
	}
	if !strings.Contains(src, "workers-heading") {
		t.Fatal("full explorer must paint the workers heading from live vs tracked counts")
	}
	if !strings.Contains(src, "tracked IDs") {
		t.Fatal("full explorer must label workers_count as tracked IDs")
	}
	if !strings.Contains(src, "j.workers_online") || !strings.Contains(src, "j.miners") {
		t.Fatal("full explorer live count must prefer workers_online/miners")
	}
	if !strings.Contains(src, "offline · fuzz-only") {
		t.Fatal("full explorer must label listed fuzz-only IDs as offline, not live")
	}
	if !strings.Contains(src, "headingEmpty") || !strings.Contains(src, "headingFail") {
		t.Fatal("full explorer must reset the workers heading when the table is empty or unavailable")
	}
	liteHTML, err := os.ReadFile("web/site/explorer-lite.html")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(liteHTML), "Coordinator workers (live)") {
		t.Fatal("explorer-lite must not call tracked coordinator IDs live")
	}
	liteJS, err := os.ReadFile("web/site/assets/explorer-lite.js")
	if err != nil {
		t.Fatal(err)
	}
	lite := string(liteJS)
	if !strings.Contains(lite, "live ") || !strings.Contains(lite, "tracked IDs") {
		t.Fatal("explorer-lite must keep live miners separate from tracked IDs")
	}
}
