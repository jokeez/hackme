package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"testing"

	"hackme/internal/chain"
)

func TestOrdersPoolEscrowLongPayerV2ClaimAndRetry(t *testing.T) {
	activateEscrowV2ClientForTest(t)
	t.Setenv("HACKME_ECONOMICS_V2_ACTIVATION_HEIGHT", "1")
	chain.ResetEconomicsV2ActivationHeightForTest()
	t.Cleanup(chain.ResetEconomicsV2ActivationHeightForTest)

	f := newPoolEscrowFixture(t)
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HACKME_REPO_ROOT", wd)
	ctx := context.Background()
	if err := f.a.ensureOrdersPoolEscrowTable(ctx); err != nil {
		t.Fatal(err)
	}
	if !f.a.escrowV2OpenRequired(ctx) {
		t.Fatal("test hub must require escrow open v2")
	}

	hubShort := f.a.signer.Address()
	hubLong := f.a.signer.LongAddress()
	payerLong := f.owner.LongAddress()
	payerShort := f.owner.Address()
	if !chain.IsLongAddress(hubLong) || !chain.IsLongAddress(payerLong) {
		t.Fatalf("long forms hub=%q payer=%q", hubLong, payerLong)
	}

	// Local spendable and the short hub account stay below the order price.
	// The covering long hub account holds the debit. Balances are not added.
	low := chain.HMCToUnits(0.15)
	cover := chain.HMCToUnits(40)
	if _, err := f.a.db.Exec(`UPDATE wallet SET balance_hmc=0.15, balance_units=? WHERE id=1`, low); err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.db.Exec(`INSERT INTO accounts (address, balance_units, next_nonce, updated_at) VALUES (?, ?, 0, 1)
		ON CONFLICT(address) DO UPDATE SET balance_units=excluded.balance_units`, hubShort, low); err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.db.Exec(`INSERT INTO accounts (address, balance_units, next_nonce, updated_at) VALUES (?, ?, 0, 1)
		ON CONFLICT(address) DO UPDATE SET balance_units=excluded.balance_units`, hubLong, cover); err != nil {
		t.Fatal(err)
	}

	camp := "campaign-pool-long-v2"
	tx := poolEscrowHash(71)
	f.putTransfer(tx, "included", payerLong, hubLong, 20, ordersPoolEscrowMemoPrefix+camp)

	rec := f.postOwner(camp, tx, payerLong, f.owner, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("long-only v2 claim: %d %s", rec.Code, rec.Body.String())
	}
	var created map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created["ok"] != true {
		t.Fatalf("claim body %#v", created)
	}
	if created["pending"] != true {
		t.Fatalf("v2 claim must stay pending until inclusion: %#v", created)
	}

	var ownerRef, status, debit string
	if err := f.a.db.QueryRow(`SELECT owner_ref, status FROM fuzz_campaigns WHERE id=?`, camp).Scan(&ownerRef, &status); err != nil {
		t.Fatal(err)
	}
	if ownerRef != payerLong {
		t.Fatalf("campaign owner_ref %q want exact long payer %q", ownerRef, payerLong)
	}
	if status != escrowV2CampaignPending {
		t.Fatalf("campaign status %q", status)
	}
	if err := f.a.db.QueryRow(`SELECT owner_address FROM local_fuzz_escrow_pending_owners WHERE campaign_id=?`, camp).Scan(&debit); err != nil {
		t.Fatal(err)
	}
	if debit != hubLong {
		t.Fatalf("pending debit owner %q want hub long %q", debit, hubLong)
	}

	var storedOwner string
	if err := f.a.db.QueryRow(`SELECT owner FROM orders_pool_escrow WHERE campaign_id=?`, camp).Scan(&storedOwner); err != nil {
		t.Fatal(err)
	}
	if storedOwner != payerLong {
		t.Fatalf("funding owner %q want exact long payer", storedOwner)
	}

	retry := f.postOwner(camp, tx, payerLong, f.owner, nil)
	if retry.Code != http.StatusOK {
		t.Fatalf("retried claim: %d %s", retry.Code, retry.Body.String())
	}
	var again map[string]any
	if err := json.Unmarshal(retry.Body.Bytes(), &again); err != nil {
		t.Fatal(err)
	}
	if again["idempotent"] != true || again["campaign_id"] != camp {
		t.Fatalf("retried claim body %#v", again)
	}

	var shortUnits, longUnits uint64
	if err := f.a.db.QueryRow(`SELECT balance_units FROM accounts WHERE address=?`, hubShort).Scan(&shortUnits); err != nil {
		t.Fatal(err)
	}
	if err := f.a.db.QueryRow(`SELECT balance_units FROM accounts WHERE address=?`, hubLong).Scan(&longUnits); err != nil {
		t.Fatal(err)
	}
	if shortUnits != low {
		t.Fatalf("short hub balance %d want untouched %d", shortUnits, low)
	}
	if longUnits != cover {
		t.Fatalf("v2 pending must reserve without spending yet: long %d", longUnits)
	}
	var payerShortUnits uint64
	err = f.a.db.QueryRow(`SELECT COALESCE(balance_units,0) FROM accounts WHERE address=?`, payerShort).Scan(&payerShortUnits)
	if err == nil && payerShortUnits != 0 {
		t.Fatalf("payer short account %d; long and short must stay distinct", payerShortUnits)
	}
}
