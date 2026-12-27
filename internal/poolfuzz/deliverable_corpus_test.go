package poolfuzz

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hackme/internal/store"
)

func TestLoadDeliverableCorpusHydratesObjectMarker(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "coord.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	objDir := filepath.Join(dir, "objects")
	SetCorpusObjectDir(objDir)
	t.Cleanup(func() { SetCorpusObjectDir("") })

	ctx := context.Background()
	now := time.Now().Unix()
	if _, err := db.ExecContext(ctx,
		`INSERT INTO fuzz_campaigns (id, campaign_type, status, title, owner_ref, created_at, config_json, summary_json)
		 VALUES ('camp-a', 'hunt', 'completed', 'a', '', ?, '{}', '{}')`, now); err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, 600)
	for i := range payload {
		payload[i] = byte(i)
	}
	sum := sha256.Sum256(payload)
	id := hex.EncodeToString(sum[:])
	objPath := filepath.Join(objDir, "seed", id[:2], id)
	if err := os.MkdirAll(filepath.Dir(objPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(objPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO fuzz_pool_corpus (campaign_id, input_u64, input_bytes, energy, edge_bucket, path_bucket, is_crash, first_seen_at, last_seen_at, exec_count)
		 VALUES ('camp-a', 1, ?, 1, 1, 1, 0, ?, ?, 1)`,
		[]byte("@obj:"+id), now, now); err != nil {
		t.Fatal(err)
	}

	units, _, err := LoadDeliverableCorpus(ctx, db, "camp-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(units) != 1 || string(units[0].Bytes) != string(payload) {
		t.Fatalf("hydrated units=%d", len(units))
	}
}

func TestLoadDeliverableCorpusFailsClosedOnMissingObject(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "coord.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	SetCorpusObjectDir(filepath.Join(dir, "objects"))
	t.Cleanup(func() { SetCorpusObjectDir("") })

	ctx := context.Background()
	now := time.Now().Unix()
	if _, err := db.ExecContext(ctx,
		`INSERT INTO fuzz_campaigns (id, campaign_type, status, title, owner_ref, created_at, config_json, summary_json)
		 VALUES ('camp-a', 'hunt', 'completed', 'a', '', ?, '{}', '{}')`, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO fuzz_pool_corpus (campaign_id, input_u64, input_bytes, energy, edge_bucket, path_bucket, is_crash, first_seen_at, last_seen_at, exec_count)
		 VALUES ('camp-a', 1, ?, 1, 1, 1, 0, ?, ?, 1)`,
		[]byte("@obj:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"), now, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadDeliverableCorpus(ctx, db, "camp-a"); err == nil {
		t.Fatal("missing object must fail closed")
	}
}

func TestLoadDeliverableCorpusDoesNotMixCampaigns(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "coord.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	now := time.Now().Unix()
	for _, id := range []string{"camp-a", "camp-b"} {
		if _, err := db.ExecContext(ctx,
			`INSERT INTO fuzz_campaigns (id, campaign_type, status, title, owner_ref, created_at, config_json, summary_json)
			 VALUES (?, 'hunt', 'completed', ?, '', ?, '{}', '{}')`, id, id, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO fuzz_pool_corpus (campaign_id, input_u64, input_bytes, energy, edge_bucket, path_bucket, is_crash, first_seen_at, last_seen_at, exec_count)
		 VALUES ('camp-b', 1, ?, 1, 1, 1, 0, ?, ?, 1)`,
		[]byte("campaign-b-only"), now, now); err != nil {
		t.Fatal(err)
	}
	units, _, err := LoadDeliverableCorpus(ctx, db, "camp-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(units) != 0 {
		t.Fatalf("campaign A inherited B corpus: %+v", units)
	}
}
