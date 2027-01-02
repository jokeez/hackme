package main

import "testing"

func TestCustomerHubRegisteredMirrorSkipsLocalPoolPublish(t *testing.T) {
	if !customerHubRegisteredMirror(map[string]any{"hub_pool": true, "pool_distributed": true}) {
		t.Fatal("hub_pool dashboard mirror must not republish to the coordinator")
	}
	if !customerHubRegisteredMirror(map[string]any{"orders_pool_mirror": true, "pool_distributed": true}) {
		t.Fatal("paid pool-order mirror must not republish to the coordinator")
	}
	if customerHubRegisteredMirror(map[string]any{"pool_distributed": true}) {
		t.Fatal("a local pool campaign is not a hub mirror")
	}
}
