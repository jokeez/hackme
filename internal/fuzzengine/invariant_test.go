package fuzzengine

import (
	"errors"
	"testing"
)

func TestParseCheckSemanticsInvariant(t *testing.T) {
	if ParseCheckSemantics(map[string]any{"check_semantics": "invariant"}) != SemanticsInvariant {
		t.Fatal("invariant must parse as SemanticsInvariant")
	}
	if ParseCheckSemantics(map[string]any{"check_semantics": "property"}) != SemanticsPoWGate {
		t.Fatal("legacy property must stay pow_gate")
	}
	if ParseCheckSemantics(map[string]any{"check_semantics": "detector"}) != SemanticsDetector {
		t.Fatal("detector changed")
	}
}

func TestEvalCheckInvariantHitMissFailClose(t *testing.T) {
	pass, finding := EvalCheck(SemanticsInvariant, 1, nil)
	if !pass || finding {
		t.Fatalf("hold: pass=%v finding=%v", pass, finding)
	}
	pass, finding = EvalCheck(SemanticsInvariant, 0, nil)
	if pass || !finding {
		t.Fatalf("break: pass=%v finding=%v", pass, finding)
	}
	pass, finding = EvalCheck(SemanticsInvariant, 2, nil)
	if pass || !finding {
		t.Fatalf("malformed return must fail closed: pass=%v finding=%v", pass, finding)
	}
	pass, finding = EvalCheck(SemanticsInvariant, -1, nil)
	if pass || !finding {
		t.Fatalf("negative return must fail closed: pass=%v finding=%v", pass, finding)
	}
	pass, finding = EvalCheck(SemanticsInvariant, 0, errors.New("context deadline exceeded"))
	if pass || !finding {
		t.Fatalf("timeout must fail closed: pass=%v finding=%v", pass, finding)
	}
	// Default detector still ignores harness traps (unchanged).
	pass, finding = EvalCheck(SemanticsDetector, 0, errors.New("context deadline exceeded"))
	if pass || finding {
		t.Fatalf("detector timeout policy changed: pass=%v finding=%v", pass, finding)
	}
}

func TestClassifyInvariantAndTriage(t *testing.T) {
	ft, sev, _ := ClassifyInvariant(0x8001, 0, "")
	if ft != FindingInvariantBreak || sev != "medium" {
		t.Fatalf("break: %s/%s", ft, sev)
	}
	ft, _, _ = ClassifyInvariant(1, 2, "")
	if ft != FindingInvariantFailClose {
		t.Fatalf("malformed: %s", ft)
	}
	ft, _, _ = ClassifyInvariant(1, 0, "context deadline exceeded")
	if ft != FindingInvariantFailClose {
		t.Fatalf("timeout class: %s", ft)
	}
	if IsCrashClass(FindingInvariantBreak) || IsCrashClass(FindingInvariantFailClose) {
		t.Fatal("invariant findings must not be crash-class")
	}
	if !IsInvariantClass(FindingInvariantBreak) || !IsCoverageNoise(FindingInvariantBreak) {
		t.Fatal("invariant_break should be a listed non-crash signal")
	}
	tr := ClassifyFinding(FindingInvariantBreak, "medium")
	if tr.Class != "invariant_signal" {
		t.Fatalf("triage class=%q", tr.Class)
	}
}
