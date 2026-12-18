package chain

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"hackme/api/escrowv2"
	"hackme/internal/block"
	"hackme/internal/store"
)

func activateEscrowOpenV2ForTest(t *testing.T) {
	t.Helper()
	activateEconomyForTest(t)
	t.Setenv("HACKME_ESCROW_OPEN_V2_ACTIVATION_HEIGHT", "1")
	ResetEscrowOpenV2ActivationHeightForTest()
	t.Cleanup(ResetEscrowOpenV2ActivationHeightForTest)
}

func TestEscrowOpenV2DefaultAppendKeepsUnknownKind(t *testing.T) {
	t.Setenv("HACKME_ESCROW_OPEN_V2_ACTIVATION_HEIGHT", "")
	ResetEscrowOpenV2ActivationHeightForTest()
	defer ResetEscrowOpenV2ActivationHeightForTest()
	activateEconomyForTest(t)

	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "v2-default-off.db", owner)
	setAccountUnits(t, db, owner, 20*UnitsPerHMC)
	ctx := context.Background()
	b := admitDeliveryTestBody(t, svc, owner, "default-off-op", "default-off-camp")
	if _, err := svc.queueEscrowPendingV2(ctx, owner, b.OperationID); err != nil {
		t.Fatal(err)
	}
	before := accountUnits(t, db, owner)
	blk := appendTestPoH(t, svc)
	if committedSetHasKind(t, blk, escrowv2.Kind) {
		t.Fatal("inactive producer included v2")
	}
	reward := HMCToUnits(BaseRewardForBlockIndex(1))
	if accountUnits(t, db, owner) != before+reward {
		t.Fatal("inactive producer changed owner balance beyond the block reward")
	}
	var escrowRows int
	if err := db.QueryRow(`SELECT COUNT(*) FROM fuzz_campaign_escrow WHERE campaign_id=?`, b.Open.CampaignID).Scan(&escrowRows); err != nil || escrowRows != 0 {
		t.Fatalf("inactive producer booked escrow %d %v", escrowRows, err)
	}
	var receipts int
	if err := db.QueryRow(`SELECT COUNT(*) FROM fuzz_escrow_open_receipts`).Scan(&receipts); err != nil || receipts != 0 {
		t.Fatalf("receipts=%d %v", receipts, err)
	}
	state, _, ok := deliveryRow(t, db, b.OperationID)
	if !ok || state != "queued" {
		t.Fatalf("queued op changed while inactive: %s ok=%v", state, ok)
	}

	raw, err := b.CanonicalJSON()
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	applied, code, err := svc.applyEconomyBlockTx(ctx, tx, 1, 1_700_000_000, BlockTx{Kind: escrowv2.Kind, Body: raw})
	if applied || code != "unknown_kind" || err == nil {
		t.Fatalf("inactive dispatcher registered v2: %v %s %v", applied, code, err)
	}
}

func TestEscrowOpenV2HubAppendWitnessImport(t *testing.T) {
	activateEscrowOpenV2ForTest(t)
	const owner = "HMC-1111111111111111"
	hub, hubDB, witness, witnessDB := openEscrowV2HubWitness(t, owner)
	setAccountUnits(t, hubDB, owner, 20*UnitsPerHMC)
	setAccountUnits(t, witnessDB, owner, 20*UnitsPerHMC)
	ctx := context.Background()

	body := admitDeliveryTestBody(t, hub, owner, "hub-op", "hub-camp")
	if _, err := hub.queueEscrowPendingV2(ctx, owner, body.OperationID); err != nil {
		t.Fatal(err)
	}
	blk := appendTestPoH(t, hub)
	if !committedSetHasKind(t, blk, escrowv2.Kind) {
		t.Fatal("activated producer omitted queued v2")
	}
	if err := witness.ImportPoHBlock(ctx, blk); err != nil {
		t.Fatalf("witness import: %v", err)
	}
	assertEscrowV2CanonEqual(t, hub, witness)
	if accountUnits(t, hubDB, owner) != accountUnits(t, witnessDB, owner) {
		t.Fatal("hub/witness owner balances diverged")
	}
	st, err := hub.EscrowPendingStatusV2(ctx, owner, body.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if st.State != "dispatch_pending" {
		t.Fatalf("hub status after include = %s", st.State)
	}
	var campStatus string
	if err := hubDB.QueryRow(`SELECT status FROM fuzz_campaigns WHERE id=?`, body.Open.CampaignID).Scan(&campStatus); err != nil {
		t.Fatal(err)
	}
	if campStatus != escrowCampaignAwaitingLaunch {
		t.Fatalf("campaign status %s, want awaiting_launch", campStatus)
	}
	var witnessReceipts int
	if err := witnessDB.QueryRow(`SELECT COUNT(*) FROM fuzz_escrow_open_receipts WHERE operation_id=? AND outcome='accepted'`, body.OperationID).Scan(&witnessReceipts); err != nil || witnessReceipts != 1 {
		t.Fatalf("witness receipt %d %v", witnessReceipts, err)
	}
	var witnessPending int
	if err := witnessDB.QueryRow(`SELECT COUNT(*) FROM local_fuzz_escrow_pending_owners`).Scan(&witnessPending); err != nil || witnessPending != 0 {
		t.Fatalf("witness must not invent local pending rows: %d %v", witnessPending, err)
	}
}

func TestEscrowOpenV2AppendRejectsThenReleases(t *testing.T) {
	activateEscrowOpenV2ForTest(t)
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "v2-reject.db", owner)
	setAccountUnits(t, db, owner, 20*UnitsPerHMC)
	ctx := context.Background()
	body := admitDeliveryTestBody(t, svc, owner, "reject-op", "reject-camp")
	if _, err := svc.queueEscrowPendingV2(ctx, owner, body.OperationID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO fuzz_campaigns(id,campaign_type,status,title,created_at) VALUES(?,?,?,?,1)`, body.Open.CampaignID, "fuzz", "pending_escrow", "reject"); err != nil {
		t.Fatal(err)
	}
	setAccountUnits(t, db, owner, 0)
	blk := appendTestPoH(t, svc)
	if !committedSetHasKind(t, blk, escrowv2.Kind) {
		t.Fatal("activated producer omitted queued v2")
	}
	var outcome string
	if err := db.QueryRow(`SELECT outcome FROM fuzz_escrow_open_receipts WHERE operation_id=?`, body.OperationID).Scan(&outcome); err != nil || outcome != "insufficient_balance" {
		t.Fatalf("reject receipt %q %v", outcome, err)
	}
	st, err := svc.EscrowPendingStatusV2(ctx, owner, body.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if st.State != "rejected" {
		t.Fatalf("reject status %s", st.State)
	}
	var reservations, escrowRows int
	if err := db.QueryRow(`SELECT COUNT(*) FROM local_fuzz_escrow_reservations WHERE campaign_id=?`, body.Open.CampaignID).Scan(&reservations); err != nil || reservations != 0 {
		t.Fatalf("reject left reservations %d %v", reservations, err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM fuzz_campaign_escrow WHERE campaign_id=?`, body.Open.CampaignID).Scan(&escrowRows); err != nil || escrowRows != 0 {
		t.Fatalf("reject booked escrow %d %v", escrowRows, err)
	}
	var campStatus string
	if err := db.QueryRow(`SELECT status FROM fuzz_campaigns WHERE id=?`, body.Open.CampaignID).Scan(&campStatus); err != nil || campStatus != "cancelled" {
		t.Fatalf("reject campaign status %q %v", campStatus, err)
	}
}

func TestEscrowOpenV2RecoverAfterReopen(t *testing.T) {
	activateEscrowOpenV2ForTest(t)
	const owner = "HMC-1111111111111111"
	dir := t.TempDir()
	path := filepath.Join(dir, "v2-reopen.db")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	svc := New(db)
	if _, _, err := svc.InitGenesis(context.Background(), owner); err != nil {
		t.Fatal(err)
	}
	setAccountUnits(t, db, owner, 20*UnitsPerHMC)
	ctx := context.Background()
	body := admitDeliveryTestBody(t, svc, owner, "reopen-op", "reopen-camp")
	if _, err := svc.queueEscrowPendingV2(ctx, owner, body.OperationID); err != nil {
		t.Fatal(err)
	}
	appendTestPoH(t, svc)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	restored := New(db)
	if err := restored.RecoverEscrowOpenV2(ctx); err != nil {
		t.Fatal(err)
	}
	st, err := restored.EscrowPendingStatusV2(ctx, owner, body.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if st.State != "dispatch_pending" {
		t.Fatalf("reopen recover status %s", st.State)
	}
}

func TestEscrowOpenV2ImportOmitsSelectedWithoutReceipt(t *testing.T) {
	activateEscrowOpenV2ForTest(t)
	const owner = "HMC-1111111111111111"
	hub, hubDB, witness, _ := openEscrowV2HubWitness(t, owner)
	setAccountUnits(t, hubDB, owner, 20*UnitsPerHMC)
	ctx := context.Background()

	body := admitDeliveryTestBody(t, hub, owner, "omit-op", "omit-camp")
	if _, err := hub.queueEscrowPendingV2(ctx, owner, body.OperationID); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.selectEscrowPendingV2(ctx, body.OperationID, escrowOpenV2SelectionKey(1)); err != nil {
		t.Fatal(err)
	}
	blk := appendTestPoH(t, witness)
	if committedSetHasKind(t, blk, escrowv2.Kind) {
		t.Fatal("witness without pending rows included v2")
	}
	if err := hub.ImportPoHBlock(ctx, blk); err != nil {
		t.Fatalf("hub import omitted block: %v", err)
	}
	st, err := hub.EscrowPendingStatusV2(ctx, owner, body.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if st.State != "omitted" {
		t.Fatalf("omission status %s", st.State)
	}
	var reservations int
	if err := hubDB.QueryRow(`SELECT COUNT(*) FROM local_fuzz_escrow_reservations WHERE campaign_id=?`, body.Open.CampaignID).Scan(&reservations); err != nil || reservations != 0 {
		t.Fatalf("omission left reservations %d %v", reservations, err)
	}
	var receipts int
	if err := hubDB.QueryRow(`SELECT COUNT(*) FROM fuzz_escrow_open_receipts`).Scan(&receipts); err != nil || receipts != 0 {
		t.Fatalf("omission wrote receipts %d %v", receipts, err)
	}
}

func TestEscrowOpenV2ReceiptBlocksLegacyRollback(t *testing.T) {
	activateEscrowOpenV2ForTest(t)
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "v2-rollback.db", owner)
	setAccountUnits(t, db, owner, 20*UnitsPerHMC)
	ctx := context.Background()
	body := admitDeliveryTestBody(t, svc, owner, "rollback-op", "rollback-camp")
	if _, err := svc.queueEscrowPendingV2(ctx, owner, body.OperationID); err != nil {
		t.Fatal(err)
	}
	appendTestPoH(t, svc)
	if _, err := db.Exec(`DELETE FROM fuzz_campaigns WHERE id=?`, body.Open.CampaignID); err != nil {
		t.Fatal(err)
	}
	before := accountUnits(t, db, owner)
	if err := svc.RollbackUnstartedFuzzEscrow(ctx, body.Open.CampaignID); err != ErrFuzzEscrowStarted {
		t.Fatalf("receipted rollback err=%v", err)
	}
	if accountUnits(t, db, owner) != before {
		t.Fatal("receipted rollback moved owner balance")
	}
	var status string
	if err := db.QueryRow(`SELECT status FROM fuzz_campaign_escrow WHERE campaign_id=?`, body.Open.CampaignID).Scan(&status); err != nil || status != "open" {
		t.Fatalf("receipted escrow status %q %v", status, err)
	}
}

func TestEscrowOpenV2PrepaidReservationBlocksLegacyOpen(t *testing.T) {
	const owner = "HMC-aabbccddeeff0011"
	svc, _ := openChainDB(t, "v2-prepaid-hold.db", "HMC-1111111111111111")
	ctx := context.Background()
	units := 20 * UnitsPerHMC
	if _, err := svc.CreditOrdersFundForOwner(ctx, owner, "ff00112233445566778899aabbccddee", units); err != nil {
		t.Fatal(err)
	}
	body := escrowv2.Body{OperationID: "prepaid-hold-op", Open: escrowV2TermsFromLegacy(FuzzEscrowOpenBody{
		CampaignID: "prepaid-hold-camp", PayerAddress: owner, DebitAddress: DevFeeAddress,
		DebitUnits: 20 * UnitsPerHMC, BudgetUnits: 20 * UnitsPerHMC, RunsPoolUnits: 4 * UnitsPerHMC,
		BountyPoolUnits: 16 * UnitsPerHMC, BudgetRuns: 100, PerRunUnits: 4 * UnitsPerHMC / 100,
		EscrowSplit: "20_80", FeeAsset: FeeAssetHMC,
	})}
	if _, err := svc.admitEscrowPendingV2(ctx, owner, body, testEscrowPendingWork(body.Open.CampaignID)); err != nil {
		t.Fatal(err)
	}
	before, err := svc.GetOrdersPrepaidUnits(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.OpenFuzzEscrowForOwner(ctx, "legacy-after-hold", owner, 10, 100, "20_80", FeeAssetHMC); err == nil {
		t.Fatal("legacy open spent reserved prepaid")
	}
	after, err := svc.GetOrdersPrepaidUnits(ctx, owner)
	if err != nil || after != before {
		t.Fatalf("prepaid changed %d -> %d %v", before, after, err)
	}
	avail, err := svc.GetOrdersPrepaidAvailableHMC(ctx, owner)
	if err != nil || avail > 0.01 {
		t.Fatalf("available prepaid %.4f %v", avail, err)
	}
}

func TestEscrowOpenV2ProducerBudgetDoesNotHalt(t *testing.T) {
	activateEscrowOpenV2ForTest(t)
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "v2-budget.db", owner)
	setAccountUnits(t, db, owner, 20*UnitsPerHMC)
	ctx := context.Background()
	body := admitDeliveryTestBody(t, svc, owner, "budget-op", "budget-camp")
	if _, err := svc.queueEscrowPendingV2(ctx, owner, body.OperationID); err != nil {
		t.Fatal(err)
	}
	prefix := []BlockTx{{Kind: "budget_pad", Body: json.RawMessage(`{"pad":"` + strings.Repeat("a", maxCommittedSetBytes) + `"}`)}}
	out, err := svc.escrowOpenV2ProducerTier(ctx, 1, prefix, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 0 {
		t.Fatalf("budget-full producer selected %d v2 bodies", len(out))
	}
	state, _, ok := deliveryRow(t, db, body.OperationID)
	if !ok || state != "queued" {
		t.Fatalf("unselected budget miss changed state %s ok=%v", state, ok)
	}
	if _, err := svc.selectEscrowPendingV2(ctx, body.OperationID, escrowOpenV2SelectionKey(1)); err != nil {
		t.Fatal(err)
	}
	out, err = svc.escrowOpenV2ProducerTier(ctx, 1, prefix, nil)
	if err != nil {
		t.Fatalf("selected body that does not fit must not halt production: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("selected body shipped past budget: %d", len(out))
	}
	state, key, ok := deliveryRow(t, db, body.OperationID)
	if !ok || state != "selected" || key != escrowOpenV2SelectionKey(1) {
		t.Fatalf("selected budget miss state %s key %s ok=%v", state, key, ok)
	}
}

func appendTestPoH(t *testing.T, svc *Service) *block.Block {
	t.Helper()
	ctx := context.Background()
	m, err := svc.PoHTargetMod(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h, _, err := svc.Tip(ctx)
	if err != nil {
		t.Fatal(err)
	}
	n, e := firstPoHHit(m)
	b, err := svc.AppendPoHBlock(ctx, "HMC-node", n, e, BaseRewardForBlockIndex(h+1), m, "")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func committedSetHasKind(t *testing.T, b *block.Block, kind string) bool {
	t.Helper()
	for _, raw := range b.TxSet {
		var bt BlockTx
		if err := json.Unmarshal(raw, &bt); err != nil {
			t.Fatal(err)
		}
		if bt.Kind == kind {
			return true
		}
	}
	return false
}

func openEscrowV2HubWitness(t *testing.T, genesisAddr string) (*Service, *sql.DB, *Service, *sql.DB) {
	t.Helper()
	dir := t.TempDir()
	hubDB, err := store.Open(filepath.Join(dir, "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hubDB.Close() })
	hub := New(hubDB)
	if _, _, err := hub.InitGenesis(context.Background(), genesisAddr); err != nil {
		t.Fatal(err)
	}
	snap := filepath.Join(dir, "genesis.db")
	if _, err := hubDB.Exec(`VACUUM INTO ?`, snap); err != nil {
		t.Fatal(err)
	}
	src, err := sql.Open("sqlite", snap)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Exec(`VACUUM INTO ?`, filepath.Join(dir, "witness.db")); err != nil {
		src.Close()
		t.Fatal(err)
	}
	src.Close()
	witnessDB, err := store.Open(filepath.Join(dir, "witness.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { witnessDB.Close() })
	return hub, hubDB, New(witnessDB), witnessDB
}

func TestEscrowOpenV2ReservationBlocksLocalTransferSubmit(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "v2-reserve-xfer.db", owner)
	setAccountUnits(t, db, owner, 20*UnitsPerHMC)
	ctx := context.Background()
	body := admitDeliveryTestBody(t, svc, owner, "reserve-xfer-op", "reserve-xfer-camp")
	if blocked, err := svc.escrowReservationBlocksSpend(ctx, "hmc", owner, 20*UnitsPerHMC, 20*UnitsPerHMC); err != nil || !blocked {
		t.Fatalf("reservation should block a full-balance spend: blocked=%v err=%v", blocked, err)
	}
	if err := svc.cancelUnqueuedEscrowPendingV2(ctx, owner, body.OperationID); err != nil {
		t.Fatal(err)
	}
	if blocked, err := svc.escrowReservationBlocksSpend(ctx, "hmc", owner, 20*UnitsPerHMC, 20*UnitsPerHMC); err != nil || blocked {
		t.Fatalf("released reservation still blocks spend: blocked=%v err=%v", blocked, err)
	}
}

func TestEscrowOpenV2ProducerSkipsReservedTransferWithoutHidingApplyPool(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := addressFromPubKeyHex(hex.EncodeToString(pub))
	if err != nil {
		t.Fatal(err)
	}
	svc, db := openChainDB(t, "v2-reserve-producer.db", owner)
	setAccountUnits(t, db, owner, 20*UnitsPerHMC)
	ctx := context.Background()
	admitDeliveryTestBody(t, svc, owner, "reserve-producer-op", "reserve-producer-camp")
	tx := signTransfer(t, TransferTx{
		TxType: "transfer_v1", From: owner, To: "HMC-2222222222222222",
		AmountUnits: 10 * UnitsPerHMC, FeeUnits: DefaultTransferMinFee, Nonce: 0,
		TimestampUnix: 1_700_000_000, PubKeyEd25519: hex.EncodeToString(pub),
	}, priv)
	hash, err := tx.HashHex()
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(tx)
	if _, err := db.Exec(`INSERT INTO tx_pool (tx_hash, tx_json, from_address, to_address, nonce, fee_units, amount_units, received_at, status, reject_code)
		VALUES (?, ?, ?, ?, ?, ?, ?, 1, 'pending', '')`, hash, string(raw), tx.From, tx.To, tx.Nonce, tx.FeeUnits, tx.AmountUnits); err != nil {
		t.Fatal(err)
	}
	applyPool, err := svc.loadPendingTransfers(ctx, DefaultTransferMaxBatch)
	if err != nil || len(applyPool) != 1 {
		t.Fatalf("apply pool hid reserved transfer: n=%d err=%v", len(applyPool), err)
	}
	producerPool, err := svc.loadPendingTransfersForProducer(ctx, DefaultTransferMaxBatch)
	if err != nil || len(producerPool) != 0 {
		t.Fatalf("producer packed reserved transfer: n=%d err=%v", len(producerPool), err)
	}
}

func TestEscrowSUPDiscountHoldBlocksSpendUntilRelease(t *testing.T) {
	const owner = "HMC-1111111111111111"
	svc, db := openChainDB(t, "v2-sup-hold.db", owner)
	if _, err := db.Exec(`INSERT INTO accounts (address, balance_units, balance_sup_units, next_nonce, updated_at) VALUES (?, 0, 5000, 0, 1)
		ON CONFLICT(address) DO UPDATE SET balance_sup_units=5000`, owner); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := svc.ReserveEscrowSUPDiscount(ctx, "sup-hold-camp", owner, 4000); err != nil {
		t.Fatal(err)
	}
	if blocked, err := svc.escrowReservationBlocksSpend(ctx, "sup", owner, 5000, 2000); err != nil || !blocked {
		t.Fatalf("discount hold should block SUP spend: blocked=%v err=%v", blocked, err)
	}
	if err := svc.ReleaseEscrowSUPDiscount(ctx, "sup-hold-camp"); err != nil {
		t.Fatal(err)
	}
	if blocked, err := svc.escrowReservationBlocksSpend(ctx, "sup", owner, 5000, 2000); err != nil || blocked {
		t.Fatalf("released discount still blocks SUP: blocked=%v err=%v", blocked, err)
	}
}
