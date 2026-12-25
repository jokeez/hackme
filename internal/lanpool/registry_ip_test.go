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
