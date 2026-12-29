// Command hackme-fuzz-action is the engine behind the hackme-fuzz-action
// GitHub Action.
//
// The default mode is a local dry-run: resolve the Dig preset / guard pack /
// package, run the guard wasm through the same sandbox gate the pool uses,
// and print the security-audit payload that a real publish would send. No
// network or tokens — safe to run on pull requests from forks.
//
// -mode gate waits for an already published campaign and turns its CI gate
// into the verdict (report token from $HACKME_REPORT_TOKEN).
//
// -mode publish runs the dry-run checks, then creates a capped Dig order via
// the Orders node's scoped CI endpoint ($HACKME_CI_TOKEN) and waits for its
// gate in the same process. Only on workflow_dispatch, a protected-branch
// push, or a same-repo PR with -publish-label.
//
// -mode hunt-regress is opt-in Hunt CI: POST /api/ci/hunt against a
// customer/operator node with a frozen baseline. Same event guards as
// publish. Default remains dry-run Dig. Fork PRs never start Hunt.
//
// Exit codes: 0 ok/pass · 1 wasm rejected / gate failed / not finished · 2 bad inputs.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"hackme/internal/fuzzingcli"
)

const runTimeout = 5 * time.Minute

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("hackme-fuzz-action", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var o Options
	var planOut, markdownOut, githubOutput string
	fs.StringVar(&o.Mode, "mode", modeDryRun, "dry-run | gate | publish | hunt-regress")
	var baselineIDFlag string
	fs.StringVar(&baselineIDFlag, "baseline-id", "", "hunt-regress: frozen Hunt baseline id")
	var huntCommitFlag, huntGitURLFlag string
	fs.StringVar(&huntCommitFlag, "commit", "", "hunt-regress on the public hub: 40 hex commit under test (default GITHUB_SHA)")
	fs.StringVar(&huntGitURLFlag, "git-url", "", "hunt-regress on the public hub: https git URL of a public repo")
	var publishLabel, ciLabelFlag, publishTargetFlag, ownerRefFlag string
	fs.StringVar(&publishLabel, "publish-label", "", "publish mode: PR label that opts a same-repo PR in")
	fs.StringVar(&publishTargetFlag, "publish-target", publishTargetNode,
		"publish mode: node (your own Orders node, /api/ci/dig) | pool (the public pool, billed to prepaid)")
	fs.StringVar(&ownerRefFlag, "owner-ref", "", "publish-target pool: HMC wallet whose prepaid balance pays")
	fs.StringVar(&ciLabelFlag, "label", "", "publish mode: order label, e.g. owner/repo#12")
	fs.StringVar(&o.Workspace, "workspace", os.Getenv("GITHUB_WORKSPACE"), "root the -wasm path must stay inside (default $GITHUB_WORKSPACE, else cwd)")
	fs.StringVar(&o.HackmeRoot, "hackme-root", "", "hackme checkout with shipped guard packs (default: discover from cwd)")
	fs.StringVar(&o.WasmPath, "wasm", "", "custom guard wasm, relative to -workspace")
	fs.StringVar(&o.BuildSrc, "source", "", "single-file guard source to compile, relative to -workspace")
	fs.StringVar(&o.BuildLang, "language", "", "language of -source: rust|c|cpp")
	fs.StringVar(&o.DigPreset, "dig-preset", "", "one-click Dig preset (scan_smoke, secrets, …)")
	fs.StringVar(&o.GuardPack, "guard-pack", "", "guard pack config (with -wasm) or pack to run")
	fs.StringVar(&o.Package, "package", "", "Dig package: scan|audit|deep (default from preset/pack, else scan)")
	fs.StringVar(&o.Title, "title", "", "campaign title")
	fs.StringVar(&planOut, "plan-out", "", "also write plan JSON to this file")
	fs.StringVar(&markdownOut, "markdown-out", "", "write the PR comment / job summary markdown to this file")
	fs.StringVar(&githubOutput, "github-output", "", "append step outputs here (pass $GITHUB_OUTPUT)")
	var g GateOptions
	fs.StringVar(&g.BaseURL, "hackme-url", "", "gate mode: Orders/node base URL (https)")
	fs.StringVar(&g.CampaignID, "campaign-id", "", "gate mode: campaign to wait for")
	fs.DurationVar(&g.Timeout, "gate-timeout", 30*time.Minute, "gate mode: max wait for the campaign to finish")
	// Five seconds is enough to notice a finished campaign. Twenty left the job
	// idle after the gate had already passed.
	fs.DurationVar(&g.Poll, "gate-poll", 5*time.Second, "gate mode: pulse poll interval")
	fs.IntVar(&g.MaxCritical, "max-critical", 0, "gate mode: allowed crash-class critical findings")
	fs.IntVar(&g.MaxSeverityScore, "max-severity-score", 0, "gate mode: allowed crash-class severity score (0 fails on any crash-class finding)")
	fs.IntVar(&g.MaxHigh, "max-high", 0, "gate mode: allowed crash-class high findings")
	fs.IntVar(&g.MinRunsDone, "min-runs-done", -1, "gate mode: required runs; -1 (default) treats budget_runs as a ceiling and passes a time-boxed campaign that ran its full window")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected arguments: %v\n", fs.Args())
		return 2
	}
	mode := strings.ToLower(strings.TrimSpace(o.Mode))
	if mode == modeGate {
		g.Token = os.Getenv(reportTokenEnv)
		return runGate(g, markdownOut, githubOutput, stdout, stderr)
	}
	if mode == modeHuntRegress {
		return runHuntRegress(g, baselineIDFlag, o.Title, ciLabelFlag, publishLabel, huntCommitFlag, huntGitURLFlag, markdownOut, githubOutput, stdout, stderr)
	}
	publish := mode == modePublish
	var api *gateClient
	var poolCreds poolPublishCreds
	publishTarget, err := normalizePublishTarget(publishTargetFlag)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	if publish {
		// Everything that can refuse a publish is checked before any build work.
		if err := checkPublishAllowed(PublishGuard{
			Event:        githubEventName(),
			RefType:      os.Getenv("GITHUB_REF_TYPE"),
			RefProtected: os.Getenv("HFA_REF_PROTECTED"),
			PRLabels:     os.Getenv("HFA_PR_LABELS"),
			PublishLabel: publishLabel,
			HeadRepo:     os.Getenv("HFA_HEAD_REPO"),
			BaseRepo:     os.Getenv("HFA_BASE_REPO"),
		}); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 2
		}
		switch publishTarget {
		case publishTargetNode:
			if strings.TrimSpace(os.Getenv(ciTokenEnv)) == "" {
				fmt.Fprintf(stderr, "error: publish needs %s (scoped Orders CI token)\n", ciTokenEnv)
				return 2
			}
		case publishTargetPool:
			// Resolved before any build work so a missing secret fails in seconds.
			c, err := poolCredsFromEnv(ownerRefFlag, os.Getenv)
			if err != nil {
				fmt.Fprintln(stderr, "error:", err)
				return 2
			}
			poolCreds = c
		}
		if err := validateGateTiming(g); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 2
		}
		c, err := newAPIClient(g.BaseURL)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 2
		}
		api = c
		o.Mode = modeDryRun // build + gate the wasm exactly like a dry-run first
	}

	if o.Workspace == "" {
		wd, err := os.Getwd()
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 2
		}
		o.Workspace = wd
	}
	if o.HackmeRoot == "" {
		o.HackmeRoot = fuzzingcli.DiscoverRepoRoot()
	}
	tmp, err := os.MkdirTemp("", "hackme-fuzz-action-")
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	defer os.RemoveAll(tmp)
	o.TmpDir = tmp

	ctx, cancel := context.WithTimeout(context.Background(), runTimeout)
	defer cancel()
	plan, err := BuildPlan(ctx, o)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		if errors.Is(err, errUsage) {
			return 2
		}
		return 1
	}

	b, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	b = append(b, '\n')
	if _, err := stdout.Write(b); err != nil {
		return 1
	}
	if planOut != "" {
		if err := os.WriteFile(planOut, b, 0o644); err != nil {
			fmt.Fprintln(stderr, "error: write plan:", err)
			return 1
		}
	}
	if markdownOut != "" && !publish {
		if err := os.WriteFile(markdownOut, []byte(RenderMarkdown(plan)), 0o644); err != nil {
			fmt.Fprintln(stderr, "error: write markdown:", err)
			return 1
		}
	}
	if githubOutput != "" {
		if err := appendFile(githubOutput, func(w io.Writer) error { return writeOutputs(w, Outputs(plan)) }); err != nil {
			fmt.Fprintln(stderr, "error: write outputs:", err)
			return 1
		}
	}
	if !plan.OK() {
		fmt.Fprintln(stderr, "wasm rejected by the pool gate:", plan.Wasm.Error)
		if publish {
			fmt.Fprintln(stderr, "nothing was published")
		}
		return 1
	}
	if publish {
		return runPublish(api, plan, g, o.Title, ciLabelFlag, publishTarget, poolCreds, markdownOut, githubOutput, stdout, stderr)
	}
	return 0
}

// runPublish creates the Dig order and waits for its gate in one process, so
// the per-campaign report token never leaves it (no output, no log).
func runPublish(api *gateClient, plan *Plan, g GateOptions, title, label, publishTarget string, poolCreds poolPublishCreds, markdownOut, githubOutput string, stdout, stderr io.Writer) int {
	body, err := publishBody(plan, cleanTitle(title, fuzzingcli.GuardPack{}, false), label)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	pctx, pcancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer pcancel()
	var created *ciDigResp
	if publishTarget == publishTargetPool {
		created, err = publishPoolDig(pctx, api, poolCreds, body, planBudgetHMC(plan))
	} else {
		created, err = publishDig(pctx, api, os.Getenv(ciTokenEnv), body)
	}
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		if errors.Is(err, errUsage) {
			return 2
		}
		return 1
	}
	if created.Replayed {
		fmt.Fprintf(stdout, "re-used campaign %s from this run's earlier attempt (package %s, guard sha256 %s) — nothing was charged again\n",
			created.CampaignID, plan.DigPackage, plan.Wasm.SHA256)
	} else {
		fmt.Fprintf(stdout, "published campaign %s (package %s, guard sha256 %s)\n", created.CampaignID, plan.DigPackage, plan.Wasm.SHA256)
	}
	if created.Pending {
		fmt.Fprintln(stdout, "escrow is pending inclusion; waiting for the campaign to launch before the gate")
	}
	if githubOutput != "" {
		if err := appendFile(githubOutput, func(w io.Writer) error {
			return writeOutputs(w, [][2]string{{"campaign-id", created.CampaignID}})
		}); err != nil {
			fmt.Fprintln(stderr, "error: write outputs:", err)
			return 1
		}
	}
	g.CampaignID = created.CampaignID
	g.Token = created.ReportToken
	return runGate(g, markdownOut, githubOutput, stdout, stderr)
}

func validateGateTiming(g GateOptions) error {
	if g.Timeout <= 0 || g.Timeout > maxGateWait || g.Poll <= 0 || g.Poll > g.Timeout {
		return fmt.Errorf("gate-timeout must be in (0, %s] and gate-poll in (0, gate-timeout]", maxGateWait)
	}
	if g.MaxCritical < 0 || g.MaxHigh < 0 || g.MaxSeverityScore < 0 || g.MinRunsDone < -1 {
		return fmt.Errorf("max-critical/max-high/max-severity-score must be >= 0, min-runs-done >= -1")
	}
	return nil
}

// maxGateWait stays under GitHub's 6h job limit.
const maxGateWait = 6 * time.Hour

func runGate(g GateOptions, markdownOut, githubOutput string, stdout, stderr io.Writer) int {
	if err := validateGateTiming(g); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	c, err := newGateClient(g)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	res, err := WaitGate(context.Background(), c, g)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	b, _ := json.MarshalIndent(res, "", "  ")
	_, _ = stdout.Write(append(b, '\n'))
	if markdownOut != "" {
		if err := os.WriteFile(markdownOut, []byte(RenderGateMarkdown(res)), 0o644); err != nil {
			fmt.Fprintln(stderr, "error: write markdown:", err)
			return 1
		}
	}
	if githubOutput != "" {
		if err := appendFile(githubOutput, func(w io.Writer) error { return writeOutputs(w, GateOutputs(res)) }); err != nil {
			fmt.Fprintln(stderr, "error: write outputs:", err)
			return 1
		}
	}
	if !res.OK() {
		fmt.Fprintln(stderr, "gate did not pass:", strings.Join(res.Reasons, "; "))
		return 1
	}
	return 0
}
