package chain

import (
	"context"
	"testing"

	"hackme/internal/fuzzescrow"
	"hackme/internal/nodecrypto"
)

func TestEscrowV2PendingOwnerCompatibleHubLongDebit(t *testing.T) {
	short := "HMC-aaaaaaaaaaaaaaaa"
	long := "HMC-aaaaaaaaaaaaaaaa" + "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	customer := "HMC-cccccccccccccccc" + "dddddddddddddddddddddddddddddddddddddddddddddddd"
	forgedHub := short + "ffffffffffffffffffffffffffffffffffffffffffffffff"
	if !IsLongAddress(long) || !IsValidAddress(customer) {
		t.Fatal("fixture addresses")
	}

	if !escrowV2PendingOwnerCompatible(customer, long, true, short, long) {
		t.Fatal("hub long debit must adopt a chain-funded customer owner_ref")
	}
	if !escrowV2PendingOwnerCompatible(customer, short, true, short, long) {
		t.Fatal("hub short debit must still adopt a chain-funded customer owner_ref")
	}
	if escrowV2PendingOwnerCompatible(customer, forgedHub, true, short, long) {
		t.Fatal("prefix-only hub long must not adopt the campaign")
	}
	if escrowV2PendingOwnerCompatible(customer, customer, true, short, long) != true {
		t.Fatal("identical owner_ref stays compatible")
	}
	other := "HMC-eeeeeeeeeeeeeeee"
	if escrowV2PendingOwnerCompatible(customer, other, true, short, long) {
		t.Fatal("another customer wallet cannot adopt a chain-funded row")
	}
	if escrowV2PendingOwnerCompatible("audit:label", long, true, short, long) != true {
		t.Fatal("hub long debit must adopt an audit label on a self-funded open")
	}
	if escrowV2PendingOwnerCompatible("audit:label", long, false, short, long) {
		t.Fatal("tenant prepaid opens must not treat hub long as the prepaid owner")
	}
}

func TestAdmitEscrowPendingV2LongHubDebitKeepsCustomerOwnerRef(t *testing.T) {
	activateEscrowOpenV2ForTest(t)
	setV2HeightForTest(t, "1")
	svc, signer := openSignedChainDB(t, "v2-long-hub-admit.db")
	ctx := context.Background()
	short := signer.Address()
	long := signer.LongAddress()
	if !IsLongAddress(long) || long == short {
		t.Fatalf("signer long %q short %q", long, short)
	}
	db := svc.db
	if _, err := db.Exec(`UPDATE wallet SET balance_units=0, balance_hmc=0 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	setAccountUnits(t, db, short, 0)
	setAccountUnits(t, db, long, 40*UnitsPerHMC)

	customer, err := nodecrypto.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ownerRef := customer.LongAddress()
	camp := "campaign-pool-long-hub-admit"
	if _, err := db.Exec(`INSERT INTO fuzz_campaigns(id,campaign_type,status,title,description,owner_ref,task_id,target_ref,budget_runs,budget_seconds,config_json,summary_json,created_at,started_at,completed_at)
		VALUES (?, 'property', 'pending_escrow', 'long hub admit', '', ?, '', '', 100, 0, '{}', '{}', 1, 0, 0)`, camp, ownerRef); err != nil {
		t.Fatal(err)
	}

	body, debit, err := svc.BuildEscrowOpenV2FromPrice(ctx, camp, "", 10, 100, fuzzescrow.EscrowSplit2080, FeeAssetHMC)
	if err != nil {
		t.Fatal(err)
	}
	if debit != long || body.Open.DebitAddress != long {
		t.Fatalf("debit %q want covering hub long %q", debit, long)
	}
	work := EscrowPendingWorkV2{CampaignType: "property", Title: "long hub admit", TargetRef: "", TaskID: "", Config: []byte(`{"auto_runner":"0","harness":"unit"}`)}
	st, err := svc.AdmitEscrowPendingV2(ctx, debit, body, work)
	if err != nil {
		t.Fatalf("admit with hub long debit: %v", err)
	}
	if st.State != "unqueued" && st.State != "queued" {
		t.Fatalf("admit state %q", st.State)
	}

	retry, err := svc.AdmitEscrowPendingV2(ctx, debit, body, work)
	if err != nil {
		t.Fatalf("retried admit: %v", err)
	}
	if retry.BodyHash != st.BodyHash || retry.CampaignID != camp {
		t.Fatalf("retried admit changed identity: %+v vs %+v", retry, st)
	}

	forged := short + "ffffffffffffffffffffffffffffffffffffffffffffffff"
	if _, err := svc.AdmitEscrowPendingV2(ctx, forged, body, work); err == nil {
		t.Fatal("forged hub long admit succeeded")
	}
	if accountUnits(t, db, short) != 0 {
		t.Fatal("short hub account moved during long debit admit")
	}
}
