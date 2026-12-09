package chain

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"hackme/internal/store"
)

// setupOrderService opens a service with genesis and tops up the primary wallet + its account + the
// minted counter by delta units (keeping the dual ledger and minted==balances consistent) so order
// booking has funds and the economic invariant holds before and after.
func setupOrderService(t *testing.T, delta uint64) (*Service, string) {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "orders.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := New(db)
	if _, _, err := svc.InitGenesis(ctx, "HMC-genminer00000001"); err != nil {
		t.Fatal(err)
	}
	var walletAddr string
	if err := db.QueryRowContext(ctx, `SELECT address FROM wallet WHERE id=1`).Scan(&walletAddr); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE wallet SET balance_units=balance_units+?, balance_hmc=(balance_units+?)/? WHERE id=1`, delta, delta, float64(UnitsPerHMC)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE accounts SET balance_units=balance_units+? WHERE address=?`, delta, walletAddr); err != nil {
		t.Fatal(err)
	}
	minted, _, err := svc.econTotalsUnits(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.upsertMetaUint(ctx, db, metaTotalMintedUnits, minted+delta); err != nil {
		t.Fatal(err)
	}
	if err := svc.upsertMetaFloat(ctx, db, metaTotalMintedHMC, UnitsToHMC(minted+delta)); err != nil {
		t.Fatal(err)
	}
	if err := svc.checkEconomicInvariants(ctx, db); err != nil {
		t.Fatalf("invariants after funding: %v", err)
	}
	return svc, walletAddr
}

func acctUnits(t *testing.T, s *Service, ctx context.Context, addr string) uint64 {
	t.Helper()
	var u uint64
	_ = s.db.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address=?`, addr).Scan(&u)
	return u
}

func TestOrderCreateV1EnqueueAndApply(t *testing.T) {
	ResetEconomyInBlockActivationHeightForTest()
	ctx := context.Background()
	svc, walletAddr := setupOrderService(t, 100_000_000_000) // +1000 HMC

	manifest := []byte(`{"id":"ord-1","reward_hmc":5,"target_solves":2,"difficulty_score":1,"ttl_sec":7200}`)
	hash, err := svc.SubmitOrderCreateV1(ctx, manifest)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	var poolN int
	_ = svc.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM economy_pool WHERE status='pending'`).Scan(&poolN)
	if poolN != 1 {
		t.Fatalf("economy_pool pending = %d, want 1", poolN)
	}

	var bodyJSON string
	if err := svc.db.QueryRowContext(ctx, `SELECT body_json FROM economy_pool WHERE tx_hash=?`, hash).Scan(&bodyJSON); err != nil {
		t.Fatal(err)
	}
	var body OrderCreateBody
	if err := json.Unmarshal([]byte(bodyJSON), &body); err != nil {
		t.Fatal(err)
	}
	walletBefore := acctUnits(t, svc, ctx, walletAddr)
	devBefore := acctUnits(t, svc, ctx, DevFeeAddress)
	escrowBefore, _ := svc.metaUint(ctx, svc.db, metaOrderEscrowUnits, 0)

	const blockTime = int64(1_700_000_000)
	dbtx, _ := svc.db.BeginTx(ctx, nil)
	applied, rej, err := svc.applyEconomyBlockTx(ctx, dbtx, 5, blockTime, BlockTx{Kind: BlockTxOrderCreate, Body: json.RawMessage(bodyJSON)})
	if err != nil {
		_ = dbtx.Rollback()
		t.Fatalf("apply: %v", err)
	}
	if !applied || rej != "" {
		_ = dbtx.Rollback()
		t.Fatalf("apply: applied=%v rej=%q, want applied/empty", applied, rej)
	}
	if err := svc.checkEconomicInvariants(ctx, dbtx); err != nil {
		_ = dbtx.Rollback()
		t.Fatalf("invariants after booking: %v", err)
	}
	if err := dbtx.Commit(); err != nil {
		t.Fatal(err)
	}

	if got := acctUnits(t, svc, ctx, walletAddr); got != walletBefore-body.TotalDebitUnits {
		t.Fatalf("payer account = %d, want %d", got, walletBefore-body.TotalDebitUnits)
	}
	// Pre-v2 (low tip): fee goes to DevFee as the v1 platform fee.
	if got := acctUnits(t, svc, ctx, DevFeeAddress); got != devBefore+body.OrderFeeUnits {
		t.Fatalf("devfee account = %d, want %d", got, devBefore+body.OrderFeeUnits)
	}
	escrowAfter, _ := svc.metaUint(ctx, svc.db, metaOrderEscrowUnits, 0)
	if escrowAfter != escrowBefore+body.PrepaidUnits {
		t.Fatalf("escrow meta = %d, want %d", escrowAfter, escrowBefore+body.PrepaidUnits)
	}
	var status string
	var createdAt, expiresAt int64
	if err := svc.db.QueryRowContext(ctx, `SELECT status, created_at, expires_at FROM tasks WHERE id='ord-1'`).Scan(&status, &createdAt, &expiresAt); err != nil {
		t.Fatalf("task row: %v", err)
	}
	if status != TaskStatusOpen || createdAt != blockTime || expiresAt != blockTime+7200 {
		t.Fatalf("task row: status=%q created=%d expires=%d (blockTime=%d)", status, createdAt, expiresAt, blockTime)
	}
}

func TestOrderCreateV1RejectsUnderfundedAtApply(t *testing.T) {
	ResetEconomyInBlockActivationHeightForTest()
	ctx := context.Background()
	svc, walletAddr := setupOrderService(t, 100_000_000_000)

	// Price a valid order, then drain the wallet below its total so apply cannot book it.
	body, err := svc.priceOrderCreateV1(ctx, []byte(`{"id":"ord-2","reward_hmc":5,"target_solves":2,"difficulty_score":1,"ttl_sec":7200}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.db.ExecContext(ctx, `UPDATE wallet SET balance_units=?, balance_hmc=?/? WHERE id=1`, uint64(1), float64(1), float64(UnitsPerHMC)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.db.ExecContext(ctx, `UPDATE accounts SET balance_units=1 WHERE address=?`, walletAddr); err != nil {
		t.Fatal(err)
	}
	bodyJSON, _ := json.Marshal(body)

	dbtx, _ := svc.db.BeginTx(ctx, nil)
	applied, rej, err := svc.applyEconomyBlockTx(ctx, dbtx, 5, 1_700_000_000, BlockTx{Kind: BlockTxOrderCreate, Body: bodyJSON})
	_ = dbtx.Rollback()
	if err != nil {
		t.Fatalf("apply err: %v", err)
	}
	if applied || rej != "insufficient_balance" {
		t.Fatalf("underfunded: applied=%v rej=%q, want false/insufficient_balance", applied, rej)
	}
	var taskN int
	_ = svc.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE id='ord-2'`).Scan(&taskN)
	if taskN != 0 {
		t.Fatal("rejected order must not insert a task row")
	}
}

// TestApplyOrderCreateV1RejectsBadAmounts proves the amount-contract validation: a committed body
// whose TotalDebitUnits does not equal PrepaidUnits+OrderFeeUnits is soft-rejected (not applied,
// no hard error, no task booked) so a tampered body cannot book unfunded escrow and cannot stall
// the block.
func TestApplyOrderCreateV1RejectsBadAmounts(t *testing.T) {
	ResetEconomyInBlockActivationHeightForTest()
	ctx := context.Background()
	svc, _ := setupOrderService(t, 100_000_000_000)

	body, err := svc.priceOrderCreateV1(ctx, []byte(`{"id":"ord-bad","reward_hmc":5,"target_solves":2,"difficulty_score":1,"ttl_sec":7200}`))
	if err != nil {
		t.Fatal(err)
	}
	// Inflate escrow without raising the debit: Prepaid+Fee no longer equals TotalDebit.
	body.PrepaidUnits += HMCToUnits(100)
	bodyJSON, _ := json.Marshal(body)

	dbtx, _ := svc.db.BeginTx(ctx, nil)
	applied, rej, err := svc.applyEconomyBlockTx(ctx, dbtx, 5, 1_700_000_000, BlockTx{Kind: BlockTxOrderCreate, Body: bodyJSON})
	_ = dbtx.Rollback()
	if err != nil {
		t.Fatalf("apply err (must be soft reject, not hard error): %v", err)
	}
	if applied || rej != "amount_mismatch" {
		t.Fatalf("bad amounts: applied=%v rej=%q, want false/amount_mismatch", applied, rej)
	}
	var taskN int
	_ = svc.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE id='ord-bad'`).Scan(&taskN)
	if taskN != 0 {
		t.Fatal("amount-mismatch order must not insert a task row")
	}
}

// TestApplyOrderCreateV1SoftRejectsUnfundedSUPFee proves an underfunded SUP-fee order is a SOFT
// reject (applied=false, nil error) rather than a hard error that would roll back and fail the whole
// block. The HMC legs are fine; only the SUP fee is unaffordable.
func TestApplyOrderCreateV1SoftRejectsUnfundedSUPFee(t *testing.T) {
	ResetEconomyInBlockActivationHeightForTest()
	ctx := context.Background()
	svc, _ := setupOrderService(t, 100_000_000_000) // wallet funded in HMC, 0 SUP

	prepaid := HMCToUnits(10)
	body := OrderCreateBody{
		ID:              "ord-sup",
		Artifact:        "art",
		Kind:            string(TaskKindSyntheticPoH),
		ManifestJSON:    `{"id":"ord-sup"}`,
		TargetSolves:    1,
		RewardHMC:       10,
		PrepaidHMC:      10,
		PrepaidUnits:    prepaid,
		OrderFeeUnits:   0, // SUP fee contributes no HMC leg (HMCUnits()==0)
		TotalDebitUnits: prepaid,
		FeeAsset:        FeeAssetSUP,
		FeeV2:           &OrderFeeV2{Asset: FeeAssetSUP, SUPUnits: 1_000_000, BurnUnits: 0, PlatformUnits: 0},
		TTLSeconds:      7200,
	}
	bodyJSON, _ := json.Marshal(body)

	dbtx, _ := svc.db.BeginTx(ctx, nil)
	applied, rej, err := svc.applyEconomyBlockTx(ctx, dbtx, 5, 1_700_000_000, BlockTx{Kind: BlockTxOrderCreate, Body: bodyJSON})
	_ = dbtx.Rollback()
	if err != nil {
		t.Fatalf("unfunded SUP fee must be a soft reject, got hard error: %v", err)
	}
	if applied || rej != "insufficient_sup_fee" {
		t.Fatalf("unfunded SUP fee: applied=%v rej=%q, want false/insufficient_sup_fee", applied, rej)
	}
}
