package poolfuzz

import (
	"context"
	"strconv"
	"testing"
	"time"
)

func TestCancelledCampaignClearsNativePendingSoEscrowCanClose(t *testing.T) {
	svc, _ := nativePendingTestSvc(t, "cancel-native")
	ctx := context.Background()
	var itemID int64
	if err := svc.DB.QueryRowContext(ctx, `SELECT id FROM fuzz_work_items WHERE campaign_id=? ORDER BY id LIMIT 1`, "cancel-native").Scan(&itemID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if _, err := svc.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='done', settle_finding_status='native_pending', miner_address=? WHERE campaign_id=? AND id=?`,
		"HMC-1111111111111111", "cancel-native", itemID); err != nil {
		t.Fatal(err)
	}
	fid := "finding-pool-cancel-native-" + strconv.FormatInt(itemID, 10) + "-1"
	if _, err := svc.DB.ExecContext(ctx,
		`INSERT INTO fuzz_findings (id, campaign_id, finding_type, severity, title, input_sha256, detail_json, created_at)
		 VALUES (?, 'cancel-native', 'crash', 'high', 't', 'cc', ?, ?)`,
		fid, `{"miner_address":"HMC-1111111111111111","work_item_id":`+strconv.FormatInt(itemID, 10)+`}`, now); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.ExecContext(ctx,
		`INSERT INTO fuzz_native_queue (finding_id, campaign_id, status, created_at, updated_at)
		 VALUES (?, 'cancel-native', 'pending', ?, ?)`, fid, now, now); err != nil {
		t.Fatal(err)
	}

	ok, err := svc.escrowClearToFinalize(ctx, "cancel-native")
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("running campaign with native_pending must not be clear to finalize")
	}

	if err := svc.SetCampaignStatus(ctx, "cancel-native", "cancelled"); err != nil {
		t.Fatal(err)
	}
	var stamp string
	if err := svc.DB.QueryRowContext(ctx, `SELECT COALESCE(settle_finding_status,'') FROM fuzz_work_items WHERE campaign_id=? AND id=?`, "cancel-native", itemID).Scan(&stamp); err != nil {
		t.Fatal(err)
	}
	if stamp == "native_pending" {
		t.Fatal("cancelled campaign must clear native_pending stamps so unused escrow can refund")
	}
	prog, err := svc.CampaignProgress(ctx, "cancel-native")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := prog["native_pending"].(int); got != 0 {
		t.Fatalf("progress native_pending=%v want 0 after cancel", prog["native_pending"])
	}
	ok, err = svc.escrowClearToFinalize(ctx, "cancel-native")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("cancelled campaign leftover native work must not block escrow close")
	}
}
