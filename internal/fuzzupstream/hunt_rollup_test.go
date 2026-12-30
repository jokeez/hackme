package fuzzupstream

import "testing"

func TestFinishHuntRollupPartialInfraIsNotClean(t *testing.T) {
	rollup := &RollupReport{
		Verdict:      "CLEAN",
		CleanTargets: []string{"parsello"},
		BuildErrors:  []string{"cj5 hunt: fuzzupstream: hunt exec failed (1 infra errors, 10649 successful execs)"},
		Targets:      []HuntReport{{TargetID: "parsello", Verdict: "CLEAN", Iterations: 10672}},
	}
	if err := finishHuntRollup(rollup); err != nil {
		t.Fatal(err)
	}
	if rollup.Verdict != "ERROR" {
		t.Fatalf("partial infra verdict %q, want ERROR", rollup.Verdict)
	}
	if rollup.Summary == "" || rollup.Summary == "CLEAN — no ASAN crash in budget. Publish as methodology case study." {
		t.Fatalf("partial infra summary %q", rollup.Summary)
	}
}

func TestFinishHuntRollupInformationalSetsVerdict(t *testing.T) {
	rollup := &RollupReport{
		Verdict:              "CLEAN",
		InformationalTargets: []string{"jsmn"},
		Targets:              []HuntReport{{TargetID: "jsmn", Verdict: "INFORMATIONAL"}},
	}
	if err := finishHuntRollup(rollup); err != nil {
		t.Fatal(err)
	}
	if rollup.Verdict != "INFORMATIONAL" {
		t.Fatalf("verdict %q, want INFORMATIONAL", rollup.Verdict)
	}
}

func TestFinishHuntRollupCVEKeepsHoldWhenPeerFailed(t *testing.T) {
	rollup := &RollupReport{
		Verdict:       "CVE_CANDIDATE",
		CVECandidates: []string{"cjson"},
		BuildErrors:   []string{"cj5 hunt: exec failed"},
		Targets:       []HuntReport{{TargetID: "cjson", Verdict: "CVE_CANDIDATE"}},
	}
	if err := finishHuntRollup(rollup); err != nil {
		t.Fatal(err)
	}
	if rollup.Verdict != "CVE_CANDIDATE" {
		t.Fatalf("verdict %q, want CVE_CANDIDATE", rollup.Verdict)
	}
}
