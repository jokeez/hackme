package main

import (
	"os/exec"
	"testing"
)

func runHomepageGHSPollJS(t *testing.T, mode string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("node is required to execute homepage GH/s poll tests")
	}
	cmd := exec.Command(node, "scripts/tests/homepage_ghs_poll.js", mode)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("homepage GH/s poll %s: %v\n%s", mode, err, out)
	}
}

func TestTickerSurvivesPoolStatsThrow(t *testing.T) {
	runHomepageGHSPollJS(t, "throw")
}

func TestTickerHeroCoinsFormatSameDeliveredSnapshot(t *testing.T) {
	runHomepageGHSPollJS(t, "snapshot")
}

func TestExplorerNewsFormatSameDeliveredSnapshot(t *testing.T) {
	runHomepageGHSPollJS(t, "leftover")
}

func TestHomepageFirstPaintHidesCachedDeviceGHS(t *testing.T) {
	runHomepageGHSPollJS(t, "firstpaint")
}

func TestPublicPagesHeadlineWorkStatsNotPoolStatsBoundary(t *testing.T) {
	runHomepageGHSPollJS(t, "boundary")
}

func TestHomepageMinersPreferOnlineNotTrackedCount(t *testing.T) {
	runHomepageGHSPollJS(t, "miners")
}
