package chain

import (
	"context"
	"path/filepath"
	"testing"

	"hackme/internal/fuzzescrow"
	"hackme/internal/nodecrypto"
	"hackme/internal/store"
)

func openSignedChainDB(t *testing.T, name string) (*Service, *nodecrypto.Signer) {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	signer, err := nodecrypto.LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	svc := NewWithSigner(db, signer)
	if _, _, err := svc.InitGenesis(context.Background(), signer.Address()); err != nil {
		t.Fatal(err)
	}
	return svc, signer
}

func TestSelfFundedEscrowDebitsCoveringLongAndRefundsStoredDebit(t *testing.T) {
	setV2HeightForTest(t, "1")
	svc, signer := openSignedChainDB(t, "self-fund-long.db")
	ctx := context.Background()
	short := signer.Address()
	long := signer.LongAddress()
	if long == short || !IsLongAddress(long) {
		t.Fatalf("signer long %q short %q", long, short)
	}
	db := svc.db
	if _, err := db.Exec(`UPDATE wallet SET balance_units=0, balance_hmc=0 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	setAccountUnits(t, db, short, 0)
	setAccountUnits(t, db, long, 40*UnitsPerHMC)

	row, err := svc.OpenFuzzEscrow(ctx, "long-self-fund", 10, 100)
	if err != nil {
		t.Fatal(err)
	}
	if row.PayerAddress != "" {
		t.Fatalf("self-funded payer %q", row.PayerAddress)
	}
	var debit string
	if err := db.QueryRow(`SELECT COALESCE(debit_address,'') FROM fuzz_campaign_escrow WHERE campaign_id=?`, "long-self-fund").Scan(&debit); err != nil {
		t.Fatal(err)
	}
	if debit != long {
		t.Fatalf("debit %q want covering long %q", debit, long)
	}
	if accountUnits(t, db, short) != 0 {
		t.Fatal("short account moved on a long debit")
	}
	if primaryWalletUnits(t, db) != 0 {
		t.Fatal("short wallet row moved on a long debit")
	}
	if accountUnits(t, db, long) >= 40*UnitsPerHMC {
		t.Fatal("long account was not debited")
	}

	locked := accountUnits(t, db, long)
	if _, err := svc.FinalizeFuzzEscrow(ctx, "long-self-fund"); err != nil {
		t.Fatal(err)
	}
	if accountUnits(t, db, short) != 0 || primaryWalletUnits(t, db) != 0 {
		t.Fatal("close refund merged into the short account")
	}
	if accountUnits(t, db, long) <= locked {
		t.Fatalf("close did not refund the stored long debit: before=%d after=%d", locked, accountUnits(t, db, long))
	}
	refunded := accountUnits(t, db, long)

	re, err := svc.ReopenFuzzEscrowForSettleDrain(ctx, "long-self-fund")
	if err != nil {
		t.Fatal(err)
	}
	if re.Status != "open" {
		t.Fatalf("reopen status %q", re.Status)
	}
	if accountUnits(t, db, short) != 0 || primaryWalletUnits(t, db) != 0 {
		t.Fatal("reopen spent the distinct short account")
	}
	if accountUnits(t, db, long) >= refunded {
		t.Fatal("reopen did not re-lock the stored long debit")
	}
}

func TestSelfFundedEscrowKeepsShortWhenLongDoesNotCover(t *testing.T) {
	setV2HeightForTest(t, "1")
	svc, signer := openSignedChainDB(t, "self-fund-short.db")
	ctx := context.Background()
	short := signer.Address()
	long := signer.LongAddress()
	db := svc.db
	setAccountUnits(t, db, short, 40*UnitsPerHMC)
	if _, err := db.Exec(`UPDATE wallet SET balance_units=?, balance_hmc=? WHERE id=1`, 40*UnitsPerHMC, 40.0); err != nil {
		t.Fatal(err)
	}
	setAccountUnits(t, db, long, 1)

	if _, err := svc.OpenFuzzEscrow(ctx, "short-self-fund", 10, 100); err != nil {
		t.Fatal(err)
	}
	var debit string
	if err := db.QueryRow(`SELECT COALESCE(debit_address,'') FROM fuzz_campaign_escrow WHERE campaign_id=?`, "short-self-fund").Scan(&debit); err != nil {
		t.Fatal(err)
	}
	if debit != short {
		t.Fatalf("debit %q want short %q when long cannot cover", debit, short)
	}
	if accountUnits(t, db, long) != 1 {
		t.Fatal("uncovering long balance was spent or merged")
	}
}

func TestBuildEscrowOpenV2SelfFundPrefersCoveringLong(t *testing.T) {
	setV2HeightForTest(t, "1")
	svc, signer := openSignedChainDB(t, "self-fund-v2.db")
	ctx := context.Background()
	short := signer.Address()
	long := signer.LongAddress()
	db := svc.db
	if _, err := db.Exec(`UPDATE wallet SET balance_units=0, balance_hmc=0 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	setAccountUnits(t, db, short, 0)
	setAccountUnits(t, db, long, 40*UnitsPerHMC)

	body, owner, err := svc.BuildEscrowOpenV2FromPrice(ctx, "v2-long-self", "", 10, 100, fuzzescrow.EscrowSplit2080, FeeAssetHMC)
	if err != nil {
		t.Fatal(err)
	}
	if body.Open.DebitAddress != long || owner != long {
		t.Fatalf("v2 debit %q owner %q want long %q", body.Open.DebitAddress, owner, long)
	}
	if body.Open.PayerAddress != "" {
		t.Fatalf("self-funded payer %q", body.Open.PayerAddress)
	}
	forged := short + "ffffffffffffffffffffffffffffffffffffffffffffffff"
	if forged == long || len(forged) != len(long) {
		t.Fatalf("forged prefix %q", forged)
	}
	if body.Open.DebitAddress == forged {
		t.Fatal("debit used a prefix-only long form")
	}

	tenant, tenantOwner, err := svc.BuildEscrowOpenV2FromPrice(ctx, "v2-tenant", long, 10, 100, fuzzescrow.EscrowSplit2080, FeeAssetHMC)
	if err != nil {
		t.Fatal(err)
	}
	if tenant.Open.DebitAddress != DevFeeAddress {
		t.Fatalf("tenant debit %q", tenant.Open.DebitAddress)
	}
	if tenantOwner != OrdersPrepaidNormalizeAddr(long) {
		t.Fatalf("tenant prepaid owner %q", tenantOwner)
	}
}

func TestSelfFundedEscrowIgnoresLongBeforeActivation(t *testing.T) {
	setV2HeightForTest(t, "550000")
	svc, signer := openSignedChainDB(t, "self-fund-prev2.db")
	ctx := context.Background()
	short := signer.Address()
	long := signer.LongAddress()
	db := svc.db
	setAccountUnits(t, db, short, 40*UnitsPerHMC)
	if _, err := db.Exec(`UPDATE wallet SET balance_units=?, balance_hmc=? WHERE id=1`, 40*UnitsPerHMC, 40.0); err != nil {
		t.Fatal(err)
	}
	setAccountUnits(t, db, long, 40*UnitsPerHMC)

	if _, err := svc.OpenFuzzEscrow(ctx, "prev2-self-fund", 10, 100); err != nil {
		t.Fatal(err)
	}
	var debit string
	if err := db.QueryRow(`SELECT COALESCE(debit_address,'') FROM fuzz_campaign_escrow WHERE campaign_id=?`, "prev2-self-fund").Scan(&debit); err != nil {
		t.Fatal(err)
	}
	if debit != short {
		t.Fatalf("pre-v2 debit %q want short %q", debit, short)
	}
	if accountUnits(t, db, long) != 40*UnitsPerHMC {
		t.Fatal("pre-v2 open spent the long account")
	}
}
