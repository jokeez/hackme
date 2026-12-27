package hunt

import "testing"

func TestParseLocalAutorunState(t *testing.T) {
	st := ParseLocalAutorunState(map[string]any{
		"hunt_local_iterations": 4000,
		"hunt_local_done":       true,
		"hunt_local_verdict":    "CLEAN",
	})
	if st.IterationsDone != 4000 || !st.Completed || st.Verdict != "CLEAN" {
		t.Fatalf("st=%+v", st)
	}
}

func TestLocalAutorunStateRoundTrip(t *testing.T) {
	st := LocalAutorunState{IterationsDone: 100, CrashesFound: 2, Verdict: "INFORMATIONAL", StartedAt: 1, LastTickAt: 2}
	m := LocalAutorunStateToSummary(nil, st)
	st2 := ParseLocalAutorunState(m)
	if st2.IterationsDone != 100 || st2.CrashesFound != 2 || st2.Verdict != "INFORMATIONAL" {
		t.Fatalf("st2=%+v", st2)
	}
}

func TestHuntRunOptionsFromConfig(t *testing.T) {
	cfg := map[string]any{"hunt_detect_leaks": true, "mutator_dict": []byte("{")}
	opts := HuntRunOptionsFromConfig(cfg)
	if !opts.DetectLeaks || len(opts.MutatorDict) == 0 {
		t.Fatalf("opts=%+v", opts)
	}
	if opts.Runner == nil || !opts.FailClosed || opts.PersistentBatch {
		t.Fatalf("local byte Hunt must isolate and fail closed: %+v", opts)
	}
}

func TestLocalCoverageTickIncompleteRejectsShortWall(t *testing.T) {
	if err := localCoverageTickIncomplete(EngineShardResult{Ran: false, SkippedReason: "lf_wall_short"}); err == nil {
		t.Fatal("lf_wall_short must not become a CLEAN local Hunt tick")
	}
	if err := localCoverageTickIncomplete(EngineShardResult{Ran: false}); err == nil {
		t.Fatal("a skipped coverage tick with no reason must fail closed")
	}
	if err := localCoverageTickIncomplete(EngineShardResult{Ran: true}); err != nil {
		t.Fatalf("a completed wall must proceed: %v", err)
	}
	if err := localCoverageTickIncomplete(EngineShardResult{Ran: false, CrashFiles: []string{"crash-1"}}); err != nil {
		t.Fatalf("crash files must still be classified: %v", err)
	}
}
