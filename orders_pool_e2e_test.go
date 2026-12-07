package main

// End-to-end over loopback against the node's real handlers.
//
// The other tests here call handlers directly, and the ones in cmd/hackme-fuzz-action
// call a fake transport. Neither proves that the action and the node agree: the proof
// message, the header names, the body fields, the response shape and the prepaid
// bookkeeping all have to line up, and a mismatch in any of them only shows up when a
// real client talks to a real server.
//
// So this serves /api/orders/pool/ and /api/fuzz/campaigns/ from a genuine *app on a
// temporary data directory with its own signer and its own database, seeds a prepaid
// balance in test units, and drives the compiled action binary against it.
//
// No production wallet and no real funds are involved: the chain state is created by
// the test and thrown away with the temp dir.
//
// What this cannot cover, and what still needs a live fleet: a miner actually picking
// the campaign up, and the settle/refund of the unused budget.

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hackme/internal/chain"
	"hackme/internal/nodecrypto"
)

const (
	e2ePublishToken = "e2e-orders-publish-token-aaaaaaaaaaaaaaaa"
	e2eHubSecret    = "e2e-orders-prepaid-hub-secret-bbbbbbbbbbbb"
)

// buildActionBinary compiles the real action once per test binary.
func buildActionBinary(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "hackme-fuzz-action")
	cmd := exec.Command("go", "build", "-o", out, "./cmd/hackme-fuzz-action")
	cmd.Env = os.Environ()
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build action: %v\n%s", err, b)
	}
	return out
}

// e2eNode serves the routes the action talks to from a real app.
func e2eNode(t *testing.T) (base string, a *app, owner string) {
	t.Helper()
	a, _ = newWalletTestApp(t)
	dir := t.TempDir()
	signer, err := nodecrypto.LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	a.signer = signer
	owner = chain.OrdersPrepaidNormalizeAddr(signer.Address())

	t.Setenv("HACKME_ORDERS_PUBLISH_TOKEN", e2ePublishToken)
	t.Setenv("HACKME_ORDERS_PREPAID_HUB_SECRET", e2eHubSecret)
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "1")

	mux := http.NewServeMux()
	mux.HandleFunc("/api/orders/pool", a.handleOrdersPoolAPI)
	mux.HandleFunc("/api/orders/pool/", a.handleOrdersPoolAPI)
	mux.HandleFunc("/api/fuzz/campaigns", a.handleFuzzCampaigns)
	mux.HandleFunc("/api/fuzz/campaigns/", a.handleFuzzCampaigns)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL, a, owner
}

// seedPrepaid credits an owner's Orders balance directly, which is what a confirmed
// funding transfer does on a live hub.
func seedPrepaid(t *testing.T, a *app, owner string, hmc float64) {
	t.Helper()
	units := int64(chain.HMCToUnits(hmc))
	if _, err := a.db.ExecContext(context.Background(), `
		INSERT INTO orders_prepaid (address, balance_units, updated_at)
		VALUES (?, ?, ?)
		ON CONFLICT(address) DO UPDATE SET balance_units = excluded.balance_units`,
		chain.OrdersPrepaidNormalizeAddr(owner), units, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
}

func prepaidHMC(t *testing.T, a *app, owner string) float64 {
	t.Helper()
	hmc, err := a.chain.GetOrdersPrepaidHMC(context.Background(), owner)
	if err != nil {
		t.Fatal(err)
	}
	return hmc
}

// registerDelegateDirect does what a wallet-signed POST does, without replaying the
// signature dance that orders_pool_delegate_test.go already covers.
func registerDelegateDirect(t *testing.T, a *app, pubHex, owner string, capHMC float64) {
	t.Helper()
	if _, err := a.db.ExecContext(context.Background(), `
		INSERT INTO orders_pool_delegates (pubkey_hex, owner_addr, note, max_hmc_per_day, created_at, revoked_at, last_used_at)
		VALUES (?, ?, 'e2e', ?, ?, 0, 0)
		ON CONFLICT(pubkey_hex) DO UPDATE SET max_hmc_per_day = excluded.max_hmc_per_day, revoked_at = 0`,
		pubHex, chain.OrdersPrepaidNormalizeAddr(owner), capHMC, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
}

type actionRun struct {
	exit    int
	stdout  string
	stderr  string
	outputs map[string]string
}

// runAction executes the compiled action the way action.yml does: flags for the plain
// inputs, environment for every secret.
func runAction(t *testing.T, bin, base, owner, delegateSeed string, env map[string]string, args ...string) actionRun {
	t.Helper()
	outFile := filepath.Join(t.TempDir(), "github_output")
	if err := os.WriteFile(outFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	full := append([]string{
		"-mode", "publish", "-publish-target", "pool",
		"-hackme-url", base, "-owner-ref", owner,
		"-dig-preset", "scan_smoke", "-label", "owner/repo@main",
		"-gate-timeout", "40s", "-github-output", outFile,
	}, args...)
	cmd := exec.Command(bin, full...)
	cmd.Env = append(os.Environ(),
		"GITHUB_EVENT_NAME=workflow_dispatch",
		"GITHUB_REPOSITORY=owner/repo",
		"HACKME_ORDERS_PUBLISH_TOKEN="+e2ePublishToken,
		"HACKME_ORDERS_DELEGATE_KEY="+delegateSeed,
	)
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	var sout, serr strings.Builder
	cmd.Stdout = &sout
	cmd.Stderr = &serr
	err := cmd.Run()
	run := actionRun{stdout: sout.String(), stderr: serr.String(), outputs: map[string]string{}}
	if ee, ok := err.(*exec.ExitError); ok {
		run.exit = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("run action: %v", err)
	}
	b, _ := os.ReadFile(outFile)
	for _, line := range strings.Split(string(b), "\n") {
		if i := strings.IndexByte(line, '='); i > 0 {
			run.outputs[line[:i]] = line[i+1:]
		}
	}
	return run
}

func countCampaigns(t *testing.T, a *app, owner string) int {
	t.Helper()
	var n int
	if err := a.db.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM fuzz_campaigns WHERE owner_ref = ?`, owner).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestE2EPoolPublishRefusesWhenPrepaidIsShort(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the action binary")
	}
	bin := buildActionBinary(t)
	base, a, owner := e2eNode(t)
	seedPrepaid(t, a, owner, 0.25) // a scan package costs 1 HMC

	seed, pub := testE2EKey(t)
	registerDelegateDirect(t, a, pub, owner, 10)

	run := runAction(t, bin, base, owner, seed, nil)
	if run.exit == 0 {
		t.Fatalf("published on an empty balance\nstdout: %s", run.stdout)
	}
	if !strings.Contains(run.stderr, "fund Orders first") {
		t.Fatalf("unhelpful refusal: %s", run.stderr)
	}
	if n := countCampaigns(t, a, owner); n != 0 {
		t.Fatalf("%d campaign(s) created despite the refusal", n)
	}
	if got := prepaidHMC(t, a, owner); got != 0.25 {
		t.Fatalf("balance moved: %v", got)
	}
}

func TestE2EPoolPublishRefusesAnUnregisteredDelegate(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the action binary")
	}
	bin := buildActionBinary(t)
	base, a, owner := e2eNode(t)
	seedPrepaid(t, a, owner, 50)

	seed, _ := testE2EKey(t) // never registered
	run := runAction(t, bin, base, owner, seed, nil)
	if run.exit == 0 {
		t.Fatalf("an unregistered key published\nstdout: %s", run.stdout)
	}
	if !strings.Contains(run.stderr, "neither the owner wallet nor a registered publish delegate") {
		t.Fatalf("wrong refusal: %s", run.stderr)
	}
	if n := countCampaigns(t, a, owner); n != 0 {
		t.Fatalf("%d campaign(s) created", n)
	}
	if got := prepaidHMC(t, a, owner); got != 50 {
		t.Fatalf("balance moved: %v", got)
	}
}

func TestE2EPoolPublishRefusesARevokedDelegate(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the action binary")
	}
	bin := buildActionBinary(t)
	base, a, owner := e2eNode(t)
	seedPrepaid(t, a, owner, 50)

	seed, pub := testE2EKey(t)
	registerDelegateDirect(t, a, pub, owner, 10)
	if _, err := a.db.ExecContext(context.Background(),
		`UPDATE orders_pool_delegates SET revoked_at = ? WHERE pubkey_hex = ?`, time.Now().Unix(), pub); err != nil {
		t.Fatal(err)
	}
	run := runAction(t, bin, base, owner, seed, nil)
	if run.exit == 0 {
		t.Fatal("a revoked delegate still published")
	}
	if !strings.Contains(run.stderr, "neither the owner wallet nor a registered publish delegate") {
		t.Fatalf("a revoked delegate was refused for the wrong reason: %s", run.stderr)
	}
	if n := countCampaigns(t, a, owner); n != 0 {
		t.Fatalf("%d campaign(s) created", n)
	}
}

func TestE2EPoolPublishRefusesOverTheDelegateCap(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the action binary")
	}
	bin := buildActionBinary(t)
	base, a, owner := e2eNode(t)
	seedPrepaid(t, a, owner, 50)

	seed, pub := testE2EKey(t)
	registerDelegateDirect(t, a, pub, owner, 1.5) // a 1 HMC scan fits once
	// Spend most of it already.
	if err := recordDelegateUse(context.Background(), a.db, pub, owner, "campaign-earlier", 1.2, time.Now()); err != nil {
		t.Fatal(err)
	}
	run := runAction(t, bin, base, owner, seed, nil)
	if run.exit == 0 {
		t.Fatal("published past the delegate's daily cap")
	}
	if !strings.Contains(run.stderr, "delegate_cap_reached") && !strings.Contains(run.stderr, "429") {
		t.Fatalf("wrong refusal: %s", run.stderr)
	}
	if n := countCampaigns(t, a, owner); n != 0 {
		t.Fatalf("%d campaign(s) created", n)
	}
	if got := prepaidHMC(t, a, owner); got != 50 {
		t.Fatalf("balance moved: %v", got)
	}
}

// The create path needs a coordinator to register the campaign; without one the node
// refuses before touching escrow. That is itself the behaviour to pin down: a hub that
// cannot register must not take the money.
func TestE2EPoolPublishDoesNotChargeWhenRegistrationIsImpossible(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the action binary")
	}
	bin := buildActionBinary(t)
	base, a, owner := e2eNode(t)
	seedPrepaid(t, a, owner, 50)
	t.Setenv("HACKME_POOL_COORDINATOR_URL", "http://127.0.0.1:1") // nothing listens

	seed, pub := testE2EKey(t)
	registerDelegateDirect(t, a, pub, owner, 10)

	before := prepaidHMC(t, a, owner)
	run := runAction(t, bin, base, owner, seed, nil)
	if run.exit == 0 {
		t.Fatalf("claimed success with no coordinator\nstdout: %s", run.stdout)
	}
	// It must get past the preflight and fail at the create: a preflight failure would
	// prove nothing about whether a half-made order charges the balance.
	if strings.Contains(run.stderr, "prepaid status:") {
		t.Fatalf("failed at the preflight instead of the create: %s", run.stderr)
	}
	after := prepaidHMC(t, a, owner)
	if after != before {
		t.Fatalf("prepaid moved from %v to %v on a failed create", before, after)
	}
	// Whatever happened, the delegate's cap must not have been charged either.
	spent, err := delegateSpentHMCLastDay(context.Background(), a.db, pub, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if spent != 0 {
		t.Fatalf("a failed create consumed %v HMC of the cap", spent)
	}
}

func TestE2EGateReadsARealCampaign(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the action binary")
	}
	bin := buildActionBinary(t)
	base, a, owner := e2eNode(t)

	// A campaign the node really serves, so gate mode talks to the real handler.
	token := newReportToken()
	id := "campaign-20261207t120000z"
	if _, err := a.db.ExecContext(context.Background(), `
		INSERT INTO fuzz_campaigns
		  (id, campaign_type, status, title, owner_ref, budget_runs, budget_seconds,
		   config_json, summary_json, created_at, started_at, completed_at, report_token_hash, report_token_issued_at)
		VALUES (?, 'dig', 'cancelled', 'e2e', ?, 64, 900, '{}', '{}', ?, ?, ?, ?, ?)`,
		id, owner, time.Now().Unix(), time.Now().Unix(), time.Now().Unix(),
		reportTokenHash(token), time.Now().Unix()); err != nil {
		t.Fatal(err)
	}

	outFile := filepath.Join(t.TempDir(), "out")
	if err := os.WriteFile(outFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-mode", "gate", "-hackme-url", base,
		"-campaign-id", id, "-gate-timeout", "40s", "-github-output", outFile)
	cmd.Env = append(os.Environ(), "HACKME_REPORT_TOKEN="+token)
	b, _ := cmd.CombinedOutput()
	raw, _ := os.ReadFile(outFile)
	outs := string(raw)

	// A cancelled campaign must never pass, however empty its findings are.
	if strings.Contains(outs, "gate-pass=true") {
		t.Fatalf("a cancelled campaign passed the gate\noutputs: %s\nlog: %s", outs, b)
	}
	if !strings.Contains(outs, "campaign-status=cancelled") {
		t.Fatalf("the real status did not reach the outputs\noutputs: %s\nlog: %s", outs, b)
	}
}

func testE2EKey(t *testing.T) (seedHex, pubHex string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(priv.Seed()), hex.EncodeToString(pub)
}

// insertE2ECampaign creates a campaign the node's real report and gate handlers will
// serve, and returns its report token.
func insertE2ECampaign(t *testing.T, a *app, id, owner, status string, runsDone, budgetRuns int) string {
	t.Helper()
	token := newReportToken()
	now := time.Now().Unix()
	summary := fmt.Sprintf(`{"runs_done":%d,"budget_runs":%d}`, runsDone, budgetRuns)
	if _, err := a.db.ExecContext(context.Background(), `
		INSERT INTO fuzz_campaigns
		  (id, campaign_type, status, title, owner_ref, budget_runs, budget_seconds,
		   config_json, summary_json, created_at, started_at, completed_at,
		   report_token_hash, report_token_issued_at)
		VALUES (?, 'dig', ?, 'e2e guard', ?, ?, 900, '{"dig_package":"scan"}', ?, ?, ?, ?, ?, ?)`,
		id, status, owner, budgetRuns, summary, now, now, now, reportTokenHash(token), now); err != nil {
		t.Fatal(err)
	}
	return token
}

func insertE2EFinding(t *testing.T, a *app, campaignID, findingType, severity string) {
	t.Helper()
	// Every column the product writes, written here too. The loader scans id into a
	// string, so an autoincremented integer id fails the scan and the whole report
	// answers 500 — the product always supplies a text id, and so must a fixture.
	id := fmt.Sprintf("finding-%s-%s-%d", findingType, severity, time.Now().UnixNano())
	if _, err := a.db.ExecContext(context.Background(), `
		INSERT INTO fuzz_findings
		  (id, campaign_id, finding_type, severity, title, input_sha256, artifact_path, repro_cmd, detail_json, created_at)
		VALUES (?, ?, ?, ?, 'offset+len wraps in u16, span passes the bounds check', ?, ?, ?, '{}', ?)`,
		id, campaignID, findingType, severity,
		"4f1b9d2e3c5a7b8d9e0f1a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f",
		"/tmp/e2e-artifacts/"+campaignID+".input",
		"hackme dig repro --campaign "+campaignID,
		time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
}

// runGateAction drives the compiled action in gate mode against the real node.
func runGateAction(t *testing.T, bin, base, campaignID, token string) actionRun {
	t.Helper()
	outFile := filepath.Join(t.TempDir(), "github_output")
	if err := os.WriteFile(outFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-mode", "gate", "-hackme-url", base,
		"-campaign-id", campaignID, "-gate-timeout", "40s", "-github-output", outFile)
	cmd.Env = append(os.Environ(), "HACKME_REPORT_TOKEN="+token)
	var sout, serr strings.Builder
	cmd.Stdout = &sout
	cmd.Stderr = &serr
	err := cmd.Run()
	run := actionRun{stdout: sout.String(), stderr: serr.String(), outputs: map[string]string{}}
	if ee, ok := err.(*exec.ExitError); ok {
		run.exit = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("run gate: %v", err)
	}
	b, _ := os.ReadFile(outFile)
	for _, line := range strings.Split(string(b), "\n") {
		if i := strings.IndexByte(line, '='); i > 0 {
			run.outputs[line[:i]] = line[i+1:]
		}
	}
	return run
}

// A guard that fired is a guard_violation, which fuzzengine.IsCrashClass counts as
// crash-class. A critical one must fail the job.
func TestE2EGateFailsOnAGuardViolation(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the action binary")
	}
	bin := buildActionBinary(t)
	base, a, owner := e2eNode(t)

	id := "campaign-20261207t130000z"
	token := insertE2ECampaign(t, a, id, owner, "completed", 64, 64)
	insertE2EFinding(t, a, id, "guard_violation", "critical")

	run := runGateAction(t, bin, base, id, token)
	if run.exit == 0 {
		t.Fatalf("a critical guard violation passed the gate\nstdout: %s\nstderr: %s", run.stdout, run.stderr)
	}
	if got := run.outputs["gate-pass"]; got != "false" {
		t.Fatalf("gate-pass=%q, want false", got)
	}
	if got := run.outputs["critical-count"]; got != "1" {
		t.Fatalf("critical-count=%q, want 1", got)
	}
	t.Logf("exit=%d gate-pass=%s critical=%s status=%s",
		run.exit, run.outputs["gate-pass"], run.outputs["critical-count"], run.outputs["campaign-status"])
}

func TestE2EGatePassesACleanCompletedCampaign(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the action binary")
	}
	bin := buildActionBinary(t)
	base, a, owner := e2eNode(t)

	id := "campaign-20261207t140000z"
	token := insertE2ECampaign(t, a, id, owner, "completed", 64, 64)

	run := runGateAction(t, bin, base, id, token)
	if run.exit != 0 {
		t.Fatalf("a clean completed campaign failed the gate: exit=%d\nstdout: %s\nstderr: %s",
			run.exit, run.stdout, run.stderr)
	}
	if got := run.outputs["gate-pass"]; got != "true" {
		t.Fatalf("gate-pass=%q, want true", got)
	}
	t.Logf("exit=0 gate-pass=true runs-done=%s", run.outputs["runs-done"])
}

// Which findings fail the job by default, and which do not. The informational case is
// the interesting one: it fails, and that is deliberate. A guard_violation is the
// customer's own predicate reporting the condition it was written to find, so the
// severity label attached to it is not a reason to wave it through — the default
// thresholds are all zero and the gate is fail-closed. A finding that is not
// crash-class at all stays out of the decision however it is labelled, which is what
// keeps coverage notes from failing anybody's build.
func TestE2EGateSeverityBoundary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the action binary")
	}
	bin := buildActionBinary(t)
	base, a, owner := e2eNode(t)

	for _, tc := range []struct {
		name     string
		fType    string
		severity string
		wantFail bool
	}{
		{"critical guard violation", "guard_violation", "critical", true},
		{"high guard violation", "guard_violation", "high", true},
		{"medium guard violation", "guard_violation", "medium", true},
		{"informational guard violation", "guard_violation", "info", true},
		{"non-crash-class coverage note", "coverage_note", "critical", false},
		{"non-crash-class hygiene note", "sanitizer_hygiene", "high", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := "campaign-" + strings.ReplaceAll(tc.name, " ", "-")
			token := insertE2ECampaign(t, a, id, owner, "completed", 64, 64)
			insertE2EFinding(t, a, id, tc.fType, tc.severity)
			run := runGateAction(t, bin, base, id, token)
			failed := run.exit != 0
			if failed != tc.wantFail {
				t.Fatalf("%s: exit=%d gate-pass=%q, want fail=%v\nstderr: %s",
					tc.name, run.exit, run.outputs["gate-pass"], tc.wantFail, run.stderr)
			}
			t.Logf("%-32s exit=%d gate-pass=%s critical=%s high=%s",
				tc.name, run.exit, run.outputs["gate-pass"],
				run.outputs["critical-count"], run.outputs["high-count"])
		})
	}
}

// The server has always accepted max_severity_score; until the action passed it, a
// crash-class finding below high had no tolerance setting reachable from a workflow and
// failed the job with no way to say otherwise. This pins both halves: zero fails, and a
// raised score lets a low-weight finding report without failing.
func TestE2EGateSeverityScoreThresholdIsReachable(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the action binary")
	}
	bin := buildActionBinary(t)
	base, a, owner := e2eNode(t)

	id := "campaign-score-threshold"
	token := insertE2ECampaign(t, a, id, owner, "completed", 64, 64)
	insertE2EFinding(t, a, id, "guard_violation", "info")

	strict := runGateAction(t, bin, base, id, token)
	if strict.exit == 0 {
		t.Fatal("an informational crash-class finding passed the default gate")
	}

	outFile := filepath.Join(t.TempDir(), "github_output")
	if err := os.WriteFile(outFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-mode", "gate", "-hackme-url", base, "-campaign-id", id,
		"-gate-timeout", "40s", "-max-severity-score", "50", "-github-output", outFile)
	cmd.Env = append(os.Environ(), "HACKME_REPORT_TOKEN="+token)
	var sout, serr strings.Builder
	cmd.Stdout = &sout
	cmd.Stderr = &serr
	err := cmd.Run()
	if err != nil {
		t.Fatalf("a raised severity score still failed the gate: %v\nstdout: %s\nstderr: %s",
			err, sout.String(), serr.String())
	}
	b, _ := os.ReadFile(outFile)
	if !strings.Contains(string(b), "gate-pass=true") {
		t.Fatalf("gate-pass was not true with a raised score: %s", b)
	}
	// And a negative value must be refused rather than silently meaning something.
	bad := exec.Command(bin, "-mode", "gate", "-hackme-url", base, "-campaign-id", id,
		"-max-severity-score", "-1")
	bad.Env = append(os.Environ(), "HACKME_REPORT_TOKEN="+token)
	if err := bad.Run(); err == nil {
		t.Fatal("a negative max-severity-score was accepted")
	}
	t.Logf("default score 0: exit=%d  raised score 50: exit=0  negative: refused", strict.exit)
}
