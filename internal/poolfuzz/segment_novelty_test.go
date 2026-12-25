package poolfuzz

import (
	"bytes"
	"context"
	"encoding/hex"
	"path/filepath"
	"testing"
	"time"

	"hackme/internal/fuzzengine"
	"hackme/internal/fuzzreport"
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
	newEdge, newPath, err := svc.recordSegmentCoverage(ctx, id, inputN, cfg, seeds, seg, now, "")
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
	var energy, edge, path, crash int
	if err := db.QueryRowContext(ctx,
		`SELECT energy, edge_bucket, path_bucket, is_crash FROM fuzz_pool_corpus WHERE campaign_id=? AND input_u64=?`,
		id, poolCorpusU64Arg(uLong)).Scan(&energy, &edge, &path, &crash); err != nil {
		t.Fatal(err)
	}
	if energy != 2 || edge != 1 || path != 1 || crash != 0 {
		t.Fatalf("colliding tail wrote energy=%d edge=%d path=%d crash=%d onto the kept seed", energy, edge, path, crash)
	}
	if err := svc.upsertPoolCorpusSeed(ctx, id, uLong, long, 6, 4, 5, false, now); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx,
		`SELECT energy, edge_bucket, path_bucket FROM fuzz_pool_corpus WHERE campaign_id=? AND input_u64=?`,
		id, poolCorpusU64Arg(uLong)).Scan(&energy, &edge, &path); err != nil {
		t.Fatal(err)
	}
	if energy != 6 || edge != 4 || path != 5 {
		t.Fatalf("same bytes did not update the row: energy=%d edge=%d path=%d", energy, edge, path)
	}
}

// A crashing tail that shares the first 8 bytes must not mark the kept seed as
// a crash. Guided claims skip is_crash=1, and campaignCrashInputKnown would
// then treat every later distinct crash with that prefix as already paid.
func TestCrashingTailDoesNotPoisonKeptSeed(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "crash-tail.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	id := "seg-crash-tail"
	cfg := map[string]any{
		"pool_distributed": true, "guided_scheduling": true, "input_mode": "bytes",
	}
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "fuzz", Status: "running", BudgetRuns: 1, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	head := []byte("samehead")
	kept := append(append([]byte(nil), head...), []byte("-kept-seed")...)
	crashTail := append(append([]byte(nil), head...), []byte("-CRASH")...)
	u := fuzzengine.PackInputBytesToU64(kept)
	if fuzzengine.PackInputBytesToU64(crashTail) != u {
		t.Fatal("fixture tails packed apart")
	}
	now := time.Now().Unix()
	if err := svc.upsertPoolCorpusSeed(ctx, id, u, kept, 2, 1, 1, false, now); err != nil {
		t.Fatal(err)
	}
	if err := svc.upsertPoolCorpusSeed(ctx, id, u, crashTail, 9, 7, 7, true, now); err != nil {
		t.Fatal(err)
	}
	var got []byte
	var energy, crash int
	if err := db.QueryRowContext(ctx,
		`SELECT input_bytes, energy, is_crash FROM fuzz_pool_corpus WHERE campaign_id=? AND input_u64=?`,
		id, poolCorpusU64Arg(u)).Scan(&got, &energy, &crash); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, kept) || energy != 2 || crash != 0 {
		t.Fatalf("kept seed bytes=%q energy=%d crash=%d", got, energy, crash)
	}
	seeds, err := svc.loadPoolCorpusSeeds(ctx, id, 16)
	if err != nil {
		t.Fatal(err)
	}
	if len(seeds) != 1 || seeds[0].Crash || !bytes.Equal(seeds[0].InputBytes, kept) {
		t.Fatalf("guided load skipped or replaced the kept seed: %+v", seeds)
	}
	sha := fuzzengine.InputBytesSHA256(crashTail)
	known, err := svc.campaignCrashInputKnown(ctx, id, u, sha)
	if err != nil {
		t.Fatal(err)
	}
	if known {
		t.Fatal("distinct crashing tail looked already paid")
	}
}

// The durable namespace must not swap in a longer tail that only shares the
// packed prefix. The next campaign imports that table.
func TestNamespaceCorpusDistinctTailsDoNotReplace(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "ns-tails.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	cfg := map[string]any{
		"guided_scheduling": true,
		"guard_pack":        "tailpack",
		"owner_ref":         "customer:tail",
		"corpus_persist":    true,
		"input_mode":        "bytes",
	}
	ns := fuzzengine.CorpusPersistNamespace(cfg)
	if ns == "" {
		t.Fatal("namespace")
	}
	head := []byte("samehead")
	short := append(append([]byte(nil), head...), []byte("-Z")...)
	longer := append(append([]byte(nil), head...), []byte("-TAIL-LONGER")...)
	u := fuzzengine.PackInputBytesToU64(short)
	if fuzzengine.PackInputBytesToU64(longer) != u {
		t.Fatal("fixture tails packed apart")
	}
	now := time.Now().Unix()
	if err := svc.exportNamespaceCorpus(ctx, "", cfg, u, short, 2, 1, 1, false, now); err != nil {
		t.Fatal(err)
	}
	if err := svc.exportNamespaceCorpus(ctx, "", cfg, u, longer, 9, 8, 8, false, now); err != nil {
		t.Fatal(err)
	}
	var got []byte
	var energy, edge int
	if err := db.QueryRowContext(ctx,
		`SELECT input_bytes, energy, edge_bucket FROM fuzz_corpus_namespace WHERE namespace=? AND input_u64=?`,
		ns, poolCorpusU64Arg(u)).Scan(&got, &energy, &edge); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, short) || energy != 2 || edge != 1 {
		t.Fatalf("export replaced the namespace seed: %q energy=%d edge=%d", got, energy, edge)
	}
	other := ns + ":batch"
	if err := svc.UpsertNamespaceCorpusSeeds(ctx, other, []fuzzengine.PoolCorpusSeed{
		{Input: u, InputBytes: short, Energy: 2, Edge: 1, Path: 1},
	}, now); err != nil {
		t.Fatal(err)
	}
	if err := svc.UpsertNamespaceCorpusSeeds(ctx, other, []fuzzengine.PoolCorpusSeed{
		{Input: u, InputBytes: longer, Energy: 9, Edge: 4, Path: 4},
	}, now); err != nil {
		t.Fatal(err)
	}
	listed, err := svc.ListNamespaceCorpus(ctx, other, 8)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || !bytes.Equal(listed[0].InputBytes, short) || listed[0].Energy != 2 {
		t.Fatalf("upsert replaced the namespace seed: %+v", listed)
	}
}

// A detector hit on exec 2 is that exec's corpus row. The locked anchor does
// not take the crash bit, even when the faulting exec opened no new bucket.
func TestLaterExecFindingStoredNotAnchor(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "finding-exec.db"))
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
		"check_semantics":   "detector",
		"coverage_kind":     "input_fingerprint",
		"seed_byte_corpus":  []any{"1111111111111111"},
	}
	id := "seg-finding-exec"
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
	const faultExec = 2
	anchorU, anchorB := fuzzengine.SegmentExecInput(inputN, 0, cfg, seeds)
	_, faultB := fuzzengine.SegmentExecInput(inputN, faultExec, cfg, seeds)
	if anchorU == fuzzengine.PackInputBytesToU64(faultB) {
		t.Fatal("anchor and fault packed to the same corpus key")
	}
	if segmentAnchorReceivesFinding(fuzzengine.SegmentResult{RecordFinding: true, FindingExec: 0}) != true {
		t.Fatal("exec 0 finding must stay on the claim anchor")
	}
	sem := fuzzengine.ParseCheckSemantics(cfg)
	seg := fuzzengine.EvalSegment(ctx, inputN, cfg, seeds, sem, func(_ context.Context, _ uint64, inputB []byte) (int32, string, error, []byte) {
		if bytes.Equal(inputB, faultB) {
			return 1, "detector", nil, nil
		}
		return 0, "", nil, nil
	})
	if !seg.RecordFinding || seg.FindingExec != faultExec || !bytes.Equal(seg.FindingInputB, faultB) {
		t.Fatalf("finding exec=%d record=%v", seg.FindingExec, seg.RecordFinding)
	}
	if segmentAnchorReceivesFinding(seg) {
		t.Fatal("exec 2 finding would be charged to the anchor")
	}
	now := time.Now().Unix()
	for _, c := range seg.ExecCoverage {
		for _, row := range []struct {
			kind   string
			bucket int
		}{{"edge", c.Edge}, {"path", c.Path}} {
			if _, err := db.ExecContext(ctx,
				`INSERT OR IGNORE INTO fuzz_coverage_seen (campaign_id, kind, bucket, first_seen_at) VALUES (?, ?, ?, ?)`,
				id, row.kind, row.bucket, now); err != nil {
				t.Fatal(err)
			}
		}
	}
	newEdge, newPath, err := svc.recordSegmentCoverage(ctx, id, inputN, cfg, seeds, seg, now, "")
	if err != nil {
		t.Fatal(err)
	}
	if newEdge || newPath {
		t.Fatalf("anchor credited with novelty edge=%v path=%v", newEdge, newPath)
	}
	if err := svc.observePoolCorpusNovelty(ctx, id, anchorU, anchorB, false, now, true, newEdge, newPath, ""); err != nil {
		t.Fatal(err)
	}
	var anchorCrash int
	if err := db.QueryRowContext(ctx,
		`SELECT is_crash FROM fuzz_pool_corpus WHERE campaign_id=? AND input_u64=?`,
		id, poolCorpusU64Arg(anchorU)).Scan(&anchorCrash); err != nil {
		t.Fatal(err)
	}
	if anchorCrash != 0 {
		t.Fatal("anchor bytes marked crashed")
	}
	var faultCrash int
	var faultRaw []byte
	if err := db.QueryRowContext(ctx,
		`SELECT input_bytes, is_crash FROM fuzz_pool_corpus WHERE campaign_id=? AND input_u64=?`,
		id, poolCorpusU64Arg(fuzzengine.PackInputBytesToU64(faultB))).Scan(&faultRaw, &faultCrash); err != nil {
		t.Fatal(err)
	}
	if faultCrash != 1 || !bytes.Equal(faultRaw, faultB) {
		t.Fatalf("faulting exec crash=%d bytes=%q", faultCrash, faultRaw)
	}
}

func TestCorpusObjectMarkerMatchesInlineSeed(t *testing.T) {
	dir := t.TempDir()
	SetCorpusObjectDir(filepath.Join(dir, "objects"))
	t.Cleanup(func() { SetCorpusObjectDir("") })
	db, err := store.Open(filepath.Join(dir, "marker.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	id := "marker-seed"
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "fuzz", Status: "running", BudgetRuns: 1,
		Config: map[string]any{"guided_scheduling": true},
	}); err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte("m"), corpusObjMinBytes+8)
	u := fuzzengine.PackInputBytesToU64(payload)
	now := time.Now().Unix()
	if _, err := db.ExecContext(ctx,
		`INSERT INTO fuzz_pool_corpus
		 (campaign_id, input_u64, input_bytes, energy, edge_bucket, path_bucket, is_crash, first_seen_at, last_seen_at, exec_count)
		 VALUES (?, ?, ?, 2, 1, 1, 0, ?, ?, 1)`,
		id, poolCorpusU64Arg(u), payload, now, now); err != nil {
		t.Fatal(err)
	}
	if err := svc.upsertPoolCorpusSeed(ctx, id, u, payload, 7, 4, 5, true, now); err != nil {
		t.Fatal(err)
	}
	var energy, crash int
	var stored []byte
	if err := db.QueryRowContext(ctx,
		`SELECT input_bytes, energy, is_crash FROM fuzz_pool_corpus WHERE campaign_id=? AND input_u64=?`,
		id, poolCorpusU64Arg(u)).Scan(&stored, &energy, &crash); err != nil {
		t.Fatal(err)
	}
	if energy != 7 || crash != 1 || !bytes.Equal(stored, payload) {
		t.Fatalf("marker update energy=%d crash=%d stored=%d", energy, crash, len(stored))
	}
}

func TestSealedCrashObserveMarksExistingSeed(t *testing.T) {
	t.Setenv("HACKME_REPORT_SEAL_PEPPER", "pool-seal-pepper")
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "sealed-crash.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	pub, _, err := fuzzreport.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	id := "sealed-crash"
	cfg := map[string]any{
		"guided_scheduling": true,
		"input_mode":        "bytes",
		"max_input_bytes":   1024,
		"report_seal_pub":   hex.EncodeToString(pub[:]),
	}
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "fuzz", Status: "running", BudgetRuns: 1, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	seed := []byte("sealed-seed-bytes")
	u := fuzzengine.PackInputBytesToU64(seed)
	now := time.Now().Unix()
	if err := svc.upsertPoolCorpusSeed(ctx, id, u, seed, 2, 1, 1, false, now); err != nil {
		t.Fatal(err)
	}
	if err := svc.observePoolCorpusNovelty(ctx, id, u, seed, true, now, true, false, false, "native_crash"); err != nil {
		t.Fatal(err)
	}
	var crash int
	var stored []byte
	if err := db.QueryRowContext(ctx,
		`SELECT input_bytes, is_crash FROM fuzz_pool_corpus WHERE campaign_id=? AND input_u64=?`,
		id, poolCorpusU64Arg(u)).Scan(&stored, &crash); err != nil {
		t.Fatal(err)
	}
	if crash != 1 {
		t.Fatalf("sealed crash left is_crash=%d", crash)
	}
	if !bytes.Equal(stored, seed) {
		t.Fatalf("sealed observe replaced stored seed: %q", stored)
	}
}

func TestSealedCrashDoesNotHideDistinctTail(t *testing.T) {
	t.Setenv("HACKME_REPORT_SEAL_PEPPER", "pool-seal-pepper")
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "sealed-tail.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	pub, _, err := fuzzreport.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	id := "sealed-tail"
	cfg := map[string]any{
		"guided_scheduling": true,
		"input_mode":        "bytes",
		"max_input_bytes":   1024,
		"report_seal_pub":   hex.EncodeToString(pub[:]),
	}
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "fuzz", Status: "running", BudgetRuns: 1, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	head := []byte("samehead")
	kept := append(append([]byte(nil), head...), []byte("-sealed-kept")...)
	crashTail := append(append([]byte(nil), head...), []byte("-CRASH")...)
	packed := fuzzengine.PackInputBytesToU64(kept)
	if fuzzengine.PackInputBytesToU64(crashTail) != packed {
		t.Fatal("sealed prefix fixture packed apart")
	}
	now := time.Now().Unix()
	if err := svc.upsertPoolCorpusSeed(ctx, id, packed, kept, 2, 1, 1, false, now); err != nil {
		t.Fatal(err)
	}
	if err := svc.observePoolCorpusNovelty(ctx, id, packed, kept, true, now, true, false, false, "native_crash"); err != nil {
		t.Fatal(err)
	}
	sha := fuzzengine.InputBytesSHA256(crashTail)
	known, err := svc.campaignCrashInputKnown(ctx, id, packed, sha)
	if err != nil {
		t.Fatal(err)
	}
	if known {
		t.Fatal("sealed crash hid a distinct tail with the same packed prefix")
	}
	sameSHA := fuzzreport.InputFingerprint(id, fuzzengine.InputBytesSHA256(kept))
	known, err = svc.campaignCrashInputKnown(ctx, id, packed, sameSHA)
	if err != nil {
		t.Fatal(err)
	}
	if known {
		t.Fatal("corpus crash mark counted as a stored finding")
	}
}
