package main

import (
	"net/http"
)

// writeWalletResponse hides operator treasury from the public internet and integrators.
// Loopback desktop dashboard and valid admin token see address, balance, and data paths.
func (a *app) writeWalletResponse(w http.ResponseWriter, r *http.Request, full map[string]any) {
	expected := adminTokenFromEnv()
	if expected != "" && secretsEqualConstantTime(extractAdminSecret(r), expected) {
		writeJSON(w, full)
		return
	}
	// Same-origin desktop UI on 127.0.0.1 needs spendable balance; remote clients stay redacted.
	// Require literal loopback Host so DNS-rebinding (Host: evil, TCP→127.0.0.1) cannot read balances.
	if envBool("HACKME_DESKTOP_MODE", false) && requestFromLoopback(r) && requestHostIsLoopbackLiteral(r) {
		writeJSON(w, full)
		return
	}
	writeJSON(w, map[string]any{
		"public_redacted": true,
		"billing_model":   "network_operator_escrow",
		"do_not_send_hmc": true,
		"note": "Order prepaid escrow is debited from the canonical node operator wallet — not your personal address. " +
			"Do not send HMC to any third-party address claiming to be HackMe billing. " +
			"Track your work with order id and payer_ref. POST /api/tasks returns HTTP 402 if operator escrow is insufficient.",
		"integrator_docs": "https://hackme.tech/developers.html",
	})
}

// walletStatsPrivy is true for the local dashboard and admin callers that may see
// the node operator wallet. Public internet callers stay redacted, matching /api/wallet.
func walletStatsPrivy(r *http.Request) bool {
	expected := adminTokenFromEnv()
	if expected != "" && secretsEqualConstantTime(extractAdminSecret(r), expected) {
		return true
	}
	// Require a literal loopback Host so a browser DNS-rebinding page cannot
	// read the node wallet through a TCP connection to 127.0.0.1.
	return requestFromLoopback(r) && requestHostIsLoopbackLiteral(r)
}

// rejectPublicNodeWalletStats hides the default node-wallet activity/earnings view.
// An explicit ?address= stays public so explorers can still look up a known account.
func rejectPublicNodeWalletStats(w http.ResponseWriter, r *http.Request) bool {
	if walletStatsPrivy(r) {
		return false
	}
	if parseOptionalHMCAddress(r.URL.Query().Get("address")) != "" {
		return false
	}
	writeJSON(w, map[string]any{
		"ok":              true,
		"public_redacted": true,
		"note":            "Node wallet activity is hidden on the public API. Pass ?address=HMC-… to query a specific account.",
	})
	return true
}
