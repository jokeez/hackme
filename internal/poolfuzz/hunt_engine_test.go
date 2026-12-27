package poolfuzz

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"hackme/internal/fuzzengine"
	"hackme/internal/hunt"
	"hackme/internal/store"
)

func TestHuntEngineByteFallbackDefaultOff(t *testing.T) {
	t.Setenv("HACKME_HUNT_ENGINE_BYTE_FALLBACK", "")
	if HuntEngineAllowByteFallback() {
		t.Fatal("default OFF for SKU honesty")
	}
	t.Setenv("HACKME_HUNT_ENGINE_BYTE_FALLBACK", "1")
	if !HuntEngineAllowByteFallback() {
		t.Fatal("explicit ON")
	}
	t.Setenv("HACKME_HUNT_ENGINE_BYTE_FALLBACK_DEEP", "")
	if HuntEngineAllowByteFallbackForConfig(map[string]any{"hunt_package": "hunt_heavy"}) {
		t.Fatal("deep must not fallback without DEEP=1")
	}
}

func TestDecideHuntEnginePayFloorOnlyBlocksEdges(t *testing.T) {
	cfg := map[string]any{"hunt_edge_pay": "floor_only"}
	kind, full := DecideHuntEnginePayForConfig(cfg, 9, 3, 0, 0, false)
	if kind != HuntEnginePayFloor || full {
		t.Fatalf("floor_only edges: kind=%s full=%v", kind, full)
	}
	kind, full = DecideHuntEnginePayForConfig(cfg, 0, 0, 1, 0, false)
	if kind != HuntEnginePayCrash || !full {
		t.Fatalf("floor_only crash must still full-pay: kind=%s full=%v", kind, full)
	}
	cfg2 := map[string]any{"hunt_edge_pay": "showmap"}
	kind, full = DecideHuntEnginePayForConfig(cfg2, 2, 1, 0, 0, false)
	if kind != HuntEnginePayEdges || !full {
		t.Fatalf("showmap edges: kind=%s full=%v", kind, full)
	}
}

func TestDecideHuntEnginePayIgnoresMinerEdges(t *testing.T) {
	t.Setenv("HACKME_HUNT_COVERAGE_ENGINE", "1")
	// Fake miner edges must not unlock full pay without coordinator proof.
	kind, full := DecideHuntEnginePay(0, 0, 0, 9999, true)
	if full || kind != HuntEnginePayFloor {
		t.Fatalf("empty CLEAN want floor, got kind=%s full=%v", kind, full)
	}
	kind, full = DecideHuntEnginePay(3, 2, 0, 0, false)
	if !full || kind != HuntEnginePayEdges {
		t.Fatalf("proven edges want full, got kind=%s full=%v", kind, full)
	}
	kind, full = DecideHuntEnginePay(0, 0, 1, 0, false)
	if !full || kind != HuntEnginePayCrash {
		t.Fatalf("crash want full, got kind=%s full=%v", kind, full)
	}
	kind, full = DecideHuntEnginePay(0, 5, 0, 100, true)
	if full || kind != HuntEnginePayFloor {
		t.Fatalf("seeds without proven edges → floor, got kind=%s full=%v", kind, full)
	}
}

func TestWorkerSupportsHuntEngine(t *testing.T) {
	if WorkerSupportsHuntEngine(nil, hunt.EngineLibFuzzer) {
		t.Fatal("legacy must not imply libfuzzer")
	}
	if !WorkerSupportsHuntEngine(nil, hunt.EngineByte) {
		t.Fatal("legacy implies byte")
	}
	ads := []string{hunt.EngineLibFuzzer, hunt.EngineByte}
	if !WorkerSupportsHuntEngine(ads, hunt.EngineLibFuzzer) {
		t.Fatal("libfuzzer advertised")
	}
	if WorkerSupportsHuntEngine(ads, hunt.EngineAFLPP) {
		t.Fatal("afl not advertised")
	}
}

func TestWorkerHuntEnginesParse(t *testing.T) {
	got := WorkerHuntEngines("libfuzzer,aflpp,byte,libfuzzer")
	if len(got) != 3 {
		t.Fatalf("got %#v", got)
	}
}

func TestLeaseProvenTrack(t *testing.T) {
	clearLeaseProven("c1", 7)
	noteLeaseProven("c1", 7, 2, 1, 0, hunt.EngineLibFuzzer, "v1")
	noteLeaseProven("c1", 7, 1, 0, 1, "", "")
	tr := peekLeaseProven("c1", 7)
	if tr.SeedsAccepted != 3 || tr.ProvenEdges != 1 || tr.CrashesOK != 1 {
		t.Fatalf("peek %#v", tr)
	}
	taken := takeLeaseProven("c1", 7)
	if taken.ProvenEdges != 1 {
		t.Fatalf("take %#v", taken)
	}
	if peekLeaseProven("c1", 7).SeedsAccepted != 0 {
		t.Fatal("should be cleared")
	}
}

func TestStampHuntProvenOnSubmitKeepsAudit(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "stamp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := &Service{DB: db}
	cid := "camp-stamp"
	_, err = db.Exec(`INSERT INTO fuzz_campaigns(id, campaign_type, title, status, config_json, created_at)
		VALUES(?,?,?,?,?,1)`, cid, "hunt", "t", "running", `{"work_kind":"hunt_shard"}`)
	if err != nil {
		t.Fatal(err)
	}
	res, err := db.Exec(`INSERT INTO fuzz_work_items(campaign_id, input_n, status, lease_owner, lease_until, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?)`, cid, 1, "leased", "worker-stamp", 9999999999, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	itemID, _ := res.LastInsertId()
	svc.noteLeaseProvenPersist(context.Background(), cid, itemID, "worker-stamp", 3, 2, 0, hunt.EngineLibFuzzer, "libfuzzer")
	proven := svc.takeLeaseProvenPersist(context.Background(), cid, itemID)
	svc.stampHuntProvenOnSubmit(context.Background(), cid, itemID, "worker-stamp", proven, hunt.EngineLibFuzzer, "libfuzzer-vtest")
	var edges, seeds int
	var eng, ver string
	if err := db.QueryRow(`SELECT hunt_proven_edges, hunt_proven_seeds, hunt_proven_engine, hunt_proven_engine_ver
		FROM fuzz_work_items WHERE campaign_id=? AND id=?`, cid, itemID).Scan(&edges, &seeds, &eng, &ver); err != nil {
		t.Fatal(err)
	}
	if edges != 2 || seeds != 3 || eng != hunt.EngineLibFuzzer || ver != "libfuzzer-vtest" {
		t.Fatalf("stamp edges=%d seeds=%d eng=%q ver=%q", edges, seeds, eng, ver)
	}
	// Foreign stamp must not overwrite after ownership moved.
	_, _ = db.Exec(`UPDATE fuzz_work_items SET lease_owner='bob' WHERE id=?`, itemID)
	svc.stampHuntProvenOnSubmit(context.Background(), cid, itemID, "alice", leaseProvenTrack{ProvenEdges: 99, SeedsAccepted: 99}, hunt.EngineLibFuzzer, "evil")
	_ = db.QueryRow(`SELECT hunt_proven_edges, hunt_proven_seeds FROM fuzz_work_items WHERE id=?`, itemID).Scan(&edges, &seeds)
	if edges != 2 || seeds != 3 {
		t.Fatalf("foreign stamp overwrote: edges=%d seeds=%d", edges, seeds)
	}
}

func TestStampHuntProvenOnSubmitRejectsExpiredLease(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "stamp-expired.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := &Service{DB: db}
	cid := "camp-stamp-expired"
	_, err = db.Exec(`INSERT INTO fuzz_campaigns(id, campaign_type, title, status, config_json, created_at)
		VALUES(?,?,?,?,?,1)`, cid, "hunt", "t", "running", `{"work_kind":"hunt_shard"}`)
	if err != nil {
		t.Fatal(err)
	}
	res, err := db.Exec(`INSERT INTO fuzz_work_items(campaign_id, input_n, status, lease_owner, lease_until, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?)`, cid, 1, "leased", "worker-stamp", 9999999999, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	itemID, _ := res.LastInsertId()
	svc.stampHuntProvenOnSubmit(context.Background(), cid, itemID, "worker-stamp",
		leaseProvenTrack{ProvenEdges: 4, SeedsAccepted: 5, CrashesOK: 1}, hunt.EngineLibFuzzer, "live")
	var edges, seeds, crashes int
	var eng, ver, status, owner string
	if err := db.QueryRow(`SELECT hunt_proven_edges, hunt_proven_seeds, hunt_proven_crashes,
		COALESCE(hunt_proven_engine,''), COALESCE(hunt_proven_engine_ver,''),
		status, COALESCE(lease_owner,'')
		FROM fuzz_work_items WHERE id=?`, itemID).Scan(&edges, &seeds, &crashes, &eng, &ver, &status, &owner); err != nil {
		t.Fatal(err)
	}
	if edges != 4 || seeds != 5 || crashes != 1 || eng != hunt.EngineLibFuzzer || ver != "live" {
		t.Fatalf("live stamp edges=%d seeds=%d crashes=%d eng=%q ver=%q", edges, seeds, crashes, eng, ver)
	}
	if _, err := db.Exec(`UPDATE fuzz_work_items SET lease_until=? WHERE id=? AND status='leased'`, time.Now().Unix()-5, itemID); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT status, COALESCE(lease_owner,'') FROM fuzz_work_items WHERE id=?`, itemID).Scan(&status, &owner); err != nil {
		t.Fatal(err)
	}
	if status != "leased" || owner != "worker-stamp" {
		t.Fatalf("precondition: status=%q owner=%q", status, owner)
	}
	svc.stampHuntProvenOnSubmit(context.Background(), cid, itemID, "worker-stamp",
		leaseProvenTrack{ProvenEdges: 99, SeedsAccepted: 99, CrashesOK: 9}, hunt.EngineLibFuzzer, "expired")
	if err := db.QueryRow(`SELECT hunt_proven_edges, hunt_proven_seeds, hunt_proven_crashes,
		COALESCE(hunt_proven_engine,''), COALESCE(hunt_proven_engine_ver,''), status
		FROM fuzz_work_items WHERE id=?`, itemID).Scan(&edges, &seeds, &crashes, &eng, &ver, &status); err != nil {
		t.Fatal(err)
	}
	if status != "leased" {
		t.Fatalf("reclaim must not have changed status, got %q", status)
	}
	if edges != 4 || seeds != 5 || crashes != 1 || eng != hunt.EngineLibFuzzer || ver != "live" {
		t.Fatalf("expired lease stamped hunt_proven_*: edges=%d seeds=%d crashes=%d eng=%q ver=%q", edges, seeds, crashes, eng, ver)
	}
}

func TestNoteLeaseProvenBoundToOwnerAndClearedOnTransfer(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "bind.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := &Service{DB: db}
	ctx := context.Background()
	cid := "camp-proven-bind"
	_, err = db.Exec(`INSERT INTO fuzz_campaigns(id, campaign_type, title, status, config_json, created_at)
		VALUES(?,?,?,?,?,1)`, cid, "hunt", "t", "running", `{"work_kind":"hunt_shard","pool_distributed":true}`)
	if err != nil {
		t.Fatal(err)
	}
	res, err := db.Exec(`INSERT INTO fuzz_work_items(campaign_id, input_n, status, lease_owner, lease_until, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?)`, cid, 1, "leased", "alice", 9999999999, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	itemID, _ := res.LastInsertId()

	// Foreign owner must not credit prove.
	svc.noteLeaseProvenPersist(ctx, cid, itemID, "eve", 9, 9, 0, hunt.EngineLibFuzzer, "evil")
	var edges, seeds int
	_ = db.QueryRow(`SELECT hunt_proven_edges, hunt_proven_seeds FROM fuzz_work_items WHERE id=?`, itemID).
		Scan(&edges, &seeds)
	if edges != 0 || seeds != 0 {
		t.Fatalf("foreign prove leaked: edges=%d seeds=%d", edges, seeds)
	}
	if peekLeaseProven(cid, itemID).ProvenEdges != 0 {
		t.Fatal("foreign prove must not touch memory either")
	}

	svc.noteLeaseProvenPersist(ctx, cid, itemID, "alice", 2, 5, 0, hunt.EngineLibFuzzer, "ok")
	_ = db.QueryRow(`SELECT hunt_proven_edges, hunt_proven_seeds FROM fuzz_work_items WHERE id=?`, itemID).
		Scan(&edges, &seeds)
	if edges != 5 || seeds != 2 {
		t.Fatalf("owner prove: edges=%d seeds=%d", edges, seeds)
	}

	// Release clears durable + memory so successor cannot inherit PayRun.
	ok, err := svc.ReleaseWorkLease(ctx, cid, itemID, "alice")
	if err != nil || !ok {
		t.Fatalf("release: ok=%v err=%v", ok, err)
	}
	_ = db.QueryRow(`SELECT hunt_proven_edges, hunt_proven_seeds FROM fuzz_work_items WHERE id=?`, itemID).
		Scan(&edges, &seeds)
	if edges != 0 || seeds != 0 {
		t.Fatalf("after release want zero prove, got edges=%d seeds=%d", edges, seeds)
	}
	if peekLeaseProven(cid, itemID).ProvenEdges != 0 {
		t.Fatal("memory prove must clear on release")
	}

	// Reclaim keeps durable prove for force-complete, clears memory only.
	_, _ = db.Exec(`UPDATE fuzz_work_items SET status='leased', lease_owner='alice', lease_until=1,
		hunt_proven_edges=7, hunt_proven_seeds=3 WHERE id=?`, itemID)
	noteLeaseProven(cid, itemID, 3, 7, 0, hunt.EngineLibFuzzer, "stale")
	now := int64(100)
	n, err := svc.ReclaimExpiredLeases(ctx, now)
	if err != nil || n != 1 {
		t.Fatalf("reclaim n=%d err=%v", n, err)
	}
	var st string
	_ = db.QueryRow(`SELECT status, hunt_proven_edges, hunt_proven_seeds FROM fuzz_work_items WHERE id=?`, itemID).
		Scan(&st, &edges, &seeds)
	if st != "pending" || edges != 7 || seeds != 3 {
		t.Fatalf("reclaim should keep durable prove: status=%s edges=%d seeds=%d", st, edges, seeds)
	}
	if peekLeaseProven(cid, itemID).ProvenEdges != 0 {
		t.Fatal("memory must clear on reclaim")
	}

	// Successor claim zeros prove so bob cannot inherit alice PayRun credit.
	_, _ = db.Exec(`UPDATE fuzz_campaigns SET status='running' WHERE id=?`, cid)
	cfgJSON := `{"pool_distributed":true,"work_kind":"hunt_shard","check_semantics":"detector","wasm_check_hex":"0061736d0100000001060160017e017f0302010007090105636865636b00000a0601040041010b"}`
	_, _ = db.Exec(`UPDATE fuzz_campaigns SET config_json=? WHERE id=?`, cfgJSON, cid)
	// claimOnePendingInCampaign requires harness for Hunt — use Dig-style property instead.
	_, _ = db.Exec(`UPDATE fuzz_campaigns SET campaign_type='property', config_json=? WHERE id=?`,
		`{"pool_distributed":true,"check_semantics":"detector","wasm_check_hex":"0061736d0100000001060160017e017f0302010007090105636865636b00000a0601040041010b"}`, cid)
	// A predecessor proved a crash on this pending row (durable column + memory
	// track). The finding is honored out of band via fuzz_findings; the successor
	// must NOT inherit it into a shard PayRun.
	_, _ = db.Exec(`UPDATE fuzz_work_items SET hunt_proven_crashes=3 WHERE id=?`, itemID)
	noteLeaseProven(cid, itemID, 0, 0, 3, hunt.EngineLibFuzzer, "stale")
	work, ok, err := svc.claimOnePendingInCampaign(ctx, "bob", cid, now+10)
	if err != nil || !ok {
		t.Fatalf("claim successor: ok=%v err=%v", ok, err)
	}
	var crashes int
	_ = db.QueryRow(`SELECT hunt_proven_edges, hunt_proven_seeds, hunt_proven_crashes FROM fuzz_work_items WHERE id=?`, work.ItemID).
		Scan(&edges, &seeds, &crashes)
	if edges != 0 || seeds != 0 || crashes != 0 {
		t.Fatalf("successor lease must zero prove: edges=%d seeds=%d crashes=%d", edges, seeds, crashes)
	}
	if peekLeaseProven(cid, itemID).CrashesOK != 0 {
		t.Fatal("successor claim must clear the predecessor crash from the memory track")
	}
}

func TestApplyHuntEngineByteFallback(t *testing.T) {
	w := &ClaimedWork{
		HuntEngine:         hunt.EngineLibFuzzer,
		EngineLeaseSec:     60,
		ExecPerUnit:        1,
		IterationsPerShard: 48,
		CoverageKind:       "hunt_libfuzzer",
	}
	ApplyHuntEngineByteFallback(w, map[string]any{"iterations_per_shard": 48})
	if w.HuntEngine != hunt.EngineByte || w.EngineLeaseSec != 0 || w.ExecPerUnit != 48 {
		t.Fatalf("fallback %#v", w)
	}
}

func TestRegisterCampaignStampsHuntLiteEngine(t *testing.T) {
	t.Setenv("HACKME_HUNT_COVERAGE_ENGINE", "1")
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "stamp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	id := "hunt-stamp-lite"
	cfg := map[string]any{
		"pool_distributed": true,
		"work_kind":        "hunt_shard",
		"campaign_type":    "hunt",
		"hunt_package":     "hunt_lite",
		"budget_hmc":       20,
		"budget_shards":    8,
		// intentionally omit hunt_engine (legacy bootstrap nodes)
	}
	if err := svc.RegisterCampaign(context.Background(), Campaign{
		ID: id, CampaignType: "hunt", Status: "running", BudgetRuns: 8, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := db.QueryRow(`SELECT config_json FROM fuzz_campaigns WHERE id=?`, id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	got := map[string]any{}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if eng, _ := got["hunt_engine"].(string); eng != hunt.EngineLibFuzzer {
		t.Fatalf("hunt_engine=%v want libfuzzer (raw keys=%v)", got["hunt_engine"], got)
	}
	if prof, _ := got["hunt_engine_profile"].(string); prof != hunt.EngineProfileFleet {
		t.Fatalf("profile=%v", got["hunt_engine_profile"])
	}
}

func TestHuntSubmitExecExpected(t *testing.T) {
	t.Setenv("HACKME_HUNT_COVERAGE_ENGINE", "1")
	cfg := map[string]any{"iterations_per_shard": 48, "work_kind": "hunt_shard", "hunt_engine": "libfuzzer"}
	if got := huntSubmitExecExpected(cfg, SubmitRequest{HuntEngine: hunt.EngineLibFuzzer}); got != 1 {
		t.Fatalf("engine want 1 got %d", got)
	}
	if got := huntSubmitExecExpected(cfg, SubmitRequest{HuntEngine: hunt.EngineByte}); got != 48 {
		t.Fatalf("byte want 48 got %d", got)
	}
	// Legacy omit → L1 iterations (must not infer libfuzzer from campaign cfg).
	if got := huntSubmitExecExpected(cfg, SubmitRequest{}); got != 48 {
		t.Fatalf("legacy omit want 48 got %d", got)
	}
	if huntEngineSubmitMode(SubmitRequest{}) {
		t.Fatal("empty hunt_engine must not be engine mode")
	}
}

func TestBuildHuntClaimCoverageEngine(t *testing.T) {
	t.Setenv("HACKME_HUNT_COVERAGE_ENGINE", "1")
	t.Setenv("HACKME_HUNT_ENGINE", "libfuzzer")
	// Smoke: parsing + exec expected only (full claim needs harness DB).
	cfg := map[string]any{
		"work_kind": "hunt_shard", "campaign_type": "hunt",
		"hunt_engine": "libfuzzer", "iterations_per_shard": 48,
	}
	if eng := hunt.HuntEngineFromConfig(cfg); eng != hunt.EngineLibFuzzer {
		t.Fatalf("engine %q", eng)
	}
	if !HuntEngineEnabled() {
		t.Fatal("enabled")
	}
}

func TestCheckHuntEngineWallFloor(t *testing.T) {
	t.Setenv("HACKME_HUNT_COVERAGE_ENGINE", "1")
	t.Setenv("HACKME_HUNT_ENGINE_MIN_WALL_MS", "")
	cfg := map[string]any{"hunt_engine": "libfuzzer", "engine_lease_sec": 60}
	req := SubmitRequest{HuntEngine: "libfuzzer", DurationMS: 999_999} // client ms ignored
	if err := checkHuntEngineWallFloor(req, cfg, 2); err == nil {
		t.Fatal("server wall 2ms must reject")
	}
	if err := checkHuntEngineWallFloor(req, cfg, 55_000); err != nil {
		t.Fatalf("server wall 55s ok: %v", err)
	}
	t.Setenv("HACKME_HUNT_ENGINE_MIN_WALL_MS", "0")
	if err := checkHuntEngineWallFloor(req, cfg, 1); err != nil {
		t.Fatalf("escape: %v", err)
	}
}

func TestProveHuntCorpusSeedEdgesSkipsHarnessOnCrashOnly(t *testing.T) {
	called := 0
	prev := resolveCoverageHarness
	t.Cleanup(func() { resolveCoverageHarness = prev })
	resolveCoverageHarness = func(context.Context, string, string, ...hunt.CoverageHarnessOpts) (string, bool, error) {
		called++
		return "", false, nil
	}
	svc := &Service{}
	cfg := map[string]any{"campaign_type": "hunt", "hunt_engine": "libfuzzer", "upstream_target_id": "jsmn"}
	n, err := svc.ProveHuntCorpusSeedEdges(context.Background(), "c-crash-only", cfg, []fuzzengine.PoolCorpusSeed{
		{InputBytes: nil},
		{},
		{Input: 0x4c},
	}, 1)
	if err != nil || n != 0 || called != 0 {
		t.Fatalf("n=%d err=%v called=%d", n, err, called)
	}

	n, err = svc.ProveHuntCorpusSeedEdges(context.Background(), "c-seed", cfg, []fuzzengine.PoolCorpusSeed{
		{InputBytes: []byte(`{"a":1}`)},
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if called != 1 {
		t.Fatalf("seed-bearing prove must resolve harness, called=%d", called)
	}
	// The stub resolves no harness, so nothing can be proved: n was being discarded here.
	if n != 0 {
		t.Fatalf("no harness resolved, so no edges can be proved: n=%d", n)
	}
}

func TestProveHuntCorpusSeedEdgesRequiresHarnessExec(t *testing.T) {
	t.Setenv("HACKME_HUNT_COVERAGE_ENGINE", "1")
	t.Setenv("HACKME_POOL_HUNT_REPLAY", "1")
	orig := huntEngineSeedExec
	prevResolve := resolveCoverageHarness
	t.Cleanup(func() {
		huntEngineSeedExec = orig
		resolveCoverageHarness = prevResolve
	})
	resolveCoverageHarness = func(context.Context, string, string, ...hunt.CoverageHarnessOpts) (string, bool, error) {
		return "", false, nil
	}

	// Without harness exec, structural novelty must not count.
	huntEngineSeedExec = func(context.Context, *Service, string, map[string]any, []byte) (bool, bool, string, error) {
		return false, false, "", nil
	}
	svc := &Service{}
	cfg := map[string]any{
		"work_kind": "hunt_shard", "campaign_type": "hunt",
		"upstream_target_id": "jsmn", "harness_hash": "x",
	}
	seeds := []fuzzengine.PoolCorpusSeed{{InputBytes: []byte(`{"novel":true}`), Energy: 2}}
	n, err := svc.ProveHuntCorpusSeedEdges(context.Background(), "c-prove", cfg, seeds, 1)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("want 0 proven without harness exec, got %d", n)
	}

	// Harness CLEAN + new bucket → counts (recordCoverage needs DB; use stub Service with nil DB
	// would fail — only assert crash path skips edge count).
	huntEngineSeedExec = func(context.Context, *Service, string, map[string]any, []byte) (bool, bool, string, error) {
		return true, true, "hunt_crash:test", nil
	}
	n, err = svc.ProveHuntCorpusSeedEdges(context.Background(), "c-prove", cfg, seeds, 1)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("crash seeds must not count as edge prove, got %d", n)
	}
}

func TestHuntProveInformationalTrapKeepsCoverage(t *testing.T) {
	if !huntProveInformationalTrap("hunt_sanitizer:ubsan/null-deref") {
		t.Fatal("UBSan hygiene must still be eligible for showmap")
	}
	if !huntProveInformationalTrap("hunt_sanitizer:lsan/direct-leak") {
		t.Fatal("LSan hygiene must still be eligible for showmap")
	}
	if huntProveInformationalTrap("hunt_crash:heap-buffer-overflow") {
		t.Fatal("ASAN crash must stay off the edge path")
	}
	if huntProveInformationalTrap("hunt_crash:test") {
		t.Fatal("security crash trap must stay off the edge path")
	}
	if huntProveInformationalTrap("") {
		t.Fatal("empty trap is not informational")
	}
	if huntProveInformationalTrap("hunt_sanitizer:msan/uninitialized-value") {
		t.Fatal("MSAN is not an ASAN coverage-prove exception")
	}
	if huntProveInformationalTrap("hunt_sanitizer:signal/needs_triage") {
		t.Fatal("signal trap must stay off the edge path")
	}
	if huntProveInformationalTrap("hunt_crash:unknown") {
		t.Fatal("unknown crash trap must stay off the edge path")
	}
}

func TestProveHuntCorpusSeedEdgesInformationalTrapStillShowmaps(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "prove-ubsan.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	prevExec := huntEngineSeedExec
	prevResolve := resolveCoverageHarness
	prevShow := showmapCoverageBitmap
	t.Cleanup(func() {
		huntEngineSeedExec = prevExec
		resolveCoverageHarness = prevResolve
		showmapCoverageBitmap = prevShow
	})
	resolveCoverageHarness = func(context.Context, string, string, ...hunt.CoverageHarnessOpts) (string, bool, error) {
		return "/tmp/hunt-cov-harness", true, nil
	}
	showCalls := 0
	showmapCoverageBitmap = func(context.Context, string, []byte) ([]byte, error) {
		showCalls++
		return []byte{0, 1, 0, 2}, nil
	}
	cfg := map[string]any{"campaign_type": "hunt", "hunt_engine": "libfuzzer", "upstream_target_id": "lua"}
	seeds := []fuzzengine.PoolCorpusSeed{{InputBytes: []byte("return 1")}}
	svc := &Service{DB: db}

	huntEngineSeedExec = func(context.Context, *Service, string, map[string]any, []byte) (bool, bool, string, error) {
		return true, true, "hunt_sanitizer:ubsan/null-deref", nil
	}
	n, err := svc.ProveHuntCorpusSeedEdges(context.Background(), "c-ubsan", cfg, seeds, 1)
	if err != nil {
		t.Fatal(err)
	}
	if showCalls != 1 {
		t.Fatalf("UBSan hygiene must still showmap, calls=%d", showCalls)
	}
	if n != 1 {
		t.Fatalf("UBSan hygiene with bitmap must prove an edge, n=%d", n)
	}

	showCalls = 0
	huntEngineSeedExec = func(context.Context, *Service, string, map[string]any, []byte) (bool, bool, string, error) {
		return true, true, "hunt_sanitizer:lsan/direct-leak", nil
	}
	n, err = svc.ProveHuntCorpusSeedEdges(context.Background(), "c-lsan", cfg, seeds, 2)
	if err != nil {
		t.Fatal(err)
	}
	if showCalls != 1 || n != 1 {
		t.Fatalf("LSan hygiene must still prove coverage: calls=%d n=%d", showCalls, n)
	}

	showCalls = 0
	huntEngineSeedExec = func(context.Context, *Service, string, map[string]any, []byte) (bool, bool, string, error) {
		return true, true, "hunt_crash:heap-buffer-overflow", nil
	}
	n, err = svc.ProveHuntCorpusSeedEdges(context.Background(), "c-asan", cfg, seeds, 3)
	if err != nil {
		t.Fatal(err)
	}
	if showCalls != 0 || n != 0 {
		t.Fatalf("security crash must skip showmap: calls=%d n=%d", showCalls, n)
	}

	showCalls = 0
	huntEngineSeedExec = func(context.Context, *Service, string, map[string]any, []byte) (bool, bool, string, error) {
		return true, true, "", nil
	}
	n, err = svc.ProveHuntCorpusSeedEdges(context.Background(), "c-empty-trap", cfg, seeds, 4)
	if err != nil {
		t.Fatal(err)
	}
	if showCalls != 0 || n != 0 {
		t.Fatalf("empty trap crash must fail closed: calls=%d n=%d", showCalls, n)
	}

	showCalls = 0
	huntEngineSeedExec = func(context.Context, *Service, string, map[string]any, []byte) (bool, bool, string, error) {
		return true, true, "hunt_sanitizer:signal/needs_triage", nil
	}
	n, err = svc.ProveHuntCorpusSeedEdges(context.Background(), "c-signal", cfg, seeds, 5)
	if err != nil {
		t.Fatal(err)
	}
	if showCalls != 0 || n != 0 {
		t.Fatalf("signal trap must skip showmap: calls=%d n=%d", showCalls, n)
	}

	showCalls = 0
	huntEngineSeedExec = func(context.Context, *Service, string, map[string]any, []byte) (bool, bool, string, error) {
		return false, false, "", errors.New("poolfuzz: hunt replay slot")
	}
	n, err = svc.ProveHuntCorpusSeedEdges(context.Background(), "c-infra", cfg, seeds, 6)
	if err != nil {
		t.Fatal(err)
	}
	if showCalls != 0 || n != 0 {
		t.Fatalf("infra error must fail closed: calls=%d n=%d", showCalls, n)
	}
}

func TestProveHuntCorpusSeedEdgesPaysUniqueBitmapNotFingerprint(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "prove-unique.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	prevExec := huntEngineSeedExec
	prevResolve := resolveCoverageHarness
	prevShow := showmapCoverageBitmap
	t.Cleanup(func() {
		huntEngineSeedExec = prevExec
		resolveCoverageHarness = prevResolve
		showmapCoverageBitmap = prevShow
	})
	resolveCoverageHarness = func(context.Context, string, string, ...hunt.CoverageHarnessOpts) (string, bool, error) {
		return "/tmp/hunt-cov-harness", true, nil
	}
	huntEngineSeedExec = func(context.Context, *Service, string, map[string]any, []byte) (bool, bool, string, error) {
		return true, false, "", nil
	}

	// Same peak index/value, different maps: the 257-slot fingerprint collides,
	// the coordinator bitmap hash does not.
	first := []byte{0, 5, 0, 1}
	second := []byte{0, 5, 1, 0}
	if !fuzzengine.BitmapHasCoverageSignal(first) || !fuzzengine.BitmapHasCoverageSignal(second) {
		t.Fatal("fixture bitmap has no coverage signal")
	}
	edgeA, _ := fuzzengine.CoverageBucketsForExec(nil, 0, []byte("a"), first)
	edgeB, _ := fuzzengine.CoverageBucketsForExec(nil, 0, []byte("b"), second)
	if edgeA != edgeB {
		t.Fatalf("fixture fingerprints diverged: %d vs %d", edgeA, edgeB)
	}

	showmapCoverageBitmap = func(_ context.Context, _ string, input []byte) ([]byte, error) {
		if string(input) == "second" {
			return append([]byte(nil), second...), nil
		}
		return append([]byte(nil), first...), nil
	}
	cfg := map[string]any{"campaign_type": "hunt", "hunt_engine": "libfuzzer", "upstream_target_id": "lua"}
	svc := &Service{DB: db}

	n, err := svc.ProveHuntCorpusSeedEdges(context.Background(), "c-unique", cfg, []fuzzengine.PoolCorpusSeed{
		{InputBytes: []byte("first")},
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("first unique bitmap must prove, n=%d", n)
	}

	n, err = svc.ProveHuntCorpusSeedEdges(context.Background(), "c-unique", cfg, []fuzzengine.PoolCorpusSeed{
		{InputBytes: []byte("second")},
	}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("new bitmap with the same fingerprint must still prove, n=%d", n)
	}

	n, err = svc.ProveHuntCorpusSeedEdges(context.Background(), "c-unique", cfg, []fuzzengine.PoolCorpusSeed{
		{InputBytes: []byte("second")},
	}, 3)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("replayed bitmap must not pay again, n=%d", n)
	}

	var proven int
	if err := db.QueryRow(`SELECT COUNT(*) FROM fuzz_coverage_seen WHERE campaign_id=? AND kind=?`, "c-unique", "proven_edge").Scan(&proven); err != nil {
		t.Fatal(err)
	}
	if proven != 2 {
		t.Fatalf("want 2 unique proven bitmaps, got %d", proven)
	}
}

func TestProveHuntCorpusSeedEdgesStopsAtBudget(t *testing.T) {
	prevBudget := proveBudget
	prevExec := huntEngineSeedExec
	prevResolve := resolveCoverageHarness
	t.Cleanup(func() {
		proveBudget = prevBudget
		huntEngineSeedExec = prevExec
		resolveCoverageHarness = prevResolve
	})
	proveBudget = func() time.Duration { return time.Millisecond }
	resolveCoverageHarness = func(context.Context, string, string, ...hunt.CoverageHarnessOpts) (string, bool, error) {
		return "", false, nil
	}
	execs := 0
	huntEngineSeedExec = func(context.Context, *Service, string, map[string]any, []byte) (bool, bool, string, error) {
		execs++
		time.Sleep(20 * time.Millisecond)
		return true, false, "", nil
	}
	seeds := make([]fuzzengine.PoolCorpusSeed, 6)
	for i := range seeds {
		seeds[i] = fuzzengine.PoolCorpusSeed{InputBytes: []byte{byte(i + 1)}}
	}
	cfg := map[string]any{"campaign_type": "hunt", "hunt_engine": "libfuzzer", "upstream_target_id": "jsmn"}
	if _, err := (&Service{}).ProveHuntCorpusSeedEdges(context.Background(), "c-budget", cfg, seeds, 1); err != nil {
		t.Fatal(err)
	}
	if execs < 1 || execs >= len(seeds) {
		t.Fatalf("prove execs=%d want stopped before %d", execs, len(seeds))
	}
}
