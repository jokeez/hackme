package main

import (
	"os"
	"strings"
	"testing"
)

func TestListingPublicPoolHashrateIsDeliveredNotDeviceSum(t *testing.T) {
	raw, err := os.ReadFile("web/site/listing.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(raw)
	if strings.Contains(html, "12.8 GH/s") {
		t.Fatal("listing still quotes the old board/device GH/s figure")
	}
	if strings.Contains(html, "27f48ca50117") {
		t.Fatal("listing still hardcodes a stale hub commit")
	}
	if !strings.Contains(html, "pool_hashrate_gh_s_delivered") {
		t.Fatal("listing must name delivered verified shares as the public pool rate")
	}
	if !strings.Contains(html, "board/device") {
		t.Fatal("listing must say the public rate is not the board/device sum")
	}
}
