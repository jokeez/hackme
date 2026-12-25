package main

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
)

// developerTokenFromEnv is a scoped integrator secret (tasks read/create only).
func developerTokenFromEnv() string {
	return strings.TrimSpace(os.Getenv("HACKME_DEVELOPER_TOKEN"))
}

func extractDeveloperSecret(r *http.Request) string {
	if s := strings.TrimSpace(r.Header.Get("X-Hackme-Developer-Token")); s != "" {
		return s
	}
	const prefix = "Bearer "
	auth := r.Header.Get("Authorization")
	if len(auth) > len(prefix) && strings.EqualFold(auth[:len(prefix)], prefix) {
		return strings.TrimSpace(auth[len(prefix):])
	}
	return ""
}

// requireDeveloperTasksAuth allows POST/GET /api/tasks with admin or developer token.
// When HACKME_ADMIN_TOKEN is unset, do not fail-open (unlike adminRequestAuthed); require a
// valid developer/integrator secret so misconfigured nodes are not anonymously writable.
func requireDeveloperTasksAuth(w http.ResponseWriter, r *http.Request) bool {
	if adminAuthEnabled() && secretsEqualConstantTime(extractAdminSecret(r), adminTokenFromEnv()) {
		return true
	}
	if !integratorSelfRegisterEnabled() && developerTokenFromEnv() == "" && (integratorStore == nil || integratorStore.ActiveCount() == 0) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": "integrator tokens not configured on this node",
			"code":  "developer_token_unconfigured",
			"hint":  "POST /api/integrator/register when self_register is enabled",
		})
		return false
	}
	if !integratorTokenValid(extractDeveloperSecret(r)) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="hackme-developer"`)
		http.Error(w, "developer authentication required", http.StatusUnauthorized)
		return false
	}
	return true
}

// tasksListShowsDetails returns whether GET /api/tasks may include payer_ref and
// manifest_json. Integrator tokens are per-tenant credentials, and the task list
// is not stamped with the issuing integrator, so any valid integrator token must
// not unlock every tenant's customer id or checker module. Admin keeps the full
// list. Never fail-open when HACKME_ADMIN_TOKEN is unset.
func tasksListShowsDetails(r *http.Request) bool {
	return adminAuthEnabled() && secretsEqualConstantTime(extractAdminSecret(r), adminTokenFromEnv())
}

// requireFuzzCampaignCreateAuth is admin-strict: paid escrow / treasury spend must not
// be opened with a developer/integrator token (C1).
func requireFuzzCampaignCreateAuth(w http.ResponseWriter, r *http.Request) bool {
	return requireAdminAuthStrict(w, r)
}
