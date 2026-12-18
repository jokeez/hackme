package chain

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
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

// TestInBlockOrderExpiryRefundsEscrowAboveHeight proves the in-block expiry/refund path is live
// ABOVE the economy activation height: an order booked in-block that goes overdue by the committed
// block timestamp has its unused escrow refunded to the canonical wallet/account and its escrow
// meta drawn down during block apply (expireOpenOrderTasksTx, the function AppendPoHBlock and
// ImportPoHBlock both call) — i.e. escrow is NOT stranded above the height. Only the out-of-band
// ExpireOpenOrderTasks wrapper is suppressed above the height (see TestBootstrapAndExpireAreNoopAboveHeight).
func TestInBlockOrderExpiryRefundsEscrowAboveHeight(t *testing.T) {
	ResetEconomyInBlockActivationHeightForTest()
	ctx := context.Background()
	svc, walletAddr := setupOrderService(t, 100_000_000_000)

	t.Setenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT", "1")
	ResetEconomyInBlockActivationHeightForTest()
	defer ResetEconomyInBlockActivationHeightForTest()

	// Book an order in-block (no solves, so the whole prepaid escrow is refundable on expiry).
	body, err := svc.priceOrderCreateV1(ctx, []byte(`{"id":"ord-exp","reward_hmc":5,"target_solves":2,"difficulty_score":1,"ttl_sec":7200}`))
	if err != nil {
		t.Fatal(err)
	}
	bodyJSON, _ := json.Marshal(body)

	const blockTime = int64(1_700_000_000)
	dbtx, _ := svc.db.BeginTx(ctx, nil)
	applied, rej, err := svc.applyEconomyBlockTx(ctx, dbtx, 5, blockTime, BlockTx{Kind: BlockTxOrderCreate, Body: json.RawMessage(bodyJSON)})
	if err != nil || !applied || rej != "" {
		_ = dbtx.Rollback()
		t.Fatalf("book order: applied=%v rej=%q err=%v", applied, rej, err)
	}
	if err := dbtx.Commit(); err != nil {
		t.Fatal(err)
	}

	acctAfterBook := acctUnits(t, svc, ctx, walletAddr)
	escrowAfterBook, _ := svc.metaUint(ctx, svc.db, metaOrderEscrowUnits, 0)
	if escrowAfterBook == 0 {
		t.Fatalf("escrow not booked above height: %d", escrowAfterBook)
	}

	// Apply expiry at a block timestamp past the order's TTL — the in-block path both commit
	// routines invoke. Escrow must be refunded; no out-of-band call involved.
	extx, _ := svc.db.BeginTx(ctx, nil)
	n, err := svc.expireOpenOrderTasksTx(ctx, extx, blockTime+7200+1)
	if err != nil {
		_ = extx.Rollback()
		t.Fatalf("in-block expire: %v", err)
	}
	if n != 1 {
		_ = extx.Rollback()
		t.Fatalf("expired %d orders, want 1", n)
	}
	if err := svc.checkEconomicInvariants(ctx, extx); err != nil {
		_ = extx.Rollback()
		t.Fatalf("invariants after refund: %v", err)
	}
	if err := extx.Commit(); err != nil {
		t.Fatal(err)
	}

	acctAfterExpiry := acctUnits(t, svc, ctx, walletAddr)
	escrowAfterExpiry, _ := svc.metaUint(ctx, svc.db, metaOrderEscrowUnits, 0)
	refund := escrowAfterBook - escrowAfterExpiry
	if refund == 0 {
		t.Fatalf("escrow not refunded above height (escrow %d -> %d)", escrowAfterBook, escrowAfterExpiry)
	}
	if got := acctAfterExpiry - acctAfterBook; got != refund {
		t.Fatalf("account credited %d, want escrow refund %d", got, refund)
	}
	var status, reason string
	if err := svc.db.QueryRowContext(ctx, `SELECT status, cancel_reason FROM tasks WHERE id='ord-exp'`).Scan(&status, &reason); err != nil {
		t.Fatalf("task row: %v", err)
	}
	if status != TaskStatusCancelled || reason != "timeout" {
		t.Fatalf("expired task status=%q reason=%q, want cancelled/timeout", status, reason)
	}
}

// TestInBlockOrderExpiryRefundsBodyPayer refunds the account the committed body
// debited. wallet id=1 is local to each node and is not that account when the
// payer is someone else.
func TestInBlockOrderExpiryRefundsBodyPayer(t *testing.T) {
	ResetEconomyInBlockActivationHeightForTest()
	ctx := context.Background()
	svc, walletAddr := setupOrderService(t, 100_000_000_000)
	t.Setenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT", "1")
	ResetEconomyInBlockActivationHeightForTest()
	defer ResetEconomyInBlockActivationHeightForTest()

	body, err := svc.priceOrderCreateV1(ctx, []byte(`{"id":"ord-exp-payer","reward_hmc":5,"target_solves":2,"difficulty_score":1,"ttl_sec":7200}`))
	if err != nil {
		t.Fatal(err)
	}
	const other = "HMC-4444444444444444"
	setAccountUnits(t, svc.db, other, body.TotalDebitUnits)
	body.PayerAddress = other
	const blockTime = int64(1_700_000_000)
	dbtx, err := svc.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	applied, rej, err := svc.applyOrderCreateV1(ctx, dbtx, 5, blockTime, body)
	if err != nil || !applied || rej != "" {
		_ = dbtx.Rollback()
		t.Fatalf("book: applied=%v rej=%q err=%v", applied, rej, err)
	}
	if err := dbtx.Commit(); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := svc.db.QueryRowContext(ctx, `SELECT payer_address FROM tasks WHERE id='ord-exp-payer'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != other {
		t.Fatalf("stored payer %q, want %s", stored, other)
	}
	walletBefore := primaryWalletUnits(t, svc.db)
	walletAcctBefore := accountUnits(t, svc.db, walletAddr)
	otherAfterBook := accountUnits(t, svc.db, other)

	extx, err := svc.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	n, err := svc.expireOpenOrderTasksTx(ctx, extx, blockTime+7200+1)
	if err != nil || n != 1 {
		_ = extx.Rollback()
		t.Fatalf("expire n=%d err=%v", n, err)
	}
	if err := extx.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := accountUnits(t, svc.db, other); got <= otherAfterBook {
		t.Fatalf("payer account %d did not receive the refund (was %d)", got, otherAfterBook)
	}
	if got := accountUnits(t, svc.db, walletAddr); got != walletAcctBefore {
		t.Fatalf("local wallet account moved %d -> %d", walletAcctBefore, got)
	}
	if got := primaryWalletUnits(t, svc.db); got != walletBefore {
		t.Fatalf("wallet id=1 moved %d -> %d", walletBefore, got)
	}
}

// TestOrderPayerRefNotCommittedButHubLocal proves #181: an in-block order's payer_ref is stripped
// from the committed body AND the committed manifest (so /api/chain never exposes it), yet the
// originating node keeps it hub-local (order_payer_ref) and books it into its own tasks row.
func TestOrderPayerRefNotCommittedButHubLocal(t *testing.T) {
	ResetEconomyInBlockActivationHeightForTest()
	ctx := context.Background()
	svc, _ := setupOrderService(t, 100_000_000_000)

	t.Setenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT", "1")
	ResetEconomyInBlockActivationHeightForTest()
	defer ResetEconomyInBlockActivationHeightForTest()

	const payer = "audit:acme-9f2a"
	manifest := []byte(`{"id":"ord-pr","kind":"synthetic_poh_v1","reward_hmc":5,"target_solves":2,"difficulty_score":1,"ttl_sec":7200,"payer_ref":"` + payer + `"}`)
	res, err := svc.InsertOrderTask(ctx, manifest) // above height -> enqueues
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	// API response still echoes the submitter's own label (hub-local).
	if res.PayerRef != payer {
		t.Fatalf("api payer_ref = %q, want %q", res.PayerRef, payer)
	}

	// The committed body (and the manifest inside it) must not carry the payer_ref value.
	var bodyJSON string
	if err := svc.db.QueryRowContext(ctx,
		`SELECT body_json FROM economy_pool WHERE kind=? AND status='pending'`, BlockTxOrderCreate).Scan(&bodyJSON); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(bodyJSON, payer) || strings.Contains(bodyJSON, "payer_ref") {
		t.Fatalf("committed body leaks payer_ref: %s", bodyJSON)
	}

	// The label is kept hub-local keyed by order id.
	var hubRef string
	if err := svc.db.QueryRowContext(ctx, `SELECT payer_ref FROM order_payer_ref WHERE order_id='ord-pr'`).Scan(&hubRef); err != nil {
		t.Fatalf("order_payer_ref: %v", err)
	}
	if hubRef != payer {
		t.Fatalf("hub-local payer_ref = %q, want %q", hubRef, payer)
	}

	// Booking the committed body on this (originating) node sources payer_ref from the hub-local row.
	var body OrderCreateBody
	if err := json.Unmarshal([]byte(bodyJSON), &body); err != nil {
		t.Fatal(err)
	}
	dbtx, _ := svc.db.BeginTx(ctx, nil)
	applied, rej, err := svc.applyOrderCreateV1(ctx, dbtx, 5, 1_700_000_000, body)
	if err != nil || !applied || rej != "" {
		_ = dbtx.Rollback()
		t.Fatalf("apply: applied=%v rej=%q err=%v", applied, rej, err)
	}
	if err := dbtx.Commit(); err != nil {
		t.Fatal(err)
	}
	var taskRef string
	if err := svc.db.QueryRowContext(ctx, `SELECT payer_ref FROM tasks WHERE id='ord-pr'`).Scan(&taskRef); err != nil {
		t.Fatalf("task row: %v", err)
	}
	if taskRef != payer {
		t.Fatalf("booked task payer_ref = %q, want %q (hub-local)", taskRef, payer)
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

	// Debit matches prepaid+fee, but prepaid is not reward × solves. Expiry would
	// later refund the reward product and either fail the block or strand the rest.
	body, err = svc.priceOrderCreateV1(ctx, []byte(`{"id":"ord-reward","reward_hmc":5,"target_solves":2,"difficulty_score":1,"ttl_sec":7200}`))
	if err != nil {
		t.Fatal(err)
	}
	body.RewardHMC += 50
	bodyJSON, _ = json.Marshal(body)
	dbtx, _ = svc.db.BeginTx(ctx, nil)
	applied, rej, err = svc.applyEconomyBlockTx(ctx, dbtx, 5, 1_700_000_000, BlockTx{Kind: BlockTxOrderCreate, Body: bodyJSON})
	_ = dbtx.Rollback()
	if err != nil || applied || rej != "amount_mismatch" {
		t.Fatalf("reward mismatch: applied=%v rej=%q err=%v", applied, rej, err)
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

func TestOrderCreateAdmitUsesAccountsWhenWalletStale(t *testing.T) {
	ResetEconomyInBlockActivationHeightForTest()
	ctx := context.Background()
	svc, walletAddr := setupOrderService(t, 100_000_000_000)
	if _, err := svc.db.ExecContext(ctx, `UPDATE wallet SET balance_units=0, balance_hmc=0 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if acctUnits(t, svc, ctx, walletAddr) < 10_000_000_000 {
		t.Fatal("accounts were not funded")
	}
	if _, err := svc.SubmitOrderCreateV1(ctx, []byte(`{"id":"ord-stale-wallet","reward_hmc":5,"target_solves":2,"difficulty_score":1,"ttl_sec":7200}`)); err != nil {
		t.Fatalf("stale wallet blocked a funded account: %v", err)
	}
	if _, err := svc.db.ExecContext(ctx, `UPDATE accounts SET balance_units=0 WHERE address=?`, walletAddr); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.db.ExecContext(ctx, `UPDATE wallet SET balance_units=?, balance_hmc=? WHERE id=1`, 100_000_000_000, 1000.0); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SubmitOrderCreateV1(ctx, []byte(`{"id":"ord-stale-accounts","reward_hmc":5,"target_solves":2,"difficulty_score":1,"ttl_sec":7200}`)); err == nil {
		t.Fatal("stale high wallet admitted an empty account")
	}
}

func TestOrderCreateApplyResyncsWalletFromAccounts(t *testing.T) {
	ResetEconomyInBlockActivationHeightForTest()
	ctx := context.Background()
	svc, walletAddr := setupOrderService(t, 100_000_000_000)
	manifest := []byte(`{"id":"ord-resync","reward_hmc":5,"target_solves":2,"difficulty_score":1,"ttl_sec":7200}`)
	hash, err := svc.SubmitOrderCreateV1(ctx, manifest)
	if err != nil {
		t.Fatal(err)
	}
	var bodyJSON string
	if err := svc.db.QueryRowContext(ctx, `SELECT body_json FROM economy_pool WHERE tx_hash=?`, hash).Scan(&bodyJSON); err != nil {
		t.Fatal(err)
	}
	var body OrderCreateBody
	if err := json.Unmarshal([]byte(bodyJSON), &body); err != nil {
		t.Fatal(err)
	}
	before := acctUnits(t, svc, ctx, walletAddr)
	if _, err := svc.db.ExecContext(ctx, `UPDATE wallet SET balance_units=?, balance_hmc=? WHERE id=1`, before+50_000_000_000, UnitsToHMC(before+50_000_000_000)); err != nil {
		t.Fatal(err)
	}
	dbtx, err := svc.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	applied, rej, err := svc.applyEconomyBlockTx(ctx, dbtx, 5, 1_700_000_000, BlockTx{Kind: BlockTxOrderCreate, Body: json.RawMessage(bodyJSON)})
	if err != nil || !applied || rej != "" {
		_ = dbtx.Rollback()
		t.Fatalf("apply after stale wallet: applied=%v rej=%q err=%v", applied, rej, err)
	}
	if err := dbtx.Commit(); err != nil {
		t.Fatal(err)
	}
	want := before - body.TotalDebitUnits
	if got := acctUnits(t, svc, ctx, walletAddr); got != want {
		t.Fatalf("account=%d want %d", got, want)
	}
	var wallet uint64
	if err := svc.db.QueryRowContext(ctx, `SELECT balance_units FROM wallet WHERE id=1`).Scan(&wallet); err != nil || wallet != want {
		t.Fatalf("wallet=%d want %d err=%v", wallet, want, err)
	}
}
