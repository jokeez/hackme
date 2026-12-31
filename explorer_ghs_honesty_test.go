package main

import (
	"os"
	"strings"
	"testing"
)

func TestExplorerLitePoolHashUsesDeliveredNotDeviceSum(t *testing.T) {
	raw, err := os.ReadFile("web/site/assets/explorer-lite.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	if !strings.Contains(src, "pool_hashrate_gh_s_delivered") {
		t.Fatal("explorer-lite must read delivered verified shares")
	}
	if strings.Contains(src, "pool_hashrate_gh_s_device") {
		t.Fatal("explorer-lite must not publish board/device Σ as pool hash")
	}
}
