package fuzzengine

import (
	"errors"
	"testing"
)

func TestEvalCheckHarnessErrorIsNotAFinding(t *testing.T) {
	pass, finding := EvalCheck(SemanticsDetector, 0, errors.New("sandbox: check_bytes memory write failed"))
	if pass || finding {
		t.Fatalf("harness error recorded as finding: pass=%v finding=%v", pass, finding)
	}
	if !IsHarnessRuntimeTrap("module closed") {
		t.Fatal("module closed must classify as harness")
	}
}
