package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPublicGETTasksOmitsPrepaidRefundedArtifact(t *testing.T) {
	t.Setenv("HACKME_ADMIN_TOKEN", "admin-secret")
	t.Setenv("HACKME_TASKS_LIST_LOCAL_ONLY", "1")
	a, db := newWalletTestApp(t)
	_, err := db.Exec(`INSERT INTO tasks (id, artifact_hash, reward, status, created_at, manifest_json, kind, target_solves, progress_count, payer_ref, prepaid_hmc, expires_at, refunded_hmc)
		VALUES ('ord-pub', 'abc123hash', 0.03, 'completed', 1, '{"id":"ord-pub"}', 'synthetic_poh_v1', 1, 1, 'customer:acme', 0.06, 0, 0.01)`)
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/tasks", nil)
	req.RemoteAddr = "127.0.0.1:9"
	rec := httptest.NewRecorder()
	a.handleTasks(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("public GET status=%d body=%s", rec.Code, rec.Body.String())
	}
	var pub struct {
		Tasks []map[string]any `json:"tasks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &pub); err != nil {
		t.Fatal(err)
	}
	if len(pub.Tasks) == 0 {
		t.Fatal("expected task row")
	}
	row := pub.Tasks[0]
	for _, k := range []string{"prepaid_hmc", "refunded_hmc", "artifact_hash", "payer_ref", "manifest_json"} {
		if _, ok := row[k]; ok {
			t.Fatalf("public GET /api/tasks must omit %s: %#v", k, row)
		}
	}

	req = httptest.NewRequest(http.MethodGet, "/api/tasks", nil)
	req.RemoteAddr = "127.0.0.1:9"
	req.Header.Set("X-Hackme-Developer-Token", "dev-secret")
	rec = httptest.NewRecorder()
	a.handleTasks(rec, req)
	var integ struct {
		Tasks []map[string]any `json:"tasks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &integ); err != nil {
		t.Fatal(err)
	}
	if len(integ.Tasks) == 0 {
		t.Fatal("expected integrator task row")
	}
	for _, k := range []string{"artifact_hash", "prepaid_hmc", "refunded_hmc"} {
		if _, ok := integ.Tasks[0][k]; ok {
			t.Fatalf("integrator token must not reopen %s details", k)
		}
	}

	req = httptest.NewRequest(http.MethodGet, "/api/tasks", nil)
	req.RemoteAddr = "127.0.0.1:9"
	req.Header.Set("X-Hackme-Admin-Token", "admin-secret")
	rec = httptest.NewRecorder()
	a.handleTasks(rec, req)
	var admin struct {
		Tasks []map[string]any `json:"tasks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &admin); err != nil {
		t.Fatal(err)
	}
	if len(admin.Tasks) == 0 {
		t.Fatal("expected admin task row")
	}
	if admin.Tasks[0]["artifact_hash"] != "abc123hash" {
		t.Fatalf("admin must keep artifact_hash, got %#v", admin.Tasks[0]["artifact_hash"])
	}
	if admin.Tasks[0]["refunded_hmc"] == nil {
		t.Fatal("admin must keep refunded_hmc")
	}
	if admin.Tasks[0]["prepaid_hmc"] == nil {
		t.Fatal("admin must keep prepaid_hmc")
	}
}
