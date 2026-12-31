package main

import (
	"os"
	"strings"
	"testing"
)

func TestPoolDirectNginxAllowlistsPublicNetworkStats(t *testing.T) {
	body, err := os.ReadFile("deploy/nginx/snippets/hackme-pool-direct-locations.conf")
	if err != nil {
		t.Fatal(err)
	}
	src := string(body)
	if !strings.Contains(src, "location = /api/network/stats") {
		t.Fatal("pool-direct nginx must allow GET /api/network/stats so hub COORD_URL can read coordinator public network stats")
	}
	if !strings.Contains(src, "location = /api/work/stats") {
		t.Fatal("pool-direct nginx must keep /api/work/stats")
	}
	if !strings.Contains(src, "location ^~ /api/work/admin") || !strings.Contains(src, "return 403;") {
		t.Fatal("pool-direct nginx must keep admin routes denied")
	}
	if strings.Contains(src, "location = /api/work/admin") {
		t.Fatal("admin settle/outbox must not be opened by the network-stats allowlist")
	}
	if !strings.Contains(src, "location = /api/fuzz/pool/settle/outbox") {
		t.Fatal("settle outbox location must remain present and loopback-only")
	}
}
