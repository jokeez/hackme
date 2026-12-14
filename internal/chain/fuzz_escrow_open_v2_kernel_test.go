package chain

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sync/atomic"
	"testing"

	"modernc.org/sqlite"
)

func runEscrowV2Kernel(t *testing.T, s *Service, height uint64, body escrowOpenV2Body) escrowOpenV2Result {
	t.Helper()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	result, err := s.applyFuzzEscrowOpenV2Kernel(context.Background(), tx, height, 1700000000+int64(height), body)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return result
}

// Compare the full canonical tables excluded from account state_root, too.
func escrowV2CanonicalSnapshot(t *testing.T, s *Service) string {
	t.Helper()
	snapshot := []any{reservationRoot(t, s)}
	for _, query := range []string{
		`SELECT * FROM fuzz_campaign_escrow ORDER BY campaign_id`,
		`SELECT * FROM fuzz_escrow_open_receipts ORDER BY operation_id`,
		`SELECT * FROM sup_tx_history ORDER BY tx_hash`,
	} {
		rows, err := s.db.Query(query)
		if err != nil {
			t.Fatal(err)
		}
		columns, err := rows.Columns()
		if err != nil {
			rows.Close()
			t.Fatal(err)
		}
		var data [][]any
		for rows.Next() {
			values := make([]any, len(columns))
			pointers := make([]any, len(columns))
			for i := range values {
				pointers[i] = &values[i]
			}
			if err := rows.Scan(pointers...); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			data = append(data, values)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		rows.Close()
		snapshot = append(snapshot, data)
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestEscrowV2KernelCanonicalOnlyAndImmutableReceipt(t *testing.T) {
	ctx := context.Background()
	const owner = "HMC-aaaaaaaaaaaaaaaa"
	hub, hdb := openChainDB(t, "v2-hub.db", owner)
	witness, wdb := openChainDB(t, "v2-witness.db", owner)
	for i, db := range []*sql.DB{hdb, wdb} {
		setAccountUnits(t, db, DevFeeAddress, 20*UnitsPerHMC)
		if _, err := db.Exec(`INSERT INTO orders_prepaid(address,balance_units,updated_at) VALUES(?,?,1)`, owner, uint64(i)*10*UnitsPerHMC); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`UPDATE wallet SET balance_units=?,balance_hmc=0 WHERE id=1`, i); err != nil {
			t.Fatal(err)
		}
	}
	body := escrowOpenV2Body{OperationID: "op-1", Open: escrowV2TermsFromLegacy(reservationTestBody("v2-campaign", DevFeeAddress))}
	body.Open.PayerAddress = owner
	body.Open.FeeAsset = FeeAssetHMC
	body.Open.FeeBurnUnits, body.Open.FeePlatformUnits = UnitsPerHMC, UnitsPerHMC
	body.Open.DebitUnits += 2 * UnitsPerHMC
	for _, svc := range []*Service{hub, witness} {
		if got := runEscrowV2Kernel(t, svc, 5, body); got.Outcome != "accepted" || got.Replay {
			t.Fatalf("open=%+v", got)
		}
	}
	before := escrowV2CanonicalSnapshot(t, hub)
	if before != escrowV2CanonicalSnapshot(t, witness) {
		t.Fatal("local prepaid/wallet affected canonical outcome")
	}
	for i, db := range []*sql.DB{hdb, wdb} {
		if got := accountUnits(t, db, DevFeeAddress); got != 9*UnitsPerHMC {
			t.Fatalf("custody after debit and platform return=%d", got)
		}
		var prepaid, wallet uint64
		if err := db.QueryRow(`SELECT balance_units FROM orders_prepaid WHERE address=?`, owner).Scan(&prepaid); err != nil || prepaid != uint64(uint64(i)*10*UnitsPerHMC) {
			t.Fatalf("local prepaid mutated: %d %v", prepaid, err)
		}
		if err := db.QueryRow(`SELECT balance_units FROM wallet WHERE id=1`).Scan(&wallet); err != nil || wallet != uint64(i) {
			t.Fatalf("wallet mutated: %d %v", wallet, err)
		}
	}
	for _, svc := range []*Service{hub, witness} {
		replay := runEscrowV2Kernel(t, svc, 6, body)
		if replay.Outcome != "accepted" || !replay.Replay || replay.BlockIndex != 5 {
			t.Fatalf("replay=%+v", replay)
		}
		changed := body
		changed.Open.DebitUnits++
		if result := runEscrowV2Kernel(t, svc, 7, changed); result.Outcome != "operation_conflict" {
			t.Fatalf("changed body=%+v", result)
		}
		if escrowV2CanonicalSnapshot(t, svc) != before {
			t.Fatal("retry mutated canonical rows")
		}
		second := body
		second.OperationID = "op-2"
		if result := runEscrowV2Kernel(t, svc, 8, second); result.Outcome != "campaign_conflict" {
			t.Fatalf("campaign conflict=%+v", result)
		}
		// Even legacy deletion of an escrow cannot erase its receipt tombstone.
		if _, err := svc.db.ExecContext(ctx, `DELETE FROM fuzz_campaign_escrow WHERE campaign_id=?`, body.Open.CampaignID); err != nil {
			t.Fatal(err)
		}
		second.OperationID = "op-3"
		if result := runEscrowV2Kernel(t, svc, 9, second); result.Outcome != "campaign_conflict" {
			t.Fatalf("deleted escrow reopened=%+v", result)
		}
	}
	if escrowV2CanonicalSnapshot(t, hub) != escrowV2CanonicalSnapshot(t, witness) {
		t.Fatal("conflict receipt divergence")
	}
}

func TestEscrowV2KernelRejectionIsTerminal(t *testing.T) {
	const addr = "HMC-1111111111111111"
	svc, db := openChainDB(t, "v2-reject.db", addr)
	setAccountUnits(t, db, addr, 0)
	body := escrowOpenV2Body{OperationID: "underfunded", Open: escrowV2TermsFromLegacy(reservationTestBody("underfunded", addr))}
	if result := runEscrowV2Kernel(t, svc, 5, body); result.Outcome != "insufficient_balance" {
		t.Fatalf("reject=%+v", result)
	}
	setAccountUnits(t, db, addr, 20*UnitsPerHMC)
	before := escrowV2CanonicalSnapshot(t, svc)
	if result := runEscrowV2Kernel(t, svc, 6, body); result.Outcome != "insufficient_balance" || !result.Replay || result.BlockIndex != 5 {
		t.Fatalf("terminal rejection changed=%+v", result)
	}
	if escrowV2CanonicalSnapshot(t, svc) != before {
		t.Fatal("rejected replay spent newly available funds")
	}
}

func TestEscrowV2KernelLateRejectRollsBackDebit(t *testing.T) {
	const addr = "HMC-1111111111111111"
	svc, db := openChainDB(t, "v2-overflow.db", addr)
	setAccountUnits(t, db, addr, 20*UnitsPerHMC)
	setAccountUnits(t, db, DevFeeAddress, math.MaxInt64)
	body := escrowOpenV2Body{OperationID: "overflow", Open: escrowV2TermsFromLegacy(reservationTestBody("overflow", addr))}
	body.Open.FeeAsset = FeeAssetHMC
	body.Open.FeePlatformUnits = 1
	body.Open.DebitUnits++
	before := reservationRoot(t, svc)
	if result := runEscrowV2Kernel(t, svc, 5, body); result.Outcome != "platform_balance_overflow" {
		t.Fatalf("overflow=%+v", result)
	}
	if reservationRoot(t, svc) != before {
		t.Fatal("late business reject left partial canonical debit")
	}
	if got := accountUnits(t, db, addr); got != 20*UnitsPerHMC {
		t.Fatalf("debit leaked=%d", got)
	}
}

func TestEscrowV2KernelStorageFailureAndOuterRollback(t *testing.T) {
	for _, fault := range []string{"escrow", "receipt", "outer-rollback"} {
		t.Run(fault, func(t *testing.T) {
			const addr = "HMC-1111111111111111"
			svc, db := openChainDB(t, "v2-fault.db", addr)
			setAccountUnits(t, db, addr, 20*UnitsPerHMC)
			body := escrowOpenV2Body{OperationID: "fault", Open: escrowV2TermsFromLegacy(reservationTestBody("fault", addr))}
			body.Open.FeeAsset = FeeAssetHMC
			body.Open.FeeBurnUnits, body.Open.FeePlatformUnits = 1, 1
			body.Open.DebitUnits += 2
			if fault != "outer-rollback" {
				table := "fuzz_campaign_escrow"
				if fault == "receipt" {
					table = "fuzz_escrow_open_receipts"
				}
				if _, err := db.Exec(fmt.Sprintf(`CREATE TRIGGER injected_failure BEFORE INSERT ON %s BEGIN SELECT RAISE(ABORT,'injected failure'); END`, table)); err != nil {
					t.Fatal(err)
				}
			}
			before := escrowV2CanonicalSnapshot(t, svc)
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			result, err := svc.applyFuzzEscrowOpenV2Kernel(context.Background(), tx, 5, 1700000005, body)
			if fault == "outer-rollback" {
				if err != nil || result.Outcome != "accepted" {
					t.Fatalf("kernel=%+v %v", result, err)
				}
				if err := tx.Rollback(); err != nil {
					t.Fatal(err)
				}
			} else {
				if err == nil {
					t.Fatal("storage failure was treated as a business outcome")
				}
				// Even an erroneous caller committing after the error must not retain the
				// kernel's partial account/fee/escrow/receipt writes.
				if err := tx.Commit(); err != nil {
					t.Fatal(err)
				}
			}
			if escrowV2CanonicalSnapshot(t, svc) != before {
				t.Fatal("fault/outer rollback retained partial writes")
			}
		})
	}
}

var escrowV2CancelFunctionID atomic.Uint64

func TestEscrowV2KernelCancelledReceiptRollsBack(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	function := fmt.Sprintf("escrow_v2_cancel_%d", escrowV2CancelFunctionID.Add(1))
	if err := sqlite.RegisterScalarFunction(function, 0, func(_ *sqlite.FunctionContext, _ []driver.Value) (driver.Value, error) {
		cancel()
		return nil, errors.New("injected receipt cancellation")
	}); err != nil {
		t.Fatal(err)
	}
	const addr = "HMC-1111111111111111"
	svc, db := openChainDB(t, "v2-cancelled-receipt.db", addr)
	setAccountUnits(t, db, addr, 20*UnitsPerHMC)
	if _, err := db.Exec(fmt.Sprintf(`CREATE TRIGGER cancel_receipt BEFORE INSERT ON fuzz_escrow_open_receipts BEGIN SELECT %s(); END`, function)); err != nil {
		t.Fatal(err)
	}
	before := escrowV2CanonicalSnapshot(t, svc)
	// Deliberately do not bind the transaction to ctx: only the kernel request
	// is cancelled, so database/sql cannot clean up the outer transaction for us.
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	_, err = svc.applyFuzzEscrowOpenV2Kernel(ctx, tx, 5, 1700000005, escrowOpenV2Body{
		OperationID: "cancelled-receipt", Open: escrowV2TermsFromLegacy(reservationTestBody("cancelled-receipt", addr)),
	})
	if err == nil || !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf("expected cancelled receipt storage error, got %v (context %v)", err, ctx.Err())
	}
	// Defensive guarantee, not permission for production callers to commit on
	// error: the failed kernel must leave no partial writes even if they do.
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if escrowV2CanonicalSnapshot(t, svc) != before {
		t.Fatal("cancelled receipt retained partial canonical writes")
	}
}

func TestEscrowV2KernelSUPDeterminism(t *testing.T) {
	const addr = "HMC-1111111111111111"
	hub, hdb := openChainDB(t, "sup-v2-hub.db", addr)
	witness, wdb := openChainDB(t, "sup-v2-witness.db", addr)
	body := escrowOpenV2Body{OperationID: "sup-fee", Open: escrowV2TermsFromLegacy(reservationTestBody("sup-fee", addr))}
	body.Open.FeeAsset = FeeAssetSUP
	body.Open.FeeBurnUnits = 1
	body.Open.FeeSUPUnits = SUPFeeRateToHMCFee
	for _, db := range []*sql.DB{hdb, wdb} {
		setAccountUnits(t, db, addr, 10*UnitsPerHMC)
		if _, err := db.Exec(`UPDATE accounts SET balance_sup_units=? WHERE address=?`, body.Open.FeeSUPUnits, addr); err != nil {
			t.Fatal(err)
		}
	}
	for _, svc := range []*Service{hub, witness} {
		if result := runEscrowV2Kernel(t, svc, 5, body); result.Outcome != "accepted" {
			t.Fatalf("SUP=%+v", result)
		}
	}
	if escrowV2CanonicalSnapshot(t, hub) != escrowV2CanonicalSnapshot(t, witness) {
		t.Fatal("SUP history/counters/receipts diverged")
	}
	var balance uint64
	if err := hdb.QueryRow(`SELECT balance_sup_units FROM accounts WHERE address=?`, addr).Scan(&balance); err != nil || balance != 0 {
		t.Fatalf("SUP balance=%d %v", balance, err)
	}
}

func TestEscrowV2KernelMalformedContextIsHardError(t *testing.T) {
	svc, db := openChainDB(t, "bad-context.db", "HMC-1111111111111111")
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	_, err = svc.applyFuzzEscrowOpenV2Kernel(context.Background(), tx, 0, 1, escrowOpenV2Body{})
	if err == nil || errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("context error=%v", err)
	}
}

func TestEscrowV2KernelValidationMatrix(t *testing.T) {
	const addr = "HMC-1111111111111111"
	for _, tc := range []struct {
		name, outcome string
		change        func(*escrowOpenV2Body, *Service, *sql.DB)
	}{
		{"malformed-id", "malformed_operation_id", func(b *escrowOpenV2Body, _ *Service, _ *sql.DB) { b.OperationID = " " }},
		{"fee-case", "invalid_fee_asset", func(b *escrowOpenV2Body, _ *Service, _ *sql.DB) { b.Open.FeeAsset = "hmc" }},
		{"split", "invalid_split", func(b *escrowOpenV2Body, _ *Service, _ *sql.DB) { b.Open.EscrowSplit = "unknown" }},
		{"amount", "amount_mismatch", func(b *escrowOpenV2Body, _ *Service, _ *sql.DB) { b.Open.DebitUnits++ }},
		{"signed-range", "amount_out_of_range", func(b *escrowOpenV2Body, _ *Service, _ *sql.DB) {
			b.Open.BudgetUnits = uint64(math.MaxInt64) + 1
			b.Open.DebitUnits = b.Open.BudgetUnits
			b.Open.RunsPoolUnits = 0
			b.Open.BountyPoolUnits = b.Open.BudgetUnits
			b.Open.PerRunUnits = 0
		}},
		{"missing-sup", "insufficient_sup_fee", func(b *escrowOpenV2Body, _ *Service, _ *sql.DB) {
			b.Open.FeeAsset = FeeAssetSUP
			b.Open.FeeBurnUnits = 1
			b.Open.FeeSUPUnits = SUPFeeRateToHMCFee
		}},
		{"burn-overflow", "counter_overflow", func(b *escrowOpenV2Body, s *Service, db *sql.DB) {
			b.Open.FeeAsset = FeeAssetHMC
			b.Open.FeeBurnUnits = 1
			b.Open.DebitUnits++
			if err := s.upsertMetaUint(context.Background(), db, metaTotalBurnedUnits, math.MaxUint64); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, db := openChainDB(t, "validation.db", addr)
			setAccountUnits(t, db, addr, 20*UnitsPerHMC)
			body := escrowOpenV2Body{OperationID: "validation", Open: escrowV2TermsFromLegacy(reservationTestBody("validation", addr))}
			tc.change(&body, svc, db)
			before := reservationRoot(t, svc)
			result := runEscrowV2Kernel(t, svc, 5, body)
			if result.Outcome != tc.outcome {
				t.Fatalf("outcome=%+v want=%s", result, tc.outcome)
			}
			if reservationRoot(t, svc) != before {
				t.Fatal("validation rejection changed canonical root")
			}
			var n int
			if err := db.QueryRow(`SELECT COUNT(*) FROM fuzz_campaign_escrow WHERE campaign_id='validation'`).Scan(&n); err != nil || n != 0 {
				t.Fatalf("rejected escrow exists: %d %v", n, err)
			}
			if body.OperationID != " " {
				result = runEscrowV2Kernel(t, svc, 6, body)
				if !result.Replay || result.Outcome != tc.outcome {
					t.Fatalf("rejection not durable: %+v", result)
				}
			}
		})
	}
}
