package fuzzengine

import "fmt"

const (
	FindingInvariantBreak     = "invariant_break"
	FindingInvariantFailClose = "invariant_fail_close"
)

// IsInvariantSemantics reports Dig invariant campaigns. Default Dig stays detector.
func IsInvariantSemantics(cfg map[string]any) bool {
	return ParseCheckSemantics(cfg) == SemanticsInvariant
}

// IsInvariantClass reports the coordinator-checked Dig invariant finding types.
// These are not crash-class and not a proof the program is correct.
func IsInvariantClass(findingType string) bool {
	switch findingType {
	case FindingInvariantBreak, FindingInvariantFailClose:
		return true
	default:
		return false
	}
}

// WellFormedCheckRet is true only for the ABI answers 0 and 1.
func WellFormedCheckRet(checkRet int32) bool {
	return checkRet == 0 || checkRet == 1
}

// ClassifyInvariant maps a rechecked invariant exec to a finding class.
// Timeout, trap, or a return other than 0/1 fail-closes. A 0 return is a break.
func ClassifyInvariant(input uint64, checkRet int32, trap string) (findingType, severity, title string) {
	if trap != "" || !WellFormedCheckRet(checkRet) {
		return FindingInvariantFailClose, "medium",
			fmt.Sprintf("invariant check fail-closed for input 0x%x", input)
	}
	return FindingInvariantBreak, "medium",
		fmt.Sprintf("invariant failed: malformed state/output for input 0x%x", input)
}
