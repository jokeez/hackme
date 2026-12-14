package chain

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"hackme/internal/block"
	"hackme/internal/store"
)

func reservationTestBody(id, addr string) FuzzEscrowOpenBody {
	return FuzzEscrowOpenBody{CampaignID: id, DebitAddress: addr, DebitWallet: true, DebitUnits: 10 * UnitsPerHMC, BudgetUnits: 10 * UnitsPerHMC, RunsPoolUnits: 2 * UnitsPerHMC, BountyPoolUnits: 8 * UnitsPerHMC, BudgetRuns: 100, PerRunUnits: 2 * UnitsPerHMC / 100, EscrowSplit: "20_80", FeeAsset: FeeAssetHMC, CreatedAt: 1700000000}
}

func reservationRoot(t *testing.T, s *Service) string {
	t.Helper()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	root, err := s.stateRoot(context.Background(), tx)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func applyReservationEmptyBlock(t *testing.T, svc *Service, height uint64) {
	t.Helper()
	applyReservationBlock(t, svc, height, nil)
}

func applyReservationBlock(t *testing.T, svc *Service, height uint64, entries []BlockTx) {
	t.Helper()
	encoded, err := encodeCommittedSet(entries)
	if err != nil {
		t.Fatal(err)
	}
	root, err := committedSetRoot(entries)
	if err != nil {
		t.Fatal(err)
	}
	b := &block.Block{Index: height, Hash: fmt.Sprintf("reservation-block-%d", height), Timestamp: 1_700_000_000 + int64(height), TxSet: encoded, TxSetRoot: root}
	tx, err := svc.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := svc.applyCommittedBlockTxs(context.Background(), tx, b); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestEscrowReservationOmittedOpenDoesNotChangeCanonicalState(t *testing.T) {
	activateEconomyForTest(t)
	ctx := context.Background()
	const addr = "HMC-1111111111111111"
	hub, hdb := openChainDB(t, "hub.db", addr)
	witness, wdb := openChainDB(t, "witness.db", addr)
	preFundEscrow(t, ctx, hdb, addr, 50)
	preFundEscrow(t, ctx, wdb, addr, 50)
	if _, err := wdb.Exec(`UPDATE wallet SET address='HMC-3333333333333333', balance_units=0, balance_hmc=0 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	before := reservationRoot(t, hub)
	if before != reservationRoot(t, witness) {
		t.Fatal("initial roots differ")
	}
	body := reservationTestBody("omitted", addr)
	hash, err := hub.reserveFuzzEscrowIntent(ctx, body)
	if err != nil {
		t.Fatal(err)
	}
	if hash == "" {
		t.Fatal("missing intent hash")
	}
	if reservationRoot(t, hub) != before {
		t.Fatal("reservation changed canonical root")
	}
	for i := 0; i < 3; i++ {
		// No queued body is selected: a local reservation must never leak into a
		// block, regardless of how many blocks omit it or how long it is pending.
		applyReservationEmptyBlock(t, hub, uint64(i+5))
		applyReservationEmptyBlock(t, witness, uint64(i+5))
		if got := reservationRoot(t, hub); got != reservationRoot(t, witness) || got != before {
			t.Fatalf("root divergence after omission %d", i)
		}
	}
	var count int
	if err := hdb.QueryRow(`SELECT COUNT(*) FROM fuzz_campaign_escrow WHERE campaign_id=?`, body.CampaignID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("reservation created canonical escrow")
	}
	if err := hdb.QueryRow(`SELECT COUNT(*) FROM economy_pool`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("inert foundation must not enqueue legacy bodies")
	}
	if err := hub.cancelFuzzEscrowIntent(ctx, body.CampaignID); err != nil {
		t.Fatal(err)
	}
	if err := hub.cancelFuzzEscrowIntent(ctx, body.CampaignID); err != nil {
		t.Fatal(err)
	}
	if reservationRoot(t, hub) != before {
		t.Fatal("cancel changed canonical state")
	}
	if _, err := hub.reserveFuzzEscrowIntent(ctx, body); !errors.Is(err, errEscrowIntentTerminal) {
		t.Fatalf("cancelled intent resurrected: %v", err)
	}
}

func TestEscrowReservationImmutableRetryAndRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "restart.db")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := New(db)
	const addr = "HMC-1111111111111111"
	if _, _, err := svc.InitGenesis(ctx, addr); err != nil {
		t.Fatal(err)
	}
	preFundEscrow(t, ctx, db, addr, 10)
	body := reservationTestBody("retry", addr)
	first, err := svc.reserveFuzzEscrowIntent(ctx, body)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc = New(db)
	again, err := svc.reserveFuzzEscrowIntent(ctx, body)
	if err != nil || again != first {
		t.Fatalf("retry after restart: %s %v", again, err)
	}
	changed := body
	changed.EscrowSplit = "40_60"
	if _, err := svc.reserveFuzzEscrowIntent(ctx, changed); !errors.Is(err, errEscrowIntentConflict) {
		t.Fatalf("changed payload accepted: %v", err)
	}
	body.CampaignID = "other"
	if _, err := svc.reserveFuzzEscrowIntent(ctx, body); !errors.Is(err, ErrFuzzInsufficientBalance) {
		t.Fatalf("reservation lost after restart: %v", err)
	}
	if err := svc.cancelFuzzEscrowIntent(ctx, "retry"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.reserveFuzzEscrowIntent(ctx, body); err != nil {
		t.Fatalf("cancel did not release availability: %v", err)
	}
}

func TestEscrowReservationTenantNeedsClaimAndSharedCustody(t *testing.T) {
	ctx := context.Background()
	const ownerA = "HMC-aaaaaaaaaaaaaaaa"
	const ownerB = "HMC-bbbbbbbbbbbbbbbb"
	svc, db := openChainDB(t, "custody.db", ownerA)
	setAccountUnits(t, db, DevFeeAddress, 10*UnitsPerHMC)
	for _, owner := range []string{ownerA, ownerB} {
		if _, err := db.Exec(`INSERT INTO orders_prepaid(address,balance_units,updated_at) VALUES(?,?,1)`, owner, 10*UnitsPerHMC); err != nil {
			t.Fatal(err)
		}
	}
	body := reservationTestBody("tenant-a", DevFeeAddress)
	body.PayerAddress, body.DebitWallet = ownerA, false
	before := reservationRoot(t, svc)
	if _, err := svc.reserveFuzzEscrowIntent(ctx, body); err != nil {
		t.Fatal(err)
	}
	body.CampaignID, body.PayerAddress = "tenant-b", ownerB
	if _, err := svc.reserveFuzzEscrowIntent(ctx, body); !errors.Is(err, ErrFuzzInsufficientBalance) {
		t.Fatalf("second tenant reserved the same custody: %v", err)
	}
	if reservationRoot(t, svc) != before {
		t.Fatal("tenant reservation changed canonical custody")
	}
	if err := svc.cancelFuzzEscrowIntent(ctx, "tenant-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE orders_prepaid SET balance_units=0 WHERE address=?`, ownerB); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.reserveFuzzEscrowIntent(ctx, body); !errors.Is(err, ErrFuzzInsufficientBalance) {
		t.Fatalf("custody without customer claim accepted: %v", err)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM local_fuzz_escrow_reservations`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("failed admission retained partial reservations: %d %v", count, err)
	}
}

func TestEscrowReservationSUPFeeAndMissingWalletMirror(t *testing.T) {
	ctx := context.Background()
	const addr = "HMC-1111111111111111"
	svc, db := openChainDB(t, "sup.db", addr)
	preFundEscrow(t, ctx, db, addr, 50)
	body := reservationTestBody("sup", addr)
	body.FeeAsset, body.FeeBurnUnits = FeeAssetSUP, 1
	body.FeeSUPUnits = SUPFeeRateToHMCFee
	if _, err := svc.reserveFuzzEscrowIntent(ctx, body); !errors.Is(err, ErrFuzzInsufficientBalance) {
		t.Fatalf("missing SUP accepted: %v", err)
	}
	if _, err := db.Exec(`UPDATE accounts SET balance_sup_units=? WHERE address=?`, body.FeeSUPUnits, addr); err != nil {
		t.Fatal(err)
	}
	// Admission to the local reservation store is based on accounts, never on
	// a stale or missing primary-wallet mirror.
	if _, err := db.Exec(`DELETE FROM wallet`); err != nil {
		t.Fatal(err)
	}
	before := reservationRoot(t, svc)
	if _, err := svc.reserveFuzzEscrowIntent(ctx, body); err != nil {
		t.Fatal(err)
	}
	body.CampaignID = "second-sup"
	if _, err := svc.reserveFuzzEscrowIntent(ctx, body); !errors.Is(err, ErrFuzzInsufficientBalance) {
		t.Fatalf("SUP fee was reserved twice: %v", err)
	}
	if reservationRoot(t, svc) != before {
		t.Fatal("SUP reservation affected canonical state")
	}
}

func TestEscrowReservationSerializesIndependentConnections(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "race.db")
	first, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	const addr = "HMC-1111111111111111"
	svc := New(first)
	if _, _, err := svc.InitGenesis(ctx, addr); err != nil {
		t.Fatal(err)
	}
	preFundEscrow(t, ctx, first, addr, 10)
	// Open all handles before racing; test the admission transaction, not schema
	// migration performed by store.Open.
	var handles []*sql.DB
	for i := 0; i < 8; i++ {
		db, err := store.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		handles = append(handles, db)
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make(chan error, len(handles))
	for i, db := range handles {
		wg.Add(1)
		go func(i int, db *sql.DB) {
			defer wg.Done()
			<-start
			_, err := New(db).reserveFuzzEscrowIntent(ctx, reservationTestBody(fmt.Sprintf("race-%d", i), addr))
			results <- err
		}(i, db)
	}
	close(start)
	wg.Wait()
	close(results)
	accepted := 0
	for err := range results {
		if err == nil {
			accepted++
		} else if !errors.Is(err, ErrFuzzInsufficientBalance) {
			t.Errorf("unexpected admission error: %v", err)
		}
	}
	if accepted != 1 {
		t.Fatalf("accepted %d requests against one available budget", accepted)
	}
	if got := accountUnits(t, first, addr); got != 10*UnitsPerHMC {
		t.Fatalf("reservation debited canonical balance: %d", got)
	}
}

func TestEscrowReservationMissingLockFailsClosed(t *testing.T) {
	ctx := context.Background()
	const addr = "HMC-1111111111111111"
	svc, db := openChainDB(t, "missing-lock.db", addr)
	preFundEscrow(t, ctx, db, addr, 10)
	before := reservationRoot(t, svc)
	if _, err := db.Exec(`DELETE FROM local_fuzz_escrow_intent_lock`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.reserveFuzzEscrowIntent(ctx, reservationTestBody("missing-lock", addr)); err == nil {
		t.Fatal("admission accepted without serialization lock")
	}
	if err := svc.cancelFuzzEscrowIntent(ctx, "missing-lock"); err == nil {
		t.Fatal("cancel accepted without serialization lock")
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM local_fuzz_escrow_intents`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("failed admission wrote intent: %d %v", n, err)
	}
	if reservationRoot(t, svc) != before {
		t.Fatal("failed admission changed canonical state")
	}
}

// This exercises the actual byte-budget helper and committed-set applier, not
// network production or the future queue/cancel handshake. Padding an ignored
// legacy envelope member exercises the byte cap without an oversized campaign ID.
// This is not a v2 canonical decoder or producer test.
func TestEscrowReservationByteBudgetOmissionAndCancel(t *testing.T) {
	activateEconomyForTest(t)
	ctx := context.Background()
	const addr = "HMC-1111111111111111"
	hub, hdb := openChainDB(t, "budget-hub.db", addr)
	witness, wdb := openChainDB(t, "budget-witness.db", addr)
	preFundEscrow(t, ctx, hdb, addr, 50)
	preFundEscrow(t, ctx, wdb, addr, 50)
	if _, err := wdb.Exec(`UPDATE wallet SET address='HMC-3333333333333333', balance_units=0, balance_hmc=0 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	pending := reservationTestBody("pending", addr)
	if _, err := hub.reserveFuzzEscrowIntent(ctx, pending); err != nil {
		t.Fatal(err)
	}
	padded := func(body FuzzEscrowOpenBody) BlockTx {
		raw := mustRaw(t, body)
		raw = append(raw[:len(raw)-1], []byte(`,"fixture_padding":"`+strings.Repeat("p", 900<<10)+`"}`)...)
		return BlockTx{Kind: BlockTxFuzzEscrowOpen, Body: raw}
	}
	entries := []BlockTx{
		padded(reservationTestBody("a", addr)),
		padded(reservationTestBody("b", addr)),
		padded(pending),
	}
	for _, entry := range entries {
		size, err := encodedBlockTxSize(entry)
		if err != nil || size > maxEncodedBlockTxBytes {
			t.Fatalf("fixture violates envelope bound: %d %v", size, err)
		}
	}
	selected, err := truncateCommittedSetToBudget(entries)
	if err != nil || len(selected) != 2 {
		t.Fatalf("expected real byte-cap omission: selected=%d err=%v", len(selected), err)
	}
	raw, err := encodeCommittedSet(selected)
	if err != nil || len(raw) > maxCommittedSetBytes {
		t.Fatalf("selected set exceeds budget: %d %v", len(raw), err)
	}
	assertMatch := func(height uint64) {
		t.Helper()
		if reservationRoot(t, hub) != reservationRoot(t, witness) {
			t.Fatalf("root mismatch at height %d", height)
		}
		if got := accountUnits(t, hdb, addr); got != 30*UnitsPerHMC {
			t.Fatalf("omitted open was debited: %d", got)
		}
		for _, db := range []*sql.DB{hdb, wdb} {
			var n int
			if err := db.QueryRow(`SELECT COUNT(*) FROM fuzz_campaign_escrow WHERE campaign_id=?`, pending.CampaignID).Scan(&n); err != nil || n != 0 {
				t.Fatalf("omitted open created escrow: %d %v", n, err)
			}
		}
	}
	applyReservationBlock(t, hub, 5, selected)
	applyReservationBlock(t, witness, 5, selected)
	assertMatch(5)
	if err := hub.cancelFuzzEscrowIntent(ctx, pending.CampaignID); err != nil {
		t.Fatal(err)
	}
	assertMatch(5)
	for height := uint64(6); height <= 7; height++ {
		applyReservationEmptyBlock(t, hub, height)
		applyReservationEmptyBlock(t, witness, height)
		assertMatch(height)
	}
	var n int
	if err := hdb.QueryRow(`SELECT COUNT(*) FROM local_fuzz_escrow_reservations`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("cancel retained reservation: %d %v", n, err)
	}
}

// A local reservation is not a consensus lock. A committed competing open must
// apply identically on a node with that reservation and on a node without it.
func TestEscrowReservationCompetingCommittedSpend(t *testing.T) {
	activateEconomyForTest(t)
	ctx := context.Background()
	const addr = "HMC-1111111111111111"
	hub, hdb := openChainDB(t, "competing-hub.db", addr)
	witness, wdb := openChainDB(t, "competing-witness.db", addr)
	preFundEscrow(t, ctx, hdb, addr, 10)
	preFundEscrow(t, ctx, wdb, addr, 10)
	pending := reservationTestBody("pending", addr)
	identity, err := hub.reserveFuzzEscrowIntent(ctx, pending)
	if err != nil {
		t.Fatal(err)
	}
	competing := reservationTestBody("competing", addr)
	entries := []BlockTx{{Kind: BlockTxFuzzEscrowOpen, Body: mustRaw(t, competing)}}
	applyReservationBlock(t, hub, 5, entries)
	applyReservationBlock(t, witness, 5, entries)
	assertMatch := func() {
		t.Helper()
		if reservationRoot(t, hub) != reservationRoot(t, witness) {
			t.Fatal("local reservation affected committed competing spend")
		}
		for _, db := range []*sql.DB{hdb, wdb} {
			if got := accountUnits(t, db, addr); got != 0 {
				t.Fatalf("competing spend or cancel balance: %d", got)
			}
			var count int
			if err := db.QueryRow(`SELECT COUNT(*) FROM fuzz_campaign_escrow WHERE campaign_id='competing' AND status='open'`).Scan(&count); err != nil || count != 1 {
				t.Fatalf("competing escrow missing: %d %v", count, err)
			}
			if err := db.QueryRow(`SELECT COUNT(*) FROM fuzz_campaign_escrow WHERE campaign_id='pending'`).Scan(&count); err != nil || count != 0 {
				t.Fatalf("pending reservation became canonical: %d %v", count, err)
			}
		}
	}
	assertMatch()
	// An immutable retry acknowledges identity only, NOT inclusion, continued
	// funding, permission to dispatch, or a guarantee of eventual acceptance.
	if got, err := hub.reserveFuzzEscrowIntent(ctx, pending); err != nil || got != identity {
		t.Fatalf("identity retry: %s %v", got, err)
	}
	if _, err := hub.reserveFuzzEscrowIntent(ctx, reservationTestBody("new", addr)); !errors.Is(err, ErrFuzzInsufficientBalance) {
		t.Fatalf("over-reserved account admitted new work: %v", err)
	}
	if err := hub.cancelFuzzEscrowIntent(ctx, pending.CampaignID); err != nil {
		t.Fatal(err)
	}
	assertMatch()
	if _, err := hub.reserveFuzzEscrowIntent(ctx, reservationTestBody("after-cancel", addr)); !errors.Is(err, ErrFuzzInsufficientBalance) {
		t.Fatalf("cancel manufactured spendable balance: %v", err)
	}
	applyReservationEmptyBlock(t, hub, 6)
	applyReservationEmptyBlock(t, witness, 6)
	assertMatch()
}

func TestEscrowReservationPartialInsertRollsBack(t *testing.T) {
	ctx := context.Background()
	const owner = "HMC-aaaaaaaaaaaaaaaa"
	svc, db := openChainDB(t, "insert-failure.db", owner)
	setAccountUnits(t, db, DevFeeAddress, 10*UnitsPerHMC)
	if _, err := db.Exec(`INSERT INTO orders_prepaid(address,balance_units,updated_at) VALUES(?,?,1)`, owner, 10*UnitsPerHMC); err != nil {
		t.Fatal(err)
	}
	// Force failure on the second resource after the intent and first resource
	// were inserted. Atomic admission must retain neither partial row.
	if _, err := db.Exec(`CREATE TRIGGER fail_prepaid_reservation BEFORE INSERT ON local_fuzz_escrow_reservations WHEN NEW.resource_kind='prepaid' BEGIN SELECT RAISE(ABORT,'test injected prepaid insert failure'); END`); err != nil {
		t.Fatal(err)
	}
	body := reservationTestBody("atomic", DevFeeAddress)
	body.PayerAddress, body.DebitWallet = owner, false
	before := reservationRoot(t, svc)
	if _, err := svc.reserveFuzzEscrowIntent(ctx, body); err == nil {
		t.Fatal("injected insert failure accepted")
	}
	for _, table := range []string{"local_fuzz_escrow_intents", "local_fuzz_escrow_reservations"} {
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("partial %s survived: %d %v", table, count, err)
		}
	}
	if reservationRoot(t, svc) != before {
		t.Fatal("failed admission changed canonical root")
	}
	if _, err := db.Exec(`DROP TRIGGER fail_prepaid_reservation`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.reserveFuzzEscrowIntent(ctx, body); err != nil {
		t.Fatalf("failed admission poisoned retry: %v", err)
	}
}

// Back up a live WAL database through SQLite, not by copying only the .db file.
// Restore into a separate store and prove the snapshot retains local admission
// state without resurrecting a cancellation or inventing a canonical debit.
func TestEscrowReservationSnapshotRestore(t *testing.T) {
	ctx := context.Background()
	const addr = "HMC-1111111111111111"
	svc, db := openChainDB(t, "snapshot-source.db", addr)
	preFundEscrow(t, ctx, db, addr, 20)
	pending := reservationTestBody("pending-snapshot", addr)
	cancelled := reservationTestBody("cancelled-snapshot", addr)
	identity, err := svc.reserveFuzzEscrowIntent(ctx, pending)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.reserveFuzzEscrowIntent(ctx, cancelled); err != nil {
		t.Fatal(err)
	}
	if err := svc.cancelFuzzEscrowIntent(ctx, cancelled.CampaignID); err != nil {
		t.Fatal(err)
	}
	before := reservationRoot(t, svc)
	snapshot := filepath.Join(t.TempDir(), "snapshot.db")
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, snapshot); err != nil {
		t.Fatal(err)
	}
	// Advance the source after the snapshot. Restore must reflect the snapshot,
	// not a later cancellation or any accidental use of the source connection.
	if err := svc.cancelFuzzEscrowIntent(ctx, pending.CampaignID); err != nil {
		t.Fatal(err)
	}
	restoredDB, err := store.Open(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	defer restoredDB.Close()
	restored := New(restoredDB)
	var integrity string
	if err := restoredDB.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("restored integrity: %q %v", integrity, err)
	}
	if reservationRoot(t, restored) != before {
		t.Fatal("restored canonical root differs from backup")
	}
	if got, err := restored.reserveFuzzEscrowIntent(ctx, pending); err != nil || got != identity {
		t.Fatalf("pending identity lost in restore: %s %v", got, err)
	}
	if _, err := restored.reserveFuzzEscrowIntent(ctx, cancelled); !errors.Is(err, errEscrowIntentTerminal) {
		t.Fatalf("cancelled intent resurrected after restore: %v", err)
	}
	// Snapshot has 20 units and one active 10-unit reservation: one more fits,
	// but a second does not. This tests the restored reservation, not just JSON.
	if _, err := restored.reserveFuzzEscrowIntent(ctx, reservationTestBody("fits", addr)); err != nil {
		t.Fatal(err)
	}
	if _, err := restored.reserveFuzzEscrowIntent(ctx, reservationTestBody("does-not-fit", addr)); !errors.Is(err, ErrFuzzInsufficientBalance) {
		t.Fatalf("restored reservation availability wrong: %v", err)
	}
	if reservationRoot(t, restored) != before {
		t.Fatal("restore/retry altered canonical state")
	}
	var sourceState string
	if err := db.QueryRowContext(ctx, `SELECT state FROM local_fuzz_escrow_intents WHERE campaign_id=?`, pending.CampaignID).Scan(&sourceState); err != nil || sourceState != "cancelled" {
		t.Fatalf("restore changed source: %s %v", sourceState, err)
	}
}

func TestEscrowReservationCompetingSignedTransfer(t *testing.T) {
	activateEconomyForTest(t)
	ctx := context.Background()
	// Public, deterministic test fixtures only; never used for real accounts.
	senderKey := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	receiverSeed := make([]byte, ed25519.SeedSize)
	receiverSeed[0] = 1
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
	hub, hdb := openChainDB(t, "signed-hub.db", sender)
	witness, wdb := openChainDB(t, "signed-witness.db", sender)
	preFundEscrow(t, ctx, hdb, sender, 10)
	preFundEscrow(t, ctx, wdb, sender, 10)
	if _, err := wdb.Exec(`UPDATE wallet SET address='HMC-3333333333333333',balance_units=0,balance_hmc=0 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	pending := reservationTestBody("pending-signed-conflict", sender)
	if _, err := hub.reserveFuzzEscrowIntent(ctx, pending); err != nil {
		t.Fatal(err)
	}
	const height = uint64(5)
	const timestamp = int64(1_700_000_000) + int64(height)
	amount := uint64(10*UnitsPerHMC) - DefaultTransferMinFee
	transfer := signTransfer(t, TransferTx{
		TxType: "transfer_v1", From: sender, To: receiver, AmountUnits: amount,
		FeeUnits: DefaultTransferMinFee, Nonce: 0, TimestampUnix: timestamp, PubKeyEd25519: pub,
	}, senderKey)
	transferHash, err := transfer.HashHex()
	if err != nil {
		t.Fatal(err)
	}
	entries := []BlockTx{{Kind: BlockTxTransfer, Body: mustRaw(t, transfer)}}
	applyReservationBlock(t, hub, height, entries)
	applyReservationBlock(t, witness, height, entries)
	assertMatch := func() {
		t.Helper()
		if reservationRoot(t, hub) != reservationRoot(t, witness) {
			t.Fatal("signed transfer diverged because of local reservation")
		}
		for _, db := range []*sql.DB{hdb, wdb} {
			if got := accountUnits(t, db, sender); got != 0 {
				t.Fatalf("sender balance=%d", got)
			}
			if got := accountUnits(t, db, receiver); got != amount {
				t.Fatalf("receiver balance=%d want=%d", got, amount)
			}
			var status string
			var nonce uint64
			if err := db.QueryRow(`SELECT status FROM tx_history WHERE tx_hash=?`, transferHash).Scan(&status); err != nil || status != "included" {
				t.Fatalf("transfer not included: %s %v", status, err)
			}
			if err := db.QueryRow(`SELECT next_nonce FROM accounts WHERE address=?`, sender).Scan(&nonce); err != nil || nonce != 1 {
				t.Fatalf("nonce=%d err=%v", nonce, err)
			}
			var count int
			if err := db.QueryRow(`SELECT COUNT(*) FROM fuzz_campaign_escrow WHERE campaign_id=?`, pending.CampaignID).Scan(&count); err != nil || count != 0 {
				t.Fatalf("reservation became escrow: %d %v", count, err)
			}
		}
	}
	assertMatch()
	if err := hub.cancelFuzzEscrowIntent(ctx, pending.CampaignID); err != nil {
		t.Fatal(err)
	}
	assertMatch()
	// An already-included signed transfer cannot spend the nonce again.
	applyReservationBlock(t, hub, 6, entries)
	applyReservationBlock(t, witness, 6, entries)
	assertMatch()
	if _, err := hub.reserveFuzzEscrowIntent(ctx, reservationTestBody("after-signed-spend", sender)); !errors.Is(err, ErrFuzzInsufficientBalance) {
		t.Fatalf("cancel recreated transferred funds: %v", err)
	}
}
