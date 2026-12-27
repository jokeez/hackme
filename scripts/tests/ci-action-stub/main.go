//go:build ciactionstub

// A stub HackMe node for exercising the composite action end to end, YAML included.
//
// The Go tests in cmd/hackme-fuzz-action already cover the request and verdict logic
// against fake transports. What they cannot catch is the layer in between: an input that
// action.yml forwards to the wrong flag, a step that drops an output, a secret the YAML
// quotes wrongly, a verdict step that swallows an exit code. Those bugs only appear when
// something drives `uses: ./actions/fuzz` for real.
//
// So this serves the handful of endpoints the action talks to, with the outcome chosen by
// a flag. No pool, no chain, no escrow, no money — just enough to let the YAML be wrong
// in a way a job can notice.
//
// Run it with the build tag so it never enters a normal build:
//
//	go run -tags ciactionstub ./scripts/tests/ci-action-stub -listen 127.0.0.1:8099 -outcome pass
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8099", "address to serve on")
	outcome := flag.String("outcome", "pass", "pass | fail | unfinished | cancelled")
	campaign := flag.String("campaign", "campaign-20261207t090000z", "campaign id to hand out")
	reportToken := flag.String("report-token", "stub-report-token", "token returned by a create")
	flag.Parse()

	var digCalls, prepaidCalls, huntCalls int64
	seenKeys := map[string]string{} // Idempotency-Key -> campaign

	mux := http.NewServeMux()

	// --- what publish-target pool calls ---

	mux.HandleFunc("/api/orders/pool/prepaid", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&prepaidCalls, 1)
		if !hasProof(r) {
			http.Error(w, `{"error":"owner_proof_required"}`, http.StatusUnauthorized)
			return
		}
		writeJSON(w, map[string]any{"ok": true, "owner_ref": r.Header.Get("X-Hackme-Orders-Owner-Ref"), "spendable_hmc": 100.0})
	})

	mux.HandleFunc("/api/orders/pool/dig", func(w http.ResponseWriter, r *http.Request) {
		if !hasProof(r) {
			http.Error(w, `{"error":"owner_proof_required"}`, http.StatusUnauthorized)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["budget_hmc"] == nil {
			http.Error(w, `{"error":"budget_required"}`, http.StatusBadRequest)
			return
		}
		// Mirror the real idempotency contract so a Re-run in the test job behaves like
		// one against the pool.
		if k := strings.TrimSpace(r.Header.Get("Idempotency-Key")); k != "" {
			if prev, ok := seenKeys[k]; ok {
				writeJSON(w, map[string]any{
					"ok": true, "campaign_id": prev, "customer_report_token": *reportToken, "replayed": true,
				})
				return
			}
			seenKeys[k] = *campaign
		}
		atomic.AddInt64(&digCalls, 1)
		writeJSON(w, map[string]any{"ok": true, "campaign_id": *campaign, "customer_report_token": *reportToken})
	})

	// --- what publish-target node calls ---

	mux.HandleFunc("/api/ci/dig", func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimSpace(r.Header.Get("X-Hackme-CI-Token")) == "" {
			http.Error(w, `{"error":"auth_required"}`, http.StatusUnauthorized)
			return
		}
		atomic.AddInt64(&digCalls, 1)
		writeJSON(w, map[string]any{"ok": true, "campaign_id": *campaign, "customer_report_token": *reportToken})
	})

	mux.HandleFunc("/api/ci/hunt", func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimSpace(r.Header.Get("X-Hackme-CI-Token")) == "" {
			http.Error(w, `{"error":"auth_required"}`, http.StatusUnauthorized)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		for k := range body {
			switch k {
			case "baseline_id", "title", "label":
			default:
				http.Error(w, `{"error":"invalid_json"}`, http.StatusBadRequest)
				return
			}
		}
		if strings.TrimSpace(fmt.Sprint(body["baseline_id"])) == "" || body["baseline_id"] == nil {
			http.Error(w, `{"error":"ci_request_invalid"}`, http.StatusBadRequest)
			return
		}
		if *outcome == "missing-baseline" {
			http.Error(w, `{"error":"baseline_not_found"}`, http.StatusNotFound)
			return
		}
		if *outcome == "incomplete" {
			http.Error(w, `{"ok":false,"code":"regress_replay_incomplete"}`, http.StatusConflict)
			return
		}
		atomic.AddInt64(&huntCalls, 1)
		writeJSON(w, map[string]any{
			"ok": true, "campaign_id": *campaign, "customer_report_token": *reportToken,
			"baseline_id": body["baseline_id"], "complete": true, "replayed": 30,
			"new_crashes": 0, "known_crashes": 0, "pool_distributed": false, "budget_hmc": 0,
			"assurance_note": "CLEAN is a smoke of those inputs, not a proof the repository is safe.",
		})
	})

	// --- what gate mode polls ---

	mux.HandleFunc("/api/fuzz/campaigns/", func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimSpace(r.Header.Get("X-Hackme-Report-Token")) == "" {
			http.Error(w, `{"error":"auth_required"}`, http.StatusUnauthorized)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/pulse"):
			status := "completed"
			switch *outcome {
			case "unfinished":
				status = "running"
			case "cancelled":
				status = "cancelled"
			}
			writeJSON(w, map[string]any{
				"status":   status,
				"progress": map[string]any{"runs_done": 64, "budget_runs": 64},
			})
		case strings.HasSuffix(r.URL.Path, "/gate"):
			pass := *outcome == "pass"
			observed := map[string]any{"critical_count": 0, "high_count": 0, "crash_count": 0, "runs_done": 64}
			reasons := []string{}
			if !pass {
				observed["critical_count"] = 1
				observed["crash_count"] = 1
				reasons = append(reasons, "1 critical crash-class finding (max_critical=0)")
			}
			writeJSON(w, map[string]any{
				"pass": pass, "reasons": reasons, "assurance_note": "stub node", "observed": observed,
			})
		default:
			http.NotFound(w, r)
		}
	})

	mux.HandleFunc("/stub/calls", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"dig_calls": atomic.LoadInt64(&digCalls), "prepaid_calls": atomic.LoadInt64(&prepaidCalls),
			"hunt_calls": atomic.LoadInt64(&huntCalls),
		})
	})
	mux.HandleFunc("/stub/ready", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, "ready")
	})

	fmt.Fprintf(os.Stderr, "ci-action-stub: outcome=%s listening on %s\n", *outcome, *listen)
	srv := &http.Server{Addr: *listen, Handler: mux}
	log.Fatal(srv.ListenAndServe())
}

// hasProof checks the shape of the owner proof, not its cryptography: the point here is
// that action.yml actually sent the headers, which is what a YAML bug would break.
func hasProof(r *http.Request) bool {
	for _, h := range []string{
		"Authorization",
		"X-Hackme-Orders-Owner-Ref",
		"X-Hackme-Orders-Owner-PubKey",
		"X-Hackme-Orders-Owner-Sig",
		"X-Hackme-Orders-Owner-Ts",
	} {
		if strings.TrimSpace(r.Header.Get(h)) == "" {
			return false
		}
	}
	return true
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
