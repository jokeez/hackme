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
