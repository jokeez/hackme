package poolfuzz

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"
	"time"

	"hackme/internal/fuzzengine"
	"hackme/internal/store"
)

// A non-zero exec that adds an edge must become the corpus row. The claim anchor
// keeps its own observe, without the new-edge energy that exec actually earned.
func TestNonZeroExecNoveltyStoredNotAnchor(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "novelty.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	cfg := map[string]any{
		"pool_distributed":  true,
		"input_mode":        "bytes",
		"depth_tier":        "wasm_native",
		"guided_scheduling": true,
		"exec_per_unit":     4,
		"max_input_bytes":   64,
		"check_semantics":   "pow_gate",
		"coverage_kind":     "input_fingerprint",
		"seed_byte_corpus":  []any{"1111111111111111"},
	}
	id := "seg-novelty-mutant"
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "fuzz", Status: "running", BudgetRuns: 1, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	seeds := []fuzzengine.PoolCorpusSeed{
		{Input: 1, InputBytes: bytes.Repeat([]byte{0x21}, 16), Energy: 2, Edge: 1},
		{Input: 2, InputBytes: bytes.Repeat([]byte{0x32}, 16), Energy: 2, Edge: 2},
		{Input: 3, InputBytes: bytes.Repeat([]byte{0x43}, 16), Energy: 2, Edge: 3},
		{Input: 4, InputBytes: bytes.Repeat([]byte{0x54}, 16), Energy: 2, Edge: 4},
	}
	const inputN = uint64(3)
	const hitExec = uint64(2)
	anchorU, anchorB := fuzzengine.SegmentExecInput(inputN, 0, cfg, seeds)
	_, mutB := fuzzengine.SegmentExecInput(inputN, hitExec, poolReplayConfig(cfg), seeds)
	mutU := fuzzengine.PackInputBytesToU64(mutB)
	if anchorU == mutU {
		t.Fatal("anchor and mutant packed to the same corpus key")
	}
	now := time.Now().Unix()
	for _, row := range []struct {
		kind   string
		bucket int
	}{
		{"edge", 10},
		{"path", 1},
	} {
		if _, err := db.ExecContext(ctx,
			`INSERT INTO fuzz_coverage_seen (campaign_id, kind, bucket, first_seen_at) VALUES (?, ?, ?, ?)`,
			id, row.kind, row.bucket, now); err != nil {
			t.Fatal(err)
		}
	}
	seg := fuzzengine.SegmentResult{ExecCoverage: []fuzzengine.CoverageSample{
		{Edge: 10, Path: 1},
		{Edge: 10, Path: 1},
		{Edge: 77, Path: 1},
		{Edge: 10, Path: 1},
	}}
	newEdge, newPath, err := svc.recordSegmentCoverage(ctx, id, inputN, cfg, seeds, seg, now)
	if err != nil {
		t.Fatal(err)
	}
	if newEdge || newPath {
		t.Fatalf("anchor credited with novelty edge=%v path=%v", newEdge, newPath)
	}
	// Same observe Submit uses for the locked claim input.
	if err := svc.observePoolCorpusNovelty(ctx, id, anchorU, anchorB, false, now, true, newEdge, newPath, ""); err != nil {
		t.Fatal(err)
	}

	boost := fuzzengine.CorpusObserveBoostEx(false, false, true, false)
	wantMut := fuzzengine.ApplyObserveEnergyEx(1, boost, false, false, true, false, false)
	wantAnchor := fuzzengine.ApplyObserveEnergyEx(1, fuzzengine.CorpusObserveBoostEx(false, false, false, false), false, false, false, false, false)
	if wantMut <= wantAnchor {
		t.Fatalf("premise: new-edge energy %d should exceed flat anchor energy %d", wantMut, wantAnchor)
	}

	var anchorEnergy int
	if err := db.QueryRowContext(ctx,
		`SELECT energy FROM fuzz_pool_corpus WHERE campaign_id=? AND input_u64=?`,
		id, poolCorpusU64Arg(anchorU)).Scan(&anchorEnergy); err != nil {
		t.Fatal(err)
	}
	if anchorEnergy != wantAnchor {
		t.Fatalf("anchor energy=%d, credited as if it produced the edge (flat=%d boosted=%d)", anchorEnergy, wantAnchor, wantMut)
	}

	rows, err := db.QueryContext(ctx,
		`SELECT input_bytes, energy FROM fuzz_pool_corpus WHERE campaign_id=?`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		var raw []byte
		var energy int
		if err := rows.Scan(&raw, &energy); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(raw, mutB) {
			continue
		}
		found = true
		if energy != wantMut {
			t.Fatalf("mutant energy=%d want %d", energy, wantMut)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatalf("exec %d bytes were not stored as a corpus row", hitExec)
	}
}

// PackInputBytesToU64 is the first 8 bytes. A later exec whose tail differs
// must not replace the row those 8 bytes already name, and must not shorten it.
func TestPoolCorpusDistinctTailsDoNotClobber(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "tails.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	id := "seg-tail-keep"
	cfg := map[string]any{
		"pool_distributed": true, "guided_scheduling": true, "input_mode": "bytes",
	}
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "fuzz", Status: "running", BudgetRuns: 1, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	head := []byte("samehead")
	long := append(append([]byte(nil), head...), []byte("-TAIL-LONGER")...)
	short := append(append([]byte(nil), head...), []byte("-Z")...)
	if len(head) != 8 {
		t.Fatal("fixture head")
	}
	uLong := fuzzengine.PackInputBytesToU64(long)
	uShort := fuzzengine.PackInputBytesToU64(short)
	if uLong != uShort {
		t.Fatal("fixture tails packed apart")
	}
	now := time.Now().Unix()
	if err := svc.upsertPoolCorpusSeed(ctx, id, uLong, long, 2, 1, 1, false, now); err != nil {
		t.Fatal(err)
	}
	if err := svc.upsertPoolCorpusSeed(ctx, id, uShort, short, 9, 2, 2, false, now); err != nil {
		t.Fatal(err)
	}
	var got []byte
	if err := db.QueryRowContext(ctx,
		`SELECT input_bytes FROM fuzz_pool_corpus WHERE campaign_id=? AND input_u64=?`,
		id, poolCorpusU64Arg(uLong)).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, long) {
		t.Fatalf("shorter tail replaced the row: %q", got)
	}
	longer := append(append([]byte(nil), long...), []byte("-MORE")...)
	if fuzzengine.PackInputBytesToU64(longer) != uLong {
		t.Fatal("longer tail packed apart")
	}
	if err := svc.upsertPoolCorpusSeed(ctx, id, uLong, longer, 3, 3, 3, false, now); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx,
		`SELECT input_bytes FROM fuzz_pool_corpus WHERE campaign_id=? AND input_u64=?`,
		id, poolCorpusU64Arg(uLong)).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, long) {
		t.Fatalf("different full input replaced the row: %q", got)
	}
}
