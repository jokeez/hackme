package poolfuzz

import (
	"context"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hackme/internal/fuzzengine"
	"hackme/internal/store"
)

func TestGuidedCrashSubmitStillRecordsFinding(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "guided-finding.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	raw, err := os.ReadFile("../fuzzingcli/embedded/rust_script_push_bounds_guard.wasm")
	if err != nil {
		t.Fatal(err)
	}
	violation := fuzzengine.U64LayoutToBytes(0x4c | (521 << 8))
	cfg := PilotBytesCorpusConfig(hex.EncodeToString(raw), fuzzengine.DefaultMaxInputBytesStd, []any{hex.EncodeToString(violation)}, true)
	cfg["mutation_rounds"] = 0
	id := "guided-finding"
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "property", Title: "guided finding", Status: "running",
		BudgetRuns: 2, BudgetSeconds: 60, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureWorkItems(ctx, id, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	w, ok, err := svc.Claim(ctx, "worker-guided", time.Now().Unix())
	if err != nil || !ok {
		t.Fatalf("claim ok=%v err=%v", ok, err)
	}
	cr, _, trap, err := ExecuteLocallyBytes(ctx, w.WasmCheckHex, w.InputBytes, 800)
	if err != nil {
		t.Fatal(err)
	}
	if cr != 1 {
		t.Fatalf("expected violation, got %d trap=%q bytes=%x", cr, trap, w.InputBytes)
	}
	if err := svc.Submit(ctx, SubmitRequest{
		WorkerID: "worker-guided", WorkID: w.WorkID, CampaignID: w.CampaignID,
		ItemID: w.ItemID, InputN: w.InputN, ActualInput: w.ActualInput, InputBytes: w.InputBytes,
		CheckResult: cr, DurationMS: 1, Trap: trap,
	}); err != nil {
		t.Fatal(err)
	}
	var findings, crashRows int
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_findings WHERE campaign_id=?`, id).Scan(&findings)
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_pool_corpus WHERE campaign_id=? AND is_crash=1`, id).Scan(&crashRows)
	if findings < 1 {
		t.Fatalf("guided crash submit recorded findings=%d crash_rows=%d", findings, crashRows)
	}
	if crashRows < 1 {
		t.Fatal("guided crash submit did not mark the corpus row")
	}
}

func TestCorpusCrashMarkWithoutFindingDoesNotSuppressSubmit(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "guided-mark.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := &Service{DB: db}
	ctx := context.Background()
	raw, err := os.ReadFile("../fuzzingcli/embedded/rust_script_push_bounds_guard.wasm")
	if err != nil {
		t.Fatal(err)
	}
	violation := fuzzengine.U64LayoutToBytes(0x4c | (521 << 8))
	cfg := PilotBytesCorpusConfig(hex.EncodeToString(raw), fuzzengine.DefaultMaxInputBytesStd, []any{hex.EncodeToString(violation)}, true)
	cfg["mutation_rounds"] = 0
	id := "guided-mark"
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "property", Title: "guided mark", Status: "running",
		BudgetRuns: 2, BudgetSeconds: 60, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureWorkItems(ctx, id, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	w, ok, err := svc.Claim(ctx, "worker-guided-mark", time.Now().Unix())
	if err != nil || !ok {
		t.Fatalf("claim ok=%v err=%v", ok, err)
	}
	now := time.Now().Unix()
	if err := svc.upsertPoolCorpusSeed(ctx, id, w.ActualInput, w.InputBytes, 4, 1, 1, true, now); err != nil {
		t.Fatal(err)
	}
	sha := fuzzengine.InputBytesSHA256(w.InputBytes)
	known, err := svc.campaignCrashInputKnown(ctx, id, w.ActualInput, sha)
	if err != nil {
		t.Fatal(err)
	}
	if known {
		t.Fatal("crash-marked corpus row suppressed a missing finding")
	}
	if err := svc.Submit(ctx, SubmitRequest{
		WorkerID: "worker-guided-mark", WorkID: w.WorkID, CampaignID: w.CampaignID,
		ItemID: w.ItemID, InputN: w.InputN, ActualInput: w.ActualInput, InputBytes: w.InputBytes,
		CheckResult: 1, DurationMS: 1, Trap: "guided corpus mark without finding",
	}); err != nil {
		t.Fatal(err)
	}
	var findings int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_findings WHERE campaign_id=?`, id).Scan(&findings); err != nil {
		t.Fatal(err)
	}
	if findings < 1 {
		t.Fatal("submit after a corpus crash mark recorded no finding")
	}
}
