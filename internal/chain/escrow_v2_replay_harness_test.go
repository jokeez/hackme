package chain

// Stage 6 component replay harness for escrow v2.
// Default activation still leaves the kind unregistered. With a concrete
// activation height the harness drives AppendPoHBlock / ImportPoHBlock, and a
// height-keyed selection omitted from that committed set releases reservations.
// A custom selection key with no committed height still retains the hold:
// recoverEscrowLocalV2 must not treat a missing receipt as omission.
// Close, settle, and reopen v2 kernels exist and stay unregistered until their
// own activation height. Live close and settle remain on the legacy path.
// A future height on hub and witness together is a local rehearsal only.
//
// It stitches hub/witness stores, the registered dispatcher, signed competing
// transfers, pending selection without a receipt, and projection/dispatch crash
// points, comparing escrow/receipt/SUP tables via escrowV2CanonicalSnapshot.

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"hackme/api/escrowv2"
	"hackme/internal/block"
	"hackme/internal/store"
)

func newEscrowV2ReplayPair(t *testing.T, name, owner string) (hub, witness *Service) {
	t.Helper()
	activateEconomyForTest(t)
	hub, hdb := openChainDB(t, name+"-hub.db", owner)
	witness, wdb := openChainDB(t, name+"-witness.db", owner)
	// Divergent local mirrors must not affect canonical open outcomes.
	if _, err := hdb.Exec(`INSERT INTO orders_prepaid(address,balance_units,updated_at) VALUES(?,?,1)`, owner, 11*UnitsPerHMC); err != nil {
		t.Fatal(err)
	}
	if _, err := wdb.Exec(`INSERT INTO orders_prepaid(address,balance_units,updated_at) VALUES(?,?,1)`, owner, 3*UnitsPerHMC); err != nil {
		t.Fatal(err)
	}
	if _, err := hdb.Exec(`UPDATE wallet SET balance_units=9 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := wdb.Exec(`UPDATE wallet SET balance_units=1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	return hub, witness
}

func assertEscrowV2CanonEqual(t *testing.T, hub, witness *Service) {
	t.Helper()
	if escrowV2CanonicalSnapshot(t, hub) != escrowV2CanonicalSnapshot(t, witness) {
		t.Fatal("hub/witness canonical escrow/receipt/SUP snapshot diverged")
	}
}

func TestEscrowV2ReplayHarnessDualStoreKernelParity(t *testing.T) {
	const owner = "HMC-1111111111111111"
	hub, witness := newEscrowV2ReplayPair(t, "replay-parity", owner)
	setAccountUnits(t, hub.db, owner, 25*UnitsPerHMC)
	setAccountUnits(t, witness.db, owner, 25*UnitsPerHMC)
	body := escrowv2.Body{OperationID: "replay-parity-op", Open: escrowV2TermsFromLegacy(reservationTestBody("replay-parity-camp", owner))}
	for _, svc := range []*Service{hub, witness} {
		if got := runEscrowV2Kernel(t, svc, 5, body); got.Outcome != "accepted" || got.Replay {
			t.Fatalf("open %+v", got)
		}
	}
	assertEscrowV2CanonEqual(t, hub, witness)
	for _, svc := range []*Service{hub, witness} {
		if got := runEscrowV2Kernel(t, svc, 6, body); !got.Replay || got.Outcome != "accepted" {
			t.Fatalf("replay %+v", got)
		}
	}
	assertEscrowV2CanonEqual(t, hub, witness)
}

func TestEscrowV2ReplayHarnessCompetingTransferThenOpen(t *testing.T) {
	activateEconomyForTest(t)
	senderKey := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	receiverSeed := make([]byte, ed25519.SeedSize)
	receiverSeed[0] = 2
	receiverKey := ed25519.NewKeyFromSeed(receiverSeed)
	pub := hex.EncodeToString(senderKey.Public().(ed25519.PublicKey))
	sender, err := addressFromPubKeyHex(pub)
	if err != nil {
		t.Fatal(err)
	}
	receiver, err := addressFromPubKeyHex(hex.EncodeToString(receiverKey.Public().(ed25519.PublicKey)))
	if err != nil {
		t.Fatal(err)
	}
	hub, hdb := openChainDB(t, "replay-xfer-hub.db", sender)
	witness, wdb := openChainDB(t, "replay-xfer-wit.db", sender)
	setAccountUnits(t, hdb, sender, 10*UnitsPerHMC)
	setAccountUnits(t, wdb, sender, 10*UnitsPerHMC)
	if _, err := hdb.Exec(`INSERT INTO orders_prepaid(address,balance_units,updated_at) VALUES(?,?,1)`, sender, 7*UnitsPerHMC); err != nil {
		t.Fatal(err)
	}
	if _, err := wdb.Exec(`INSERT INTO orders_prepaid(address,balance_units,updated_at) VALUES(?,?,1)`, sender, 1*UnitsPerHMC); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	work := testEscrowPendingWork("replay-xfer-camp")
	b := escrowv2.Body{OperationID: "replay-xfer-op", Open: escrowV2TermsFromLegacy(reservationTestBody("replay-xfer-camp", sender))}
	if _, err := hub.admitEscrowPendingV2(ctx, sender, b, work); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.queueEscrowPendingV2(ctx, sender, b.OperationID); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.selectEscrowPendingV2(ctx, b.OperationID, "candidate"); err != nil {
		t.Fatal(err)
	}

	const height = uint64(5)
	amount := uint64(10*UnitsPerHMC) - DefaultTransferMinFee
	transfer := signTransfer(t, TransferTx{
		TxType: "transfer_v1", From: sender, To: receiver, AmountUnits: amount,
		FeeUnits: DefaultTransferMinFee, Nonce: 0, TimestampUnix: 1_700_000_000 + int64(height), PubKeyEd25519: pub,
	}, senderKey)
	entries := []BlockTx{{Kind: BlockTxTransfer, Body: mustRaw(t, transfer)}}
	applyReservationBlock(t, hub, height, entries)
	applyReservationBlock(t, witness, height, entries)

	for _, svc := range []*Service{hub, witness} {
		if got := runEscrowV2Kernel(t, svc, 6, b); got.Outcome != "insufficient_balance" {
			t.Fatalf("open after spend %+v", got)
		}
	}
	assertEscrowV2CanonEqual(t, hub, witness)
	if state, err := hub.reconcileEscrowPendingV2(ctx, b.OperationID); err != nil || state != "rejected" {
		t.Fatalf("reconcile after competing spend: %s %v", state, err)
	}
	if reservationCount(t, hdb, b.Open.CampaignID) != 0 {
		t.Fatal("rejected projection kept reservations")
	}
	assertEscrowV2CanonEqual(t, hub, witness)
	var n int
	if err := hdb.QueryRow(`SELECT COUNT(*) FROM fuzz_campaign_escrow`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("escrow rows=%d %v", n, err)
	}
}

func TestEscrowV2ReplayHarnessSelectedOmittedNoReceipt(t *testing.T) {
	const owner = "HMC-1111111111111111"
	hub, witness := newEscrowV2ReplayPair(t, "replay-omit", owner)
	setAccountUnits(t, hub.db, owner, 20*UnitsPerHMC)
	setAccountUnits(t, witness.db, owner, 20*UnitsPerHMC)
	ctx := context.Background()
	b := admitDeliveryTestBody(t, hub, owner, "replay-omit-op", "replay-omit-camp")
	if _, err := hub.queueEscrowPendingV2(ctx, owner, b.OperationID); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.selectEscrowPendingV2(ctx, b.OperationID, "candidate"); err != nil {
		t.Fatal(err)
	}
	applyReservationEmptyBlock(t, hub, 5)
	applyReservationEmptyBlock(t, witness, 5)
	if state, err := hub.reconcileEscrowPendingV2(ctx, b.OperationID); err != nil || state != "selected" {
		t.Fatalf("omission must keep selection: %s %v", state, err)
	}
	if reservationCount(t, hub.db, b.Open.CampaignID) != 1 {
		t.Fatal("omission released reservations")
	}
	var receipts int
	if err := hub.db.QueryRow(`SELECT COUNT(*) FROM fuzz_escrow_open_receipts`).Scan(&receipts); err != nil || receipts != 0 {
		t.Fatalf("receipts=%d %v", receipts, err)
	}
	assertEscrowV2CanonEqual(t, hub, witness)

	raw, err := b.CanonicalJSON()
	if err != nil {
		t.Fatal(err)
	}
	entries := []BlockTx{{Kind: escrowv2.Kind, Body: raw}}
	encoded, err := encodeCommittedSet(entries)
	if err != nil {
		t.Fatal(err)
	}
	root, err := committedSetRoot(entries)
	if err != nil {
		t.Fatal(err)
	}
	blk := &block.Block{Index: 7, Hash: fmt.Sprintf("reservation-block-%d", 7), Timestamp: 1_700_000_000 + 7, TxSet: encoded, TxSetRoot: root}
	tx, err := hub.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := hub.applyCommittedBlockTxs(ctx, tx, blk); err == nil {
		t.Fatal("default activation must still hard-fail unknown_kind for v2")
	}
}

func TestEscrowV2ReplayHarnessRegisteredDispatcherInclude(t *testing.T) {
	activateEscrowOpenV2ForTest(t)
	const owner = "HMC-1111111111111111"
	hub, hubDB, witness, witnessDB := openEscrowV2HubWitness(t, owner)
	setAccountUnits(t, hubDB, owner, 20*UnitsPerHMC)
	setAccountUnits(t, witnessDB, owner, 20*UnitsPerHMC)
	ctx := context.Background()
	body := admitDeliveryTestBody(t, hub, owner, "replay-include-op", "replay-include-camp")
	if _, err := hub.queueEscrowPendingV2(ctx, owner, body.OperationID); err != nil {
		t.Fatal(err)
	}
	blk := appendTestPoH(t, hub)
	if !committedSetHasKind(t, blk, escrowv2.Kind) {
		t.Fatal("registered producer omitted queued v2")
	}
	if err := witness.ImportPoHBlock(ctx, blk); err != nil {
		t.Fatalf("witness import: %v", err)
	}
	assertEscrowV2CanonEqual(t, hub, witness)
	var hubReceipts, witnessReceipts int
	if err := hubDB.QueryRow(`SELECT COUNT(*) FROM fuzz_escrow_open_receipts WHERE operation_id=? AND outcome='accepted'`, body.OperationID).Scan(&hubReceipts); err != nil || hubReceipts != 1 {
		t.Fatalf("hub receipt %d %v", hubReceipts, err)
	}
	if err := witnessDB.QueryRow(`SELECT COUNT(*) FROM fuzz_escrow_open_receipts WHERE operation_id=? AND outcome='accepted'`, body.OperationID).Scan(&witnessReceipts); err != nil || witnessReceipts != 1 {
		t.Fatalf("witness receipt %d %v", witnessReceipts, err)
	}
}

func TestEscrowV2ReplayHarnessCommittedOmissionReleases(t *testing.T) {
	activateEscrowOpenV2ForTest(t)
	const owner = "HMC-1111111111111111"
	hub, hubDB, witness, witnessDB := openEscrowV2HubWitness(t, owner)
	setAccountUnits(t, hubDB, owner, 20*UnitsPerHMC)
	setAccountUnits(t, witnessDB, owner, 20*UnitsPerHMC)
	ctx := context.Background()
	body := admitDeliveryTestBody(t, hub, owner, "replay-commit-omit-op", "replay-commit-omit-camp")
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
		t.Fatalf("committed omission status %s", st.State)
	}
	if reservationCount(t, hubDB, body.Open.CampaignID) != 0 {
		t.Fatal("committed omission retained reservations")
	}
	var receipts int
	if err := hubDB.QueryRow(`SELECT COUNT(*) FROM fuzz_escrow_open_receipts`).Scan(&receipts); err != nil || receipts != 0 {
		t.Fatalf("omission wrote receipts %d %v", receipts, err)
	}
	assertEscrowV2CanonEqual(t, hub, witness)
}

func TestEscrowV2ReplayHarnessProjectDispatchCrashPoints(t *testing.T) {
	const owner = "HMC-1111111111111111"
	hub, witness := newEscrowV2ReplayPair(t, "replay-crash", owner)
	setAccountUnits(t, hub.db, owner, 30*UnitsPerHMC)
	setAccountUnits(t, witness.db, owner, 30*UnitsPerHMC)
	ctx := context.Background()
	b := admitDeliveryTestBody(t, hub, owner, "replay-crash-op", "replay-crash-camp")
	if _, err := hub.queueEscrowPendingV2(ctx, owner, b.OperationID); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.selectEscrowPendingV2(ctx, b.OperationID, "candidate"); err != nil {
		t.Fatal(err)
	}
	for _, svc := range []*Service{hub, witness} {
		if got := runEscrowV2Kernel(t, svc, 5, b); got.Outcome != "accepted" {
			t.Fatalf("include %+v", got)
		}
	}
	assertEscrowV2CanonEqual(t, hub, witness)
	if state, err := hub.reconcileEscrowPendingV2(ctx, b.OperationID); err != nil || state != "accepted_pending_projection" {
		t.Fatalf("reconcile: %s %v", state, err)
	}
	before := escrowV2CanonicalSnapshot(t, hub)

	if _, err := hub.db.Exec(`CREATE TRIGGER fail_proj BEFORE INSERT ON local_fuzz_escrow_projections BEGIN SELECT RAISE(ABORT,'projection failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.projectEscrowAcceptedV2(ctx, b.OperationID); err == nil {
		t.Fatal("projection fault hidden")
	}
	if escrowV2CanonicalSnapshot(t, hub) != before || escrowV2CanonicalSnapshot(t, witness) != before {
		t.Fatal("faulty projection mutated canonical state")
	}
	if _, err := hub.db.Exec(`DROP TRIGGER fail_proj`); err != nil {
		t.Fatal(err)
	}
	if state, err := hub.projectEscrowAcceptedV2(ctx, b.OperationID); err != nil || state != "projected" {
		t.Fatalf("project recover: %s %v", state, err)
	}
	assertEscrowV2CanonEqual(t, hub, witness)

	if _, err := hub.enqueueEscrowDispatchV2(ctx, b.OperationID); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.db.Exec(`CREATE TRIGGER fail_ack BEFORE UPDATE ON local_fuzz_escrow_dispatch_outbox BEGIN SELECT RAISE(ABORT,'ack failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.ackEscrowDispatchV2(ctx, b.OperationID, "replay-ack"); err == nil {
		t.Fatal("ack fault hidden")
	}
	if escrowV2CanonicalSnapshot(t, hub) != before {
		t.Fatal("faulty ack mutated canonical state")
	}
	if _, err := hub.db.Exec(`DROP TRIGGER fail_ack`); err != nil {
		t.Fatal(err)
	}
	if state, err := hub.ackEscrowDispatchV2(ctx, b.OperationID, "replay-ack"); err != nil || state != "dispatched" {
		t.Fatalf("ack recover: %s %v", state, err)
	}
	if again, err := New(hub.db).ackEscrowDispatchV2(ctx, b.OperationID, "replay-ack"); err != nil || again != "dispatched" {
		t.Fatalf("ack replay: %s %v", again, err)
	}
	if _, err := hub.ackEscrowDispatchV2(ctx, b.OperationID, "other"); !errors.Is(err, errEscrowDispatchAck) {
		t.Fatalf("foreign ack: %v", err)
	}
	assertEscrowV2CanonEqual(t, hub, witness)
}

func TestEscrowV2ReplayHarnessCloseSettleHubWitness(t *testing.T) {
	activateEscrowOpenV2ForTest(t)
	t.Setenv("HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT", "1")
	ResetEscrowCloseV2ActivationHeightForTest()
	t.Cleanup(ResetEscrowCloseV2ActivationHeightForTest)

	const owner = "HMC-1111111111111111"
	const miner = "HMC-2222222222222222"
	hub, hubDB, witness, witnessDB := openEscrowV2HubWitness(t, owner)
	setAccountUnits(t, hubDB, owner, 20*UnitsPerHMC)
	setAccountUnits(t, witnessDB, owner, 20*UnitsPerHMC)
	ctx := context.Background()
	body := admitDeliveryTestBody(t, hub, owner, "replay-close-op", "replay-close-camp")
	if _, err := hub.queueEscrowPendingV2(ctx, owner, body.OperationID); err != nil {
		t.Fatal(err)
	}
	openBlk := appendTestPoH(t, hub)
	if !committedSetHasKind(t, openBlk, escrowv2.Kind) {
		t.Fatal("open v2 missing")
	}
	if err := witness.ImportPoHBlock(ctx, openBlk); err != nil {
		t.Fatalf("witness open: %v", err)
	}

	eventID := FuzzSettleEventID(body.Open.CampaignID, 1)
	if disp, err := hub.QueueFuzzSettleForBlock(ctx, eventID, "run", body.Open.CampaignID, miner, ""); err != nil || !disp.Pending {
		t.Fatalf("settle queue %+v %v", disp, err)
	}
	settleBlk := appendTestPoH(t, hub)
	if !committedSetHasKind(t, settleBlk, escrowSettleV2Kind) {
		t.Fatal("settle stayed on v1 after close activation")
	}
	if err := witness.ImportPoHBlock(ctx, settleBlk); err != nil {
		t.Fatalf("witness settle: %v", err)
	}

	if _, err := hub.CancelFuzzEscrow(ctx, body.Open.CampaignID); err != nil {
		t.Fatal(err)
	}
	closeBlk := appendTestPoH(t, hub)
	if !committedSetHasKind(t, closeBlk, escrowCloseV2Kind) {
		t.Fatal("close stayed on v1 after close activation")
	}
	if committedSetHasKind(t, closeBlk, BlockTxFuzzEscrowClose) {
		t.Fatal("v1 close shipped beside close v2")
	}
	if err := witness.ImportPoHBlock(ctx, closeBlk); err != nil {
		t.Fatalf("witness close: %v", err)
	}
	assertEscrowV2CanonEqual(t, hub, witness)
	var hubCloses, witnessCloses, hubSettles, witnessSettles int
	if err := hubDB.QueryRow(`SELECT COUNT(*) FROM fuzz_escrow_close_receipts WHERE outcome='accepted'`).Scan(&hubCloses); err != nil || hubCloses != 1 {
		t.Fatalf("hub close receipts %d %v", hubCloses, err)
	}
	if err := witnessDB.QueryRow(`SELECT COUNT(*) FROM fuzz_escrow_close_receipts WHERE outcome='accepted'`).Scan(&witnessCloses); err != nil || witnessCloses != 1 {
		t.Fatalf("witness close receipts %d %v", witnessCloses, err)
	}
	if err := hubDB.QueryRow(`SELECT COUNT(*) FROM fuzz_escrow_settle_receipts WHERE outcome='accepted'`).Scan(&hubSettles); err != nil || hubSettles != 1 {
		t.Fatalf("hub settle receipts %d %v", hubSettles, err)
	}
	if err := witnessDB.QueryRow(`SELECT COUNT(*) FROM fuzz_escrow_settle_receipts WHERE outcome='accepted'`).Scan(&witnessSettles); err != nil || witnessSettles != 1 {
		t.Fatalf("witness settle receipts %d %v", witnessSettles, err)
	}
	var hubHash, witnessHash string
	if err := hubDB.QueryRow(`SELECT body_hash FROM fuzz_escrow_close_receipts WHERE outcome='accepted'`).Scan(&hubHash); err != nil {
		t.Fatal(err)
	}
	if err := witnessDB.QueryRow(`SELECT body_hash FROM fuzz_escrow_close_receipts WHERE outcome='accepted'`).Scan(&witnessHash); err != nil || witnessHash != hubHash {
		t.Fatalf("close receipt diverged %s %s %v", hubHash, witnessHash, err)
	}

	if _, err := hub.ReopenFuzzEscrowForSettleDrain(ctx, body.Open.CampaignID); err != nil {
		t.Fatalf("reopen queue: %v", err)
	}
	reopenBlk := appendTestPoH(t, hub)
	if !committedSetHasKind(t, reopenBlk, escrowReopenV2Kind) {
		t.Fatal("reopen stayed on v1 after close-v2 receipt")
	}
	if committedSetHasKind(t, reopenBlk, BlockTxFuzzEscrowReopen) {
		t.Fatal("v1 reopen shipped beside reopen v2")
	}
	if err := witness.ImportPoHBlock(ctx, reopenBlk); err != nil {
		t.Fatalf("witness reopen: %v", err)
	}
	assertEscrowV2CanonEqual(t, hub, witness)
	var hubReopens, witnessReopens int
	if err := hubDB.QueryRow(`SELECT COUNT(*) FROM fuzz_escrow_reopen_receipts WHERE outcome='accepted'`).Scan(&hubReopens); err != nil || hubReopens != 1 {
		t.Fatalf("hub reopen receipts %d %v", hubReopens, err)
	}
	if err := witnessDB.QueryRow(`SELECT COUNT(*) FROM fuzz_escrow_reopen_receipts WHERE outcome='accepted'`).Scan(&witnessReopens); err != nil || witnessReopens != 1 {
		t.Fatalf("witness reopen receipts %d %v", witnessReopens, err)
	}
	var status string
	if err := hubDB.QueryRow(`SELECT status FROM fuzz_campaign_escrow WHERE campaign_id=?`, body.Open.CampaignID).Scan(&status); err != nil || status != "open" {
		t.Fatalf("hub reopen status %s %v", status, err)
	}
}

func TestEscrowV2ReplayHarnessRollbackUnsafeAfterCloseV2(t *testing.T) {
	activateEscrowOpenV2ForTest(t)
	const futureHeight = "3"
	t.Setenv("HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT", futureHeight)
	ResetEscrowCloseV2ActivationHeightForTest()
	t.Cleanup(ResetEscrowCloseV2ActivationHeightForTest)
	if EscrowCloseV2ActivationHeight() != 3 {
		t.Fatalf("cutover height %d", EscrowCloseV2ActivationHeight())
	}

	const owner = "HMC-1111111111111111"
	const miner = "HMC-2222222222222222"
	hub, hubDB, witness, witnessDB := openEscrowV2HubWitness(t, owner)
	setAccountUnits(t, hubDB, owner, 20*UnitsPerHMC)
	setAccountUnits(t, witnessDB, owner, 20*UnitsPerHMC)
	ctx := context.Background()
	body := admitDeliveryTestBody(t, hub, owner, "cutover-op", "cutover-camp")
	if _, err := hub.queueEscrowPendingV2(ctx, owner, body.OperationID); err != nil {
		t.Fatal(err)
	}
	openBlk := appendTestPoH(t, hub)
	if !committedSetHasKind(t, openBlk, escrowv2.Kind) {
		t.Fatal("open v2 missing before the close height")
	}
	if err := witness.ImportPoHBlock(ctx, openBlk); err != nil {
		t.Fatalf("witness open: %v", err)
	}
	preBlk := appendTestPoH(t, hub)
	if committedSetHasKind(t, preBlk, escrowCloseV2Kind) || committedSetHasKind(t, preBlk, escrowSettleV2Kind) {
		t.Fatal("close/settle v2 shipped before the future height")
	}
	if err := witness.ImportPoHBlock(ctx, preBlk); err != nil {
		t.Fatalf("witness pre-cutover: %v", err)
	}

	snap := filepath.Join(t.TempDir(), "pre-v2.db")
	if _, err := witnessDB.Exec(`VACUUM INTO ?`, snap); err != nil {
		t.Fatal(err)
	}

	eventID := FuzzSettleEventID(body.Open.CampaignID, 1)
	if disp, err := hub.QueueFuzzSettleForBlock(ctx, eventID, "run", body.Open.CampaignID, miner, ""); err != nil || !disp.Pending {
		t.Fatalf("settle queue %+v %v", disp, err)
	}
	settleBlk := appendTestPoH(t, hub)
	if settleBlk.Index != 3 || !committedSetHasKind(t, settleBlk, escrowSettleV2Kind) {
		t.Fatal("first block at the future height did not settle on v2")
	}
	if err := witness.ImportPoHBlock(ctx, settleBlk); err != nil {
		t.Fatalf("matching witness settle: %v", err)
	}

	if _, err := hub.CancelFuzzEscrow(ctx, body.Open.CampaignID); err != nil {
		t.Fatal(err)
	}
	closeBlk := appendTestPoH(t, hub)
	if !committedSetHasKind(t, closeBlk, escrowCloseV2Kind) {
		t.Fatal("cutover close stayed on v1")
	}
	if committedSetHasKind(t, closeBlk, BlockTxFuzzEscrowClose) {
		t.Fatal("v1 close shipped beside close v2")
	}
	if err := witness.ImportPoHBlock(ctx, closeBlk); err != nil {
		t.Fatalf("matching witness close: %v", err)
	}
	assertEscrowV2CanonEqual(t, hub, witness)

	if _, err := hub.ReopenFuzzEscrowForSettleDrain(ctx, body.Open.CampaignID); err != nil {
		t.Fatalf("reopen queue: %v", err)
	}
	reopenBlk := appendTestPoH(t, hub)
	if !committedSetHasKind(t, reopenBlk, escrowReopenV2Kind) {
		t.Fatal("cutover reopen stayed on v1")
	}
	if err := witness.ImportPoHBlock(ctx, reopenBlk); err != nil {
		t.Fatalf("matching witness reopen: %v", err)
	}
	assertEscrowV2CanonEqual(t, hub, witness)

	// After the first v2 block, a process without the close height cannot follow.
	t.Setenv("HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT", "")
	ResetEscrowCloseV2ActivationHeightForTest()
	freshDB, err := store.Open(snap)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { freshDB.Close() })
	fresh := New(freshDB)
	if err := fresh.ImportPoHBlock(ctx, settleBlk); err == nil {
		t.Fatal("unset close height imported a settle-v2 block")
	} else if !strings.Contains(err.Error(), "unknown") && !strings.Contains(err.Error(), escrowSettleV2Kind) {
		t.Fatalf("rollback refusal: %v", err)
	}
	if err := fresh.ImportPoHBlock(ctx, closeBlk); err == nil {
		t.Fatal("unset close height skipped ahead to a close-v2 block")
	}
}
