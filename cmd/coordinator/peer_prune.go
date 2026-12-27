package main

import (
	"context"
	"database/sql"
	"log"
	"time"

	"hackme/internal/lanpool"
	"hackme/internal/store"
)

const (
	coordinatorRigPruneAge   = 30 * time.Minute
	coordinatorRigPruneEvery = 60 * time.Second
)

// startLANPeerPrune drops heartbeats the node already expires. Without it, a
// stopped or rejected rig stays in memory and lan_peer_rigs across restarts.
func startLANPeerPrune(ctx context.Context, db *sql.DB, reg *lanpool.Registry) {
	if reg == nil {
		return
	}
	go func() {
		t := time.NewTicker(coordinatorRigPruneEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				pruneLANPeers(db, reg, coordinatorRigPruneAge)
			}
		}
	}()
}

func pruneLANPeers(db *sql.DB, reg *lanpool.Registry, maxAge time.Duration) {
	if reg == nil || maxAge <= 0 {
		return
	}
	removed := reg.PruneOlderThan(maxAge)
	if db == nil {
		return
	}
	cutoff := time.Now().Add(-maxAge).Unix()
	n, err := store.DeleteLANPeerRigsOlderThan(context.Background(), db, cutoff)
	if err != nil {
		log.Printf("lan rigs prune: removed memory=%d db_error=%v", len(removed), err)
		return
	}
	if len(removed) > 0 || n > 0 {
		log.Printf("lan rigs prune: removed memory=%d db=%d", len(removed), n)
	}
}
