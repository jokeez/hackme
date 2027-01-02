// Command oss_cve_hunt runs real upstream OSS CVE fuzzing (ASAN + mutation).
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"hackme/internal/fuzzupstream"
	"hackme/internal/hunt"
)

// ossResearchHuntMustIsolate is true on the minting hub/coordinator and whenever
// Hunt isolate STRICT is on (the default). A local research CLI may opt out with
// HACKME_HUNT_ISOLATE_STRICT=0 only when it is not the minting hub.
func ossResearchHuntMustIsolate() bool {
	hub := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_CHAIN_MINTING_HUB")))
	switch hub {
	case "1", "true", "yes", "on":
		return true
	}
	return hunt.IsolateStrict()
}

func main() {
	repo := flag.String("repo", os.Getenv("HACKME_REPO_ROOT"), "repo root")
	out := flag.String("out", "", "output directory")
	targets := flag.String("targets", "all", "comma-separated target ids or all")
	budget := flag.Int("budget", 0, "iterations per target")
	timeLimit := flag.Int("time-limit", 0, "time limit seconds (per target unless HACKME_OSS_SHARE_WALL=1)")
	priority := flag.Int("priority-max", 0, "only targets with priority <= N (0=all)")
	shareWall := flag.Bool("share-wall", false, "divide time-limit across targets (or set HACKME_OSS_SHARE_WALL=1)")
	flag.Parse()

	if *repo == "" {
		wd, _ := os.Getwd()
		*repo = wd
	}
	opts := fuzzupstream.HuntOptions{
		RepoRoot:         *repo,
		OutDir:           *out,
		TargetIDs:        fuzzupstream.TargetIDsFromFlags(*targets),
		BudgetIterations: *budget,
		TimeLimitSec:     *timeLimit,
		PriorityMax:      *priority,
		ShareWall:        *shareWall || fuzzupstream.ShareWallFromEnv(),
		MutatorDictFn:    hunt.MutatorDictForTarget,
		HarnessVariant:   fuzzupstream.HarnessVariantFromEnv(),
		ExecErrorLog:     os.Stderr,
	}
	if ossResearchHuntMustIsolate() {
		opts.RequireIsolate = true
		opts.FailClosed = true
		opts.Runner = hunt.IsolatedHarnessRunner()
	}
	rollup, err := fuzzupstream.RunHunt(context.Background(), opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "oss_cve_hunt: %v\n", err)
		os.Exit(2)
	}
	fmt.Printf("verdict=%s out=%s\n", rollup.Verdict, rollup.OutDir)
	fmt.Printf("summary: %s\n", rollup.Summary)
	if len(rollup.CVECandidates) > 0 {
		fmt.Printf("CVE candidates: %v\n", rollup.CVECandidates)
		for _, tr := range rollup.Targets {
			for _, c := range tr.Crashes {
				if !fuzzupstream.IsSecuritySanitizer(c.Sanitizer) {
					continue
				}
				fmt.Printf("  [%s] %s input_len=%d iter=%d\n", c.TargetID, c.Sanitizer, c.InputLen, c.Iteration)
			}
		}
		os.Exit(1)
	}
	if len(rollup.BuildErrors) > 0 {
		for _, e := range rollup.BuildErrors {
			fmt.Fprintf(os.Stderr, "build error: %s\n", e)
		}
		os.Exit(3)
	}
}
