package main

import (
	"os"
	"strings"
	"testing"
)

func TestCoordinatorPublicNetworkStatsSourceHeadlinesDelivered(t *testing.T) {
	mainSrc, err := os.ReadFile("cmd/coordinator/main.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(mainSrc)
	if !strings.Contains(src, "coordinatorPublicNetworkStats(reg, wm)") {
		t.Fatal("coordinator /api/network/stats must publish delivered pool GH/s, not RealNetworkStats device/board Σ")
	}
	if strings.Contains(src, "resp := lanpool.RealNetworkStats(reg, \"\", lanpool.LocalMining{})") {
		t.Fatal("coordinator /api/network/stats still headlines RealNetworkStats GH/s")
	}

	helper, err := os.ReadFile("cmd/coordinator/network_stats.go")
	if err != nil {
		t.Fatal(err)
	}
	body := string(helper)
	if !strings.Contains(body, "deliveredPoolGH") {
		t.Fatal("coordinator network stats must read verified delivered share work")
	}
	if !strings.Contains(body, "PoolHashrateGHSDevice") {
		t.Fatal("coordinator network stats must keep board/device Σ on the device field")
	}
	if !strings.Contains(body, "applyCoordinatorMeasuredRigHashrates") {
		t.Fatal("coordinator network stats must copy work-stats card GH/s onto public rig rows")
	}

	api, err := os.ReadFile("docs/API.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(api)
	if !strings.Contains(doc, "pool_hashrate_gh_s_device") || !strings.Contains(doc, "verified delivered share work") {
		t.Fatal("docs/API.md must say public coordinator network stats headline delivered GH/s")
	}
	if strings.Contains(doc, "measured share/wall rate") {
		t.Fatal("docs/API.md must not say public rig GH/s is measured share/wall rate after named-fleet cards restored the declare")
	}
	if !strings.Contains(doc, "0.30-0.40") {
		t.Fatal("docs/API.md must say named-fleet cards show the restored ~0.30-0.40 declare")
	}
}
