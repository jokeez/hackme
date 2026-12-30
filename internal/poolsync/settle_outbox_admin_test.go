package poolsync

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFetchSettleOutboxAdminUsesAdminTokenWithPublishSet(t *testing.T) {
	var gotToken, gotCampaign string
	var acks int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/fuzz/pool/settle/outbox/ack" {
			acks++
			http.Error(w, "ack forbidden in this test", http.StatusForbidden)
			return
		}
		if r.URL.Path != "/api/fuzz/pool/settle/outbox" {
			http.NotFound(w, r)
			return
		}
		gotToken = r.Header.Get("X-Hackme-Admin-Token")
		gotCampaign = r.URL.Query().Get("campaign_id")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items": []SettleOutboxItem{{
				ID: 1, CampaignID: "hold-camp", Kind: "run_floor", MinerAddress: "HMC-2222222222222222",
			}},
		})
	}))
	defer srv.Close()

	t.Setenv("HACKME_COORDINATOR_URL", srv.URL)
	t.Setenv("HACKME_POOL_COORDINATOR_URL", srv.URL)
	t.Setenv("HACKME_POOL_SYNC_PREFER_LOOPBACK", "0")
	t.Setenv("HACKME_ORDERS_PUBLISH_TOKEN", "publish-token-must-not-list-global")
	t.Setenv("HACKME_COORDINATOR_ADMIN_TOKEN", "admin-token-for-hold-scan")

	if _, err := FetchSettleOutbox(context.Background(), 8); err == nil {
		t.Fatal("publish token must still forbid the global outbox list")
	}
	items, err := FetchSettleOutboxAdmin(context.Background(), 8)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].CampaignID != "hold-camp" {
		t.Fatalf("items %#v", items)
	}
	if gotToken != "admin-token-for-hold-scan" {
		t.Fatalf("admin list used token %q", gotToken)
	}
	if gotCampaign != "" {
		t.Fatalf("admin hold scan must list globally, campaign_id=%q", gotCampaign)
	}
	if acks != 0 {
		t.Fatalf("admin list must not ACK, acks=%d", acks)
	}
}
