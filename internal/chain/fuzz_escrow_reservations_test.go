package chain

import (
	"context"
	"database/sql"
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
	return FuzzEscrowOpenBody{CampaignID: id, DebitAddress: addr, DebitWallet: true, DebitUnits: 10 * UnitsPerHMC, BudgetUnits: 10 * UnitsPerHMC, RunsPoolUnits: 2 * UnitsPerHMC, BountyPoolUnits: 8 * UnitsPerHMC, BudgetRuns: 100, PerRunUnits: 2 * UnitsPerHMC / 100, EscrowSplit: "20_80", CreatedAt: 1700000000}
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
	changed.CreatedAt++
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
// network production or the future queue/cancel handshake. Padded campaign IDs
// make valid existing envelopes large without changing consensus constants.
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
	pending := reservationTestBody("pending-"+strings.Repeat("p", 900<<10), addr)
	if _, err := hub.reserveFuzzEscrowIntent(ctx, pending); err != nil {
		t.Fatal(err)
	}
	entries := []BlockTx{
		{Kind: BlockTxFuzzEscrowOpen, Body: mustRaw(t, reservationTestBody("a-"+strings.Repeat("a", 900<<10), addr))},
		{Kind: BlockTxFuzzEscrowOpen, Body: mustRaw(t, reservationTestBody("b-"+strings.Repeat("b", 900<<10), addr))},
		{Kind: BlockTxFuzzEscrowOpen, Body: mustRaw(t, pending)},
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
