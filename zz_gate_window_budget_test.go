package main

import (
	"context"
	"testing"
)

// setGateWindowTiming forces a campaign's budget/clock columns so the gate's
// runs_budget_mode=window path can be exercised deterministically.
func setGateWindowTiming(t *testing.T, a *app, campaignID string, budgetRuns, budgetSeconds int, startedAt, completedAt int64) {
	t.Helper()
	_, err := a.db.ExecContext(context.Background(),
		`UPDATE fuzz_campaigns SET budget_runs=?, budget_seconds=?, started_at=?, completed_at=? WHERE id=?`,
		budgetRuns, budgetSeconds, startedAt, completedAt, campaignID)
	if err != nil {
		t.Fatal(err)
	}
}

// A time-boxed campaign that closed on its full time window below the nominal
// run count is complete work: window mode PASSES it, while the old full-budget
// floor FAILS the very same campaign. This is the live scan case (31/48 runs,
// 600s window, no crashes).
func TestGateWindowMode_TimeBoxedFullWindowPasses(t *testing.T) {
	a, db := newWalletTestApp(t)
	const token = "gate-window-token"
	camp := cleanFuzzID("gate-window-scan", "campaign")
	seedCustomerFuzzCampaignWithConfig(t, a, db, camp, token,
		map[string]any{"depth_tier": "wasm_only"}, 31, "completed")
	// budget 48 runs / 600s; ran the full window (start..start+600).
	setGateWindowTiming(t, a, camp, 48, 600, 1_000_000, 1_000_600)

	thresholds := "max_critical=0&max_high=0&max_severity_score=0&min_sample_size=0"

	win := getGate(t, a, camp, token, thresholds+"&runs_budget_mode=window&min_runs_done=0")
	if win["pass"] != true {
		t.Fatalf("window mode should PASS a full-window time-boxed campaign: %+v", win)
	}
	floor := getGate(t, a, camp, token, thresholds+"&min_runs_done=48")
	if floor["pass"] != false {
		t.Fatalf("floor mode must FAIL below full budget_runs (regression guard): %+v", floor)
	}
}

// A time-boxed campaign cut short before its window elapsed, still under
// budget_runs, must FAIL even in window mode — the window is the completion
// signal and it was not met.
func TestGateWindowMode_EndedEarlyFails(t *testing.T) {
	a, db := newWalletTestApp(t)
	const token = "gate-window-token"
	camp := cleanFuzzID("gate-window-early", "campaign")
	seedCustomerFuzzCampaignWithConfig(t, a, db, camp, token,
		map[string]any{"depth_tier": "wasm_only"}, 10, "completed")
	// 600s window but only ~30s actually elapsed, 10/48 runs.
	setGateWindowTiming(t, a, camp, 48, 600, 1_000_000, 1_000_030)

	g := getGate(t, a, camp, token, "max_critical=0&max_high=0&max_severity_score=0&min_sample_size=0&runs_budget_mode=window&min_runs_done=0")
	if g["pass"] != false {
		t.Fatalf("window mode must FAIL a campaign that ended before its window: %+v", g)
	}
}

// A run-bounded campaign (no time budget) still owes its full budget_runs even
// in window mode: there is no window to complete.
func TestGateWindowMode_RunBoundedNeedsFullRuns(t *testing.T) {
	a, db := newWalletTestApp(t)
	const token = "gate-window-token"
	camp := cleanFuzzID("gate-window-runbound", "campaign")
	seedCustomerFuzzCampaignWithConfig(t, a, db, camp, token,
		map[string]any{"depth_tier": "wasm_only"}, 40, "completed")
	setGateWindowTiming(t, a, camp, 64, 0, 1_000_000, 1_000_900) // budget_seconds=0

	thresholds := "max_critical=0&max_high=0&max_severity_score=0&min_sample_size=0&runs_budget_mode=window&min_runs_done=0"
	short := getGate(t, a, camp, token, thresholds)
	if short["pass"] != false {
		t.Fatalf("run-bounded below budget_runs must FAIL even in window mode: %+v", short)
	}
	// A separate run-bounded campaign that met its run budget must PASS.
	campFull := cleanFuzzID("gate-window-runbound-full", "campaign")
	seedCustomerFuzzCampaignWithConfig(t, a, db, campFull, token,
		map[string]any{"depth_tier": "wasm_only"}, 64, "completed")
	setGateWindowTiming(t, a, campFull, 64, 0, 1_000_000, 1_000_900)
	full := getGate(t, a, campFull, token, thresholds)
	if full["pass"] != true {
		t.Fatalf("run-bounded meeting budget_runs must PASS: %+v", full)
	}
}

// Unit coverage of the branch table, incl. the zero-work and not-completed cases.
func TestCampaignRunsBudgetMet(t *testing.T) {
	cases := []struct {
		name   string
		c      fuzzCampaign
		runs   int
		wantOK bool
	}{
		{"timebox full window", fuzzCampaign{Status: "completed", BudgetRuns: 48, BudgetSeconds: 600, StartedAt: 100, CompletedAt: 700}, 31, true},
		{"timebox zero runs", fuzzCampaign{Status: "completed", BudgetRuns: 48, BudgetSeconds: 600, StartedAt: 100, CompletedAt: 700}, 0, false},
		{"timebox early below budget", fuzzCampaign{Status: "completed", BudgetRuns: 48, BudgetSeconds: 600, StartedAt: 100, CompletedAt: 130}, 10, false},
		{"timebox early but full runs", fuzzCampaign{Status: "completed", BudgetRuns: 48, BudgetSeconds: 600, StartedAt: 100, CompletedAt: 130}, 48, true},
		{"run-bounded full", fuzzCampaign{Status: "completed", BudgetRuns: 64, BudgetSeconds: 0}, 64, true},
		{"run-bounded short", fuzzCampaign{Status: "completed", BudgetRuns: 64, BudgetSeconds: 0}, 40, false},
		{"not completed", fuzzCampaign{Status: "running", BudgetRuns: 48, BudgetSeconds: 600, StartedAt: 100, CompletedAt: 700}, 31, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, why := campaignRunsBudgetMet(tc.c, tc.runs)
			if ok != tc.wantOK {
				t.Fatalf("got ok=%v why=%q, want ok=%v", ok, why, tc.wantOK)
			}
			if !ok && why == "" {
				t.Fatal("failing case must carry a reason")
			}
		})
	}
}
