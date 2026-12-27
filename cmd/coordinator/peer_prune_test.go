package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"hackme/internal/lanpool"
	"hackme/internal/store"
)

func TestPruneLANPeersDropsStaleRows(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "peers.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	reg := lanpool.NewRegistry()
	if err := reg.Upsert("203.0.113.10:9", lanpool.PushWorkBody{WorkerID: "rig-live", HashrateGHS: 1}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert("203.0.113.11:9", lanpool.PushWorkBody{WorkerID: "rig-stale", HashrateGHS: 1}); err != nil {
		t.Fatal(err)
	}
	reg.SetRigLastSeen("rig-stale", time.Now().Add(-time.Hour))
	if err := persistPeer(context.Background(), db, "rig-live", reg); err != nil {
		t.Fatal(err)
	}
	if err := persistPeer(context.Background(), db, "rig-stale", reg); err != nil {
		t.Fatal(err)
	}
	pruneLANPeers(db, reg, 30*time.Minute)
	if _, _, _, _, _, ok := reg.RowForPersist("rig-stale"); ok {
		t.Fatal("stale rig stayed in memory")
	}
	if _, _, _, _, _, ok := reg.RowForPersist("rig-live"); !ok {
		t.Fatal("fresh rig was pruned")
	}
	rows, err := store.LoadLANPeerRigs(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].WorkerID != "rig-live" {
		t.Fatalf("db rows %+v", rows)
	}
}
