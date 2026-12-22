package poolfuzz

import (
	"os"
	"strconv"
	"strings"
)

// Hunt coverage stall stops a campaign that has stopped finding new coordinator
// showmap edges. Fingerprint buckets and worker edges_touched are not consulted.
// Dig campaigns are unchanged. HACKME_HUNT_COVERAGE_STALL=0 disables the stop.

func huntCoverageStallEnabled() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_HUNT_COVERAGE_STALL")))
	return v != "0" && v != "off" && v != "false" && v != "no"
}

func huntCoverageStallWarmup(budgetRuns int) int {
	if n := envPositiveInt("HACKME_HUNT_COVERAGE_STALL_WARMUP"); n > 0 {
		return n
	}
	warm := 64
	if budgetRuns/10 > warm {
		warm = budgetRuns / 10
	}
	return warm
}

func huntCoverageStallWindow(budgetRuns int) int {
	if n := envPositiveInt("HACKME_HUNT_COVERAGE_STALL_RUNS"); n > 0 {
		return n
	}
	win := 64
	if budgetRuns/8 > win {
		win = budgetRuns / 8
	}
	return win
}

func envPositiveInt(key string) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// noteHuntCoverageProgress updates peak coverage and returns whether the Hunt
// campaign should complete because coverage stopped growing.
func noteHuntCoverageProgress(cfg map[string]any, summary map[string]any, budgetRuns, done, edges, crashes int) bool {
	if summary == nil || !IsHuntCampaign(cfg) || !huntCoverageStallEnabled() {
		return false
	}
	peak := intFromJSON(summary["coverage_edges_peak"])
	gainRuns := intFromJSON(summary["coverage_gain_runs"])
	gainCrashes := intFromJSON(summary["coverage_gain_crashes"])
	if edges > peak || crashes > gainCrashes || gainRuns == 0 && done > 0 {
		if edges > peak {
			summary["coverage_edges_peak"] = edges
		} else if _, ok := summary["coverage_edges_peak"]; !ok {
			summary["coverage_edges_peak"] = edges
		}
		summary["coverage_gain_runs"] = done
		summary["coverage_gain_crashes"] = crashes
		summary["coverage_stalled"] = false
		return false
	}
	if edges > intFromJSON(summary["coverage_edges_peak"]) {
		summary["coverage_edges_peak"] = edges
	}
	warm := huntCoverageStallWarmup(budgetRuns)
	window := huntCoverageStallWindow(budgetRuns)
	if done < warm || done-gainRuns < window {
		summary["coverage_stalled"] = false
		return false
	}
	summary["coverage_stalled"] = true
	summary["complete_reason"] = "coverage_stalled"
	summary["coverage_stall_runs"] = done - gainRuns
	return true
}
