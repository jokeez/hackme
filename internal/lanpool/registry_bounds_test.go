package lanpool

import (
	"strings"
	"testing"
	"time"
)

func TestUpsertRejectsUnboundedWorkerIdentity(t *testing.T) {
	reg := NewRegistry()
	if err := reg.Upsert("203.0.113.10:9", PushWorkBody{WorkerID: "rig-1", Name: "honest", HashrateGHS: 1}); err != nil {
		t.Fatal(err)
	}
	longID := strings.Repeat("a", MaxWorkerIDLen+1)
	if err := reg.Upsert("203.0.113.10:9", PushWorkBody{WorkerID: longID, HashrateGHS: 1}); err == nil {
		t.Fatal("oversized worker_id must be rejected")
	}
	if err := reg.Upsert("203.0.113.10:9", PushWorkBody{WorkerID: "rig/../x", HashrateGHS: 1}); err == nil {
		t.Fatal("worker_id outside the claim charset must be rejected")
	}
	if err := reg.Upsert("203.0.113.10:9", PushWorkBody{WorkerID: "rig-2", Name: strings.Repeat("n", MaxRigNameLen+1)}); err == nil {
		t.Fatal("oversized name must be rejected")
	}
	if err := reg.Upsert("203.0.113.10:9", PushWorkBody{WorkerID: "rig-2", Name: "bad\nname"}); err == nil {
		t.Fatal("control characters in name must be rejected")
	}
	if _, _, _, _, _, ok := reg.RowForPersist(longID); ok {
		t.Fatal("rejected worker_id must not be stored")
	}
	if len(reg.List()) != 1 {
		t.Fatalf("registry grew to %d", len(reg.List()))
	}
}

func TestUpsertCapsDistinctRigs(t *testing.T) {
	reg := NewRegistry()
	for i := 0; i < MaxRigs; i++ {
		id := "rig-" + strings.Repeat("0", 4) + itoa(i)
		if err := reg.Upsert("203.0.113.10:9", PushWorkBody{WorkerID: id, HashrateGHS: 1}); err != nil {
			t.Fatalf("rig %d: %v", i, err)
		}
	}
	if err := reg.Upsert("203.0.113.10:9", PushWorkBody{WorkerID: "rig-overflow", HashrateGHS: 1}); err == nil {
		t.Fatal("registry must refuse a new rig past the cap")
	}
	if err := reg.Upsert("203.0.113.10:9", PushWorkBody{WorkerID: "rig-00000", Name: "still-here", HashrateGHS: 2}); err != nil {
		t.Fatalf("existing rig heartbeat must still land: %v", err)
	}
}

func TestSeedFromDBRowSkipsInvalidWorkerID(t *testing.T) {
	reg := NewRegistry()
	reg.SeedFromDBRow(strings.Repeat("b", MaxWorkerIDLen+1), "poison", 1, time.Now().Unix(), "203.0.113.10", 0)
	if len(reg.List()) != 0 {
		t.Fatal("startup must not reload an oversized worker_id")
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [12]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
