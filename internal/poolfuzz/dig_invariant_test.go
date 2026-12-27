package poolfuzz

import (
	"context"
	"database/sql"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"hackme/internal/fuzzengine"
	"hackme/internal/fuzzingcli"
	"hackme/internal/sandbox"
	"hackme/internal/store"
)

const (
	wasmRet0Hex = "0061736d0100000001060160017e017f0302010007090105636865636b00000a0601040041000b"
	wasmRet1Hex = "0061736d0100000001060160017e017f0302010007090105636865636b00000a0601040041010b"
	wasmRet2Hex = "0061736d0100000001060160017e017f0302010007090105636865636b00000a0601040041020b"
	// Well-formed malformed_state word: version=1, kind=1, payload_len=8, reserved=0.
	wellFormedState = uint64(0x8101)
)

func openInvDB(t *testing.T) (*sql.DB, *Service) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "inv.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, &Service{DB: db}
}

func firstWorkItemID(t *testing.T, db *sql.DB, campaignID string) int64 {
	t.Helper()
	var id int64
	if err := db.QueryRow(`SELECT id FROM fuzz_work_items WHERE campaign_id=? ORDER BY id LIMIT 1`, campaignID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func submitInvCampaign(t *testing.T, ctx context.Context, db *sql.DB, svc *Service, id, wasmHex string, seed uint64, workerRet int32) (findings int, ftype string) {
	t.Helper()
	cfg := fuzzengine.NormalizeCampaignConfig(map[string]any{
		"pool_distributed": true,
		"check_semantics":  "invariant",
		"wasm_check_hex":   wasmHex,
		"seed_corpus":      []any{seed},
		"mutation_rounds":  0,
		"exec_per_unit":    1,
	}, "property")
	if err := svc.RegisterCampaign(ctx, Campaign{
		ID: id, CampaignType: "property", Title: "inv", Status: "running",
		BudgetRuns: 2, BudgetSeconds: 60, Config: cfg,
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureWorkItems(ctx, id, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	itemID := firstWorkItemID(t, db, id)
	inN, actual := actualInputForWorkItem(t, ctx, svc, id, itemID, cfg)
	leaseWorkItemForTest(t, ctx, db, id, itemID, "worker-inv")
	if err := svc.Submit(ctx, SubmitRequest{
		WorkerID: "worker-inv", WorkID: fmt.Sprintf("%s:%d", id, itemID), CampaignID: id,
		ItemID: itemID, InputN: inN, ActualInput: actual, CheckResult: workerRet, DurationMS: 1,
	}); err != nil {
		t.Fatalf("%s submit: %v", id, err)
	}
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_findings WHERE campaign_id=?`, id).Scan(&findings)
	_ = db.QueryRowContext(ctx, `SELECT finding_type FROM fuzz_findings WHERE campaign_id=? LIMIT 1`, id).Scan(&ftype)
	return findings, ftype
}

func TestDigInvariantWorkerReportIgnored(t *testing.T) {
	db, svc := openInvDB(t)
	ctx := context.Background()

	n, _ := submitInvCampaign(t, ctx, db, svc, "inv-miss-lie", wasmRet1Hex, 1, 0)
	if n != 0 {
		t.Fatalf("worker break claim on a holding check must be ignored, findings=%d", n)
	}
	n, ft := submitInvCampaign(t, ctx, db, svc, "inv-hit-lie", wasmRet0Hex, 1, 1)
	if n < 1 || ft != fuzzengine.FindingInvariantBreak {
		t.Fatalf("coordinator must recheck and record invariant_break, findings=%d type=%q", n, ft)
	}

	pack, err := fuzzingcli.GuardPackFor("malformed_state")
	if err != nil {
		t.Fatal(err)
	}
	wasmHex, _, err := fuzzingcli.LoadPackWasmHex(fuzzingcli.DiscoverRepoRoot(), pack)
	if err != nil {
		t.Fatal(err)
	}
	n, _ = submitInvCampaign(t, ctx, db, svc, "inv-pack-miss", wasmHex, wellFormedState, 0)
	if n != 0 {
		t.Fatalf("well-formed pack input must ignore a worker break claim, findings=%d", n)
	}
	n, ft = submitInvCampaign(t, ctx, db, svc, "inv-pack-hit", wasmHex, 0, 1)
	if n < 1 || ft != fuzzengine.FindingInvariantBreak {
		t.Fatalf("malformed pack input must recheck to invariant_break, findings=%d type=%q", n, ft)
	}
}

func TestDigInvariantMalformedReturnAndTimeoutFailClose(t *testing.T) {
	db, svc := openInvDB(t)
	ctx := context.Background()

	n, ft := submitInvCampaign(t, ctx, db, svc, "inv-ret2", wasmRet2Hex, 1, 1)
	if n < 1 || ft != fuzzengine.FindingInvariantFailClose {
		t.Fatalf("return 2: findings=%d type=%q", n, ft)
	}
	n, ft = submitInvCampaign(t, ctx, db, svc, "inv-ret0-clean-lie", wasmRet0Hex, 1, 1)
	if n < 1 || ft != fuzzengine.FindingInvariantBreak {
		t.Fatalf("always-0 wasm with worker CLEAN lie: findings=%d type=%q", n, ft)
	}

	loopHex := "0061736d0100000001060160017e017f0302010007090105636865636b00000a14011200200050044041010f0b03400c000b41010b"
	raw, err := hex.DecodeString(loopHex)
	if err != nil {
		t.Fatal(err)
	}
	if err := sandbox.ValidateCheckWasm(ctx, raw); err != nil {
		t.Fatal(err)
	}
	n, ft = submitInvCampaign(t, ctx, db, svc, "inv-timeout", loopHex, 1, 1)
	if n < 1 || ft != fuzzengine.FindingInvariantFailClose {
		t.Fatalf("timeout: findings=%d type=%q", n, ft)
	}
}

func TestDigInvariantAlwaysFullReplay(t *testing.T) {
	cfg := map[string]any{"pool_distributed": true, "check_semantics": "invariant"}
	dec := decidePoolReplay(cfg, fuzzengine.SemanticsInvariant, SubmitRequest{CheckResult: 1}, 64)
	if !dec.Full {
		t.Fatalf("invariant CLEAN claim must still full-replay, got %+v", dec)
	}
}
