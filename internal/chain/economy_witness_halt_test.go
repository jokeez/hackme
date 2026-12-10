package chain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"hackme/internal/block"
	"hackme/internal/store"
)

func activateEconomyForTest(t *testing.T) {
	t.Helper()
	t.Setenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT", "1")
	t.Setenv("HACKME_TXSET_ACTIVATION_HEIGHT", "1")
	ResetEconomyInBlockActivationHeightForTest()
	ResetTxSetActivationHeightForTest()
	t.Cleanup(func() {
		ResetEconomyInBlockActivationHeightForTest()
		ResetTxSetActivationHeightForTest()
	})
}

func openChainDB(t *testing.T, name, genesisAddr string) (*Service, *sql.DB) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	svc := New(db)
	if _, _, err := svc.InitGenesis(context.Background(), genesisAddr); err != nil {
		t.Fatal(err)
	}
	return svc, db
}

func accountUnits(t *testing.T, db *sql.DB, addr string) uint64 {
	t.Helper()
	var u uint64
	if err := db.QueryRow(`SELECT balance_units FROM accounts WHERE address=?`, addr).Scan(&u); err != nil {
		t.Fatal(err)
	}
	return u
}

func setAccountUnits(t *testing.T, db *sql.DB, addr string, units uint64) {
	t.Helper()
	if _, err := db.Exec(
		`INSERT INTO accounts (address, balance_units, next_nonce, updated_at) VALUES (?, ?, 0, 1)
		 ON CONFLICT(address) DO UPDATE SET balance_units=excluded.balance_units`, addr, units); err != nil {
		t.Fatal(err)
	}
}

func primaryWalletUnits(t *testing.T, db *sql.DB) uint64 {
	t.Helper()
	var u uint64
	if err := db.QueryRow(`SELECT balance_units FROM wallet WHERE id=1`).Scan(&u); err != nil {
		t.Fatal(err)
	}
	return u
}

func applyBlockTxs(t *testing.T, svc *Service, db *sql.DB, txs []BlockTx) {
	t.Helper()
	ordered := orderBlockTxs(txs)
	encoded, err := encodeCommittedSet(ordered)
	if err != nil {
		t.Fatal(err)
	}
	root, err := committedSetRoot(ordered)
	if err != nil {
		t.Fatal(err)
	}
	b := &block.Block{Index: 5, Hash: "hash-econ", Timestamp: 1_700_000_000, TxSet: encoded, TxSetRoot: root}
	dbtx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.applyCommittedBlockTxs(context.Background(), dbtx, b); err != nil {
		_ = dbtx.Rollback()
		t.Fatal(err)
	}
	if err := dbtx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestFuzzEscrowOpenDebitsBodyAddressWhenWitnessWalletDiffers(t *testing.T) {
	activateEconomyForTest(t)
	ctx := context.Background()
	const hubAddr = "HMC-1111111111111111"
	const witAddr = "HMC-3333333333333333"
	hub, hubDB := openChainDB(t, "hub.db", hubAddr)
	wit, witDB := openChainDB(t, "wit.db", witAddr)
	preFundEscrow(t, ctx, hubDB, hubAddr, 50)
	before := accountUnits(t, hubDB, hubAddr)
	witWalletBefore := primaryWalletUnits(t, witDB)
	setAccountUnits(t, witDB, hubAddr, before)

	if _, err := hub.OpenFuzzEscrow(ctx, "wit-wallet", 10.0, 100); err != nil {
		t.Fatal(err)
	}
	hubAfter := accountUnits(t, hubDB, hubAddr)
	if hubAfter >= before {
		t.Fatal("hub did not debit the opener")
	}
	var bodyJSON string
	if err := hubDB.QueryRow(`SELECT body_json FROM economy_pool WHERE kind=? AND status='pending'`, BlockTxFuzzEscrowOpen).Scan(&bodyJSON); err != nil {
		t.Fatal(err)
	}
	bt := BlockTx{Kind: BlockTxFuzzEscrowOpen, Body: json.RawMessage(bodyJSON)}
	applyBlockTxs(t, wit, witDB, []BlockTx{bt})
	if got := accountUnits(t, witDB, hubAddr); got != hubAfter {
		t.Fatalf("witness account %d, hub %d", got, hubAfter)
	}
	if got := primaryWalletUnits(t, witDB); got != witWalletBefore {
		t.Fatalf("witness wallet moved %d -> %d", witWalletBefore, got)
	}
	// Hub replay of its own open must not debit again.
	applyBlockTxs(t, hub, hubDB, []BlockTx{bt})
	if got := accountUnits(t, hubDB, hubAddr); got != hubAfter {
		t.Fatalf("hub replay debited again %d -> %d", hubAfter, got)
	}
}

func TestOpenAndSettleSameBlockPaysWitnessWithoutPrebook(t *testing.T) {
	activateEconomyForTest(t)
	ctx := context.Background()
	const hubAddr = "HMC-1111111111111111"
	const witAddr = "HMC-3333333333333333"
	const miner = "HMC-2222222222222222"
	hub, hubDB := openChainDB(t, "hub.db", hubAddr)
	wit, witDB := openChainDB(t, "wit.db", witAddr)
	preFundEscrow(t, ctx, hubDB, hubAddr, 50)
	before := accountUnits(t, hubDB, hubAddr)
	setAccountUnits(t, witDB, hubAddr, before)

	if _, err := hub.OpenFuzzEscrow(ctx, "same-block", 10.0, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.QueueFuzzSettleForBlock(ctx, "evt-same", "run", "same-block", miner, ""); err != nil {
		t.Fatal(err)
	}
	rows, err := hubDB.Query(`SELECT kind, body_json FROM economy_pool WHERE status='pending'`)
	if err != nil {
		t.Fatal(err)
	}
	var txs []BlockTx
	for rows.Next() {
		var kind, body string
		if err := rows.Scan(&kind, &body); err != nil {
			t.Fatal(err)
		}
		txs = append(txs, BlockTx{Kind: kind, Body: json.RawMessage(body)})
	}
	rows.Close()
	if len(txs) != 2 {
		t.Fatalf("pending txs = %d, want open+settle", len(txs))
	}
	hubPayer := accountUnits(t, hubDB, hubAddr)
	applyBlockTxs(t, wit, witDB, txs)
	if _, err := wit.GetFuzzEscrow(ctx, "same-block"); err != nil {
		t.Fatalf("witness did not book the open: %v", err)
	}
	witMiner := accountUnits(t, witDB, miner)
	if witMiner == 0 {
		t.Fatal("witness did not pay the settle after the same-block open")
	}
	if got := accountUnits(t, witDB, hubAddr); got != hubPayer {
		t.Fatalf("witness payer %d, hub after open %d", got, hubPayer)
	}
	applyBlockTxs(t, hub, hubDB, txs)
	if got := accountUnits(t, hubDB, hubAddr); got != hubPayer {
		t.Fatalf("hub replay of the open double-debited %d -> %d", hubPayer, got)
	}
	if got := accountUnits(t, hubDB, miner); got != witMiner {
		t.Fatalf("miner credit hub %d witness %d", got, witMiner)
	}
	applyBlockTxs(t, hub, hubDB, txs)
	if got := accountUnits(t, hubDB, miner); got != witMiner {
		t.Fatalf("second hub apply paid again %d -> %d", witMiner, got)
	}
}

func TestCancelRefundWaitsForBlockAndIsIdempotent(t *testing.T) {
	activateEconomyForTest(t)
	ctx := context.Background()
	const hubAddr = "HMC-1111111111111111"
	const witAddr = "HMC-3333333333333333"
	hub, hubDB := openChainDB(t, "hub.db", hubAddr)
	wit, witDB := openChainDB(t, "wit.db", witAddr)
	preFundEscrow(t, ctx, hubDB, hubAddr, 50)
	before := accountUnits(t, hubDB, hubAddr)
	setAccountUnits(t, witDB, hubAddr, before)
	if _, err := hub.OpenFuzzEscrow(ctx, "cancel-block", 10.0, 100); err != nil {
		t.Fatal(err)
	}
	var openJSON string
	if err := hubDB.QueryRow(`SELECT body_json FROM economy_pool WHERE kind=?`, BlockTxFuzzEscrowOpen).Scan(&openJSON); err != nil {
		t.Fatal(err)
	}
	applyBlockTxs(t, wit, witDB, []BlockTx{{Kind: BlockTxFuzzEscrowOpen, Body: json.RawMessage(openJSON)}})
	hubOpened := accountUnits(t, hubDB, hubAddr)
	witOpened := accountUnits(t, witDB, hubAddr)
	if hubOpened != witOpened {
		t.Fatalf("after open hub %d witness %d", hubOpened, witOpened)
	}
	if _, err := hub.CancelFuzzEscrow(ctx, "cancel-block"); err != nil {
		t.Fatal(err)
	}
	if got := accountUnits(t, hubDB, hubAddr); got != hubOpened {
		t.Fatalf("hub cancel moved balance %d -> %d", hubOpened, got)
	}
	if got := accountUnits(t, witDB, hubAddr); got != witOpened {
		t.Fatalf("witness balance changed before apply %d -> %d", witOpened, got)
	}
	var closeJSON string
	if err := hubDB.QueryRow(`SELECT body_json FROM economy_pool WHERE kind=? AND status='pending'`, BlockTxFuzzEscrowClose).Scan(&closeJSON); err != nil {
		t.Fatal(err)
	}
	closeTx := BlockTx{Kind: BlockTxFuzzEscrowClose, Body: json.RawMessage(closeJSON)}
	applyBlockTxs(t, hub, hubDB, []BlockTx{closeTx})
	applyBlockTxs(t, wit, witDB, []BlockTx{closeTx})
	hubRefunded := accountUnits(t, hubDB, hubAddr)
	witRefunded := accountUnits(t, witDB, hubAddr)
	if hubRefunded != witRefunded {
		t.Fatalf("after close hub %d witness %d", hubRefunded, witRefunded)
	}
	if hubRefunded <= hubOpened {
		t.Fatalf("close did not refund: opened %d after %d", hubOpened, hubRefunded)
	}
	applyBlockTxs(t, hub, hubDB, []BlockTx{closeTx})
	applyBlockTxs(t, wit, witDB, []BlockTx{closeTx})
	if got := accountUnits(t, hubDB, hubAddr); got != hubRefunded {
		t.Fatalf("second hub close paid again %d -> %d", hubRefunded, got)
	}
	if got := accountUnits(t, witDB, hubAddr); got != witRefunded {
		t.Fatalf("second witness close paid again %d -> %d", witRefunded, got)
	}
}

func TestFuzzSettleUsesStoredPayUnitsNotLocalFloor(t *testing.T) {
	activateEconomyForTest(t)
	ctx := context.Background()
	const payer = "HMC-1111111111111111"
	const miner = "HMC-2222222222222222"
	hub, hubDB := openChainDB(t, "hub.db", payer)
	wit, witDB := openChainDB(t, "wit.db", payer)
	preFundEscrow(t, ctx, hubDB, payer, 50)
	preFundEscrow(t, ctx, witDB, payer, 50)
	if _, err := hub.OpenFuzzEscrow(ctx, "floor-camp", 10.0, 100); err != nil {
		t.Fatal(err)
	}
	var openJSON string
	if err := hubDB.QueryRow(`SELECT body_json FROM economy_pool WHERE kind=?`, BlockTxFuzzEscrowOpen).Scan(&openJSON); err != nil {
		t.Fatal(err)
	}
	applyBlockTxs(t, wit, witDB, []BlockTx{{Kind: BlockTxFuzzEscrowOpen, Body: json.RawMessage(openJSON)}})

	t.Setenv("HACKME_HUNT_ENGINE_FLOOR_PAY_BPS", "1000")
	if _, err := hub.QueueFuzzSettleForBlock(ctx, "evt-floor", "run_floor", "floor-camp", miner, ""); err != nil {
		t.Fatal(err)
	}
	var settleJSON string
	if err := hubDB.QueryRow(`SELECT body_json FROM economy_pool WHERE kind=? AND status='pending'`, BlockTxFuzzSettle).Scan(&settleJSON); err != nil {
		t.Fatal(err)
	}
	var body FuzzSettleBody
	if err := json.Unmarshal([]byte(settleJSON), &body); err != nil {
		t.Fatal(err)
	}
	if body.PayUnits == nil || *body.PayUnits == 0 || body.FloorBPS == nil || *body.FloorBPS != 1000 {
		t.Fatalf("queued body missing stored floor pay: %+v", body)
	}
	t.Setenv("HACKME_HUNT_ENGINE_FLOOR_PAY_BPS", "5000")
	settleTx := BlockTx{Kind: BlockTxFuzzSettle, Body: json.RawMessage(settleJSON)}
	applyBlockTxs(t, hub, hubDB, []BlockTx{settleTx})
	applyBlockTxs(t, wit, witDB, []BlockTx{settleTx})
	hubMiner := accountUnits(t, hubDB, miner)
	witMiner := accountUnits(t, witDB, miner)
	if hubMiner != *body.PayUnits || witMiner != *body.PayUnits {
		t.Fatalf("stored pay %d, hub %d witness %d (local floor is 5000 bps)", *body.PayUnits, hubMiner, witMiner)
	}
}

func TestRollbackDeletesPendingOpenAndSkipsIncluded(t *testing.T) {
	activateEconomyForTest(t)
	ctx := context.Background()
	const payer = "HMC-1111111111111111"
	svc, db := openChainDB(t, "rb.db", payer)
	preFundEscrow(t, ctx, db, payer, 50)
	before := accountUnits(t, db, payer)
	if _, err := svc.OpenFuzzEscrow(ctx, "rb-pending", 10.0, 100); err != nil {
		t.Fatal(err)
	}
	if err := svc.RollbackUnstartedFuzzEscrow(ctx, "rb-pending"); err != nil {
		t.Fatal(err)
	}
	if got := accountUnits(t, db, payer); got != before {
		t.Fatalf("rollback balance %d, want %d", got, before)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM economy_pool WHERE kind=?`, BlockTxFuzzEscrowOpen).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("pending open rows left = %d", n)
	}
	if _, err := svc.GetFuzzEscrow(ctx, "rb-pending"); !errors.Is(err, ErrFuzzEscrowNotFound) {
		t.Fatalf("escrow still present: %v", err)
	}

	if _, err := svc.OpenFuzzEscrow(ctx, "rb-included", 10.0, 100); err != nil {
		t.Fatal(err)
	}
	var bodyJSON string
	if err := db.QueryRow(`SELECT body_json FROM economy_pool WHERE kind=? AND status='pending'`, BlockTxFuzzEscrowOpen).Scan(&bodyJSON); err != nil {
		t.Fatal(err)
	}
	applyBlockTxs(t, svc, db, []BlockTx{{Kind: BlockTxFuzzEscrowOpen, Body: json.RawMessage(bodyJSON)}})
	locked := accountUnits(t, db, payer)
	err := svc.RollbackUnstartedFuzzEscrow(ctx, "rb-included")
	if !errors.Is(err, ErrFuzzEscrowOpenIncluded) {
		t.Fatalf("included rollback err = %v", err)
	}
	if got := accountUnits(t, db, payer); got != locked {
		t.Fatalf("included rollback moved balance %d -> %d", locked, got)
	}
}

func TestOrderCreateDebitsBodyPayerAboveHeight(t *testing.T) {
	activateEconomyForTest(t)
	ctx := context.Background()
	svc, walletAddr := setupOrderService(t, 100_000_000_000)
	body, err := svc.priceOrderCreateV1(ctx, []byte(`{"id":"ord-payer","reward_hmc":5,"target_solves":2,"difficulty_score":1,"ttl_sec":7200}`))
	if err != nil {
		t.Fatal(err)
	}
	body.PayerAddress = ""
	dbtx, err := svc.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	applied, rej, err := svc.applyOrderCreateV1(ctx, dbtx, 5, 1_700_000_000, body)
	_ = dbtx.Rollback()
	if err != nil || applied || rej != "missing_payer" {
		t.Fatalf("empty payer: applied=%v rej=%q err=%v", applied, rej, err)
	}

	const other = "HMC-4444444444444444"
	walletBefore := accountUnits(t, svc.db, walletAddr)
	walletRowBefore := primaryWalletUnits(t, svc.db)
	setAccountUnits(t, svc.db, other, body.TotalDebitUnits+1_000_000)
	body.PayerAddress = other
	dbtx, err = svc.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	applied, rej, err = svc.applyOrderCreateV1(ctx, dbtx, 5, 1_700_000_000, body)
	if err != nil || !applied || rej != "" {
		_ = dbtx.Rollback()
		t.Fatalf("apply other payer: applied=%v rej=%q err=%v", applied, rej, err)
	}
	if err := dbtx.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := accountUnits(t, svc.db, other); got != 1_000_000 {
		t.Fatalf("other account = %d, want the debit leftover", got)
	}
	if got := accountUnits(t, svc.db, walletAddr); got != walletBefore {
		t.Fatalf("local wallet account moved %d -> %d", walletBefore, got)
	}
	if got := primaryWalletUnits(t, svc.db); got != walletRowBefore {
		t.Fatalf("wallet id=1 moved %d -> %d", walletRowBefore, got)
	}
}
