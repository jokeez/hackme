package lanpool

import "testing"

func TestRegistryRejectsLiveIPOverwrite(t *testing.T) {
	reg := NewRegistry()
	if err := reg.Upsert("203.0.113.10:9", PushWorkBody{WorkerID: "rig-1", Name: "honest", HashrateGHS: 12}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert("198.51.100.7:9", PushWorkBody{WorkerID: "rig-1", Name: "forged", HashrateGHS: 999999}); err == nil {
		t.Fatal("live rig identity must not move to another peer")
	}
	name, gh, _, ip, _, ok := reg.RowForPersist("rig-1")
	if !ok || name != "honest" || gh != 12 || ip != "203.0.113.10" {
		t.Fatalf("row mutated: name=%s gh=%v ip=%s", name, gh, ip)
	}
}

func TestRegistryRebindsLoopbackProxyIP(t *testing.T) {
	reg := NewRegistry()
	if err := reg.Upsert("127.0.0.1:9", PushWorkBody{WorkerID: "rig-1", Name: "honest", HashrateGHS: 12}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert("203.0.113.10:0", PushWorkBody{WorkerID: "rig-1", Name: "honest", HashrateGHS: 12}); err != nil {
		t.Fatalf("loopback proxy IP must yield to the real client: %v", err)
	}
	if got := reg.IP("rig-1"); got != "203.0.113.10" {
		t.Fatalf("ip=%q", got)
	}
}
