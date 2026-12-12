package main

import (
	"net/http/httptest"
	"testing"
)

// Miners POST /api/push_work with the worker token in X-Hackme-Admin-Token,
// the same header claim accepts. Admin-only auth dropped every heartbeat.
func TestPushWorkAcceptsWorkerToken(t *testing.T) {
	const admin = "admin-token-value"
	const worker = "worker-token-value"

	asWorker := httptest.NewRequest("POST", "/api/push_work", nil)
	asWorker.Header.Set("X-Hackme-Admin-Token", worker)
	if !coordinatorWorkPOSTAuthed(asWorker, admin, worker, false) {
		t.Fatal("worker token on the admin header must be accepted")
	}

	asAdmin := httptest.NewRequest("POST", "/api/push_work", nil)
	asAdmin.Header.Set("X-Hackme-Admin-Token", admin)
	if !coordinatorWorkPOSTAuthed(asAdmin, admin, worker, false) {
		t.Fatal("admin token must still be accepted")
	}

	wrong := httptest.NewRequest("POST", "/api/push_work", nil)
	wrong.Header.Set("X-Hackme-Admin-Token", "not-a-pool-token")
	if coordinatorWorkPOSTAuthed(wrong, admin, worker, false) {
		t.Fatal("unknown token must be rejected")
	}

	anon := httptest.NewRequest("POST", "/api/push_work", nil)
	if coordinatorWorkPOSTAuthed(anon, admin, worker, false) {
		t.Fatal("missing token must be rejected")
	}
}
