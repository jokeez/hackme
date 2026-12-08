package chain

import (
	"context"
	"path/filepath"
	"testing"

	"hackme/internal/store"
)

func TestRecordTxSetShadow(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "shadow.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := New(db)

	// Applied in a non-deterministic (received_at) order: equal fees, "ee" before "aa".
	// The deterministic block order is fee DESC then tx_hash ASC -> aa, ee. So this diverges.
	if err := svc.recordTxSetShadow(ctx, db, 42, "blockhash42",
		[]pendingTransfer{pt("ee", 5, 1), pt("aa", 5, 2)}); err != nil {
		t.Fatal(err)
	}
	var root, detH, appH string
	var div int
	if err := db.QueryRowContext(ctx,
		`SELECT det_root, det_hashes, applied_hashes, diverged FROM txset_shadow WHERE block_index=42`).
		Scan(&root, &detH, &appH, &div); err != nil {
		t.Fatal(err)
	}
	if root == "" {
		t.Fatal("det_root must be recorded for a non-empty applied set")
	}
	if appH != `["ee","aa"]` {
		t.Fatalf("applied_hashes must preserve apply order, got %s", appH)
	}
	if detH != `["aa","ee"]` {
		t.Fatalf("det_hashes must be the deterministic order (hash asc on equal fee), got %s", detH)
	}
	if div != 1 {
		t.Fatal("diverged must be 1 when apply order differs from the deterministic order")
	}

	// Already in deterministic order -> diverged 0, same root (order of the SET is the same).
	if err := svc.recordTxSetShadow(ctx, db, 43, "blockhash43",
		[]pendingTransfer{pt("aa", 5, 1), pt("ee", 5, 2)}); err != nil {
		t.Fatal(err)
	}
	var div2 int
	var root2 string
	if err := db.QueryRowContext(ctx,
		`SELECT diverged, det_root FROM txset_shadow WHERE block_index=43`).Scan(&div2, &root2); err != nil {
		t.Fatal(err)
	}
	if div2 != 0 {
		t.Fatal("diverged must be 0 when apply order already matches the deterministic order")
	}
	if root2 != root {
		t.Fatal("root commits the set, so the same members in the same deterministic order must match")
	}

	// Empty applied set: row still written, empty root, not diverged.
	if err := svc.recordTxSetShadow(ctx, db, 44, "blockhash44", nil); err != nil {
		t.Fatal(err)
	}
	var root3 string
	var div3 int
	if err := db.QueryRowContext(ctx,
		`SELECT det_root, diverged FROM txset_shadow WHERE block_index=44`).Scan(&root3, &div3); err != nil {
		t.Fatal(err)
	}
	if root3 != "" || div3 != 0 {
		t.Fatalf("empty block: want empty root and diverged=0, got root=%q diverged=%d", root3, div3)
	}
}
