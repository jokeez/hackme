package main

import (
	"os"
	"path/filepath"
	"strings"

	"hackme/internal/fuzzengine"
	"hackme/internal/fuzzexplain"
	"hackme/internal/fuzzingcli"
)

// guardInvariant pulls the rule a guard enforces out of its Rust source, so a
// report can quote the customer's own condition back to them instead of
// describing it.
//
// It takes the comment lines immediately above the check entry point plus the
// first condition inside it. That is the shape every pack guard in this repo
// has, and when the shape does not hold it returns nothing rather than a
// mangled quote: fuzzexplain already states an absent invariant as a limit.
func guardInvariant(repoRoot, sourceRelPath string) string {
	if strings.TrimSpace(sourceRelPath) == "" {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(repoRoot, sourceRelPath))
	if err != nil {
		return ""
	}
	lines := strings.Split(string(b), "\n")
	entry := -1
	for i, ln := range lines {
		if strings.Contains(ln, "pub extern \"C\" fn check") {
			entry = i
			break
		}
	}
	if entry < 0 {
		return ""
	}
	var notes []string
	// A detector guard states its purpose in the file's //! header rather than in
	// an accept condition, so without this the "Your rule" row was empty for
	// every detector pack — which is most of them.
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if !strings.HasPrefix(t, "//!") {
			if strings.HasPrefix(t, "//") || t == "" {
				continue
			}
			break
		}
		if t = strings.TrimSpace(strings.TrimPrefix(t, "//!")); t != "" {
			notes = append(notes, t)
		}
	}
	for i := entry + 1; i < len(lines) && i <= entry+8; i++ {
		t := strings.TrimSpace(lines[i])
		if strings.HasPrefix(t, "//") {
			t = strings.TrimSpace(strings.TrimPrefix(t, "//"))
			if t != "" {
				notes = append(notes, t)
			}
			continue
		}
		if strings.HasPrefix(t, "if ") {
			cond := strings.TrimSuffix(strings.TrimSpace(strings.TrimPrefix(t, "if ")), "{")
			cond = strings.TrimSpace(cond)
			if cond != "" && !strings.Contains(cond, "<= 0") && !strings.Contains(cond, "is_empty") {
				notes = append(notes, "Condition: "+cond)
			}
			break
		}
	}
	return strings.TrimSpace(strings.Join(notes, " "))
}

// declaredSemantics maps a pack's declaration onto the vocabulary fuzzexplain
// uses. The engine calls non-detector mode "pow_gate"; for a customer-facing
// report the useful name is what it actually tests, a property.
func declaredSemantics(packID string) fuzzexplain.Semantics {
	p, err := fuzzingcli.GuardPackFor(packID)
	if err != nil {
		return ""
	}
	switch strings.TrimSpace(strings.ToLower(p.CheckSemantics)) {
	case "detector":
		return fuzzexplain.SemDetector
	case "property":
		return fuzzexplain.SemProperty
	}
	return ""
}

// campaignSemantics reads the semantics the finding was recorded under. An older
// finding has none, and that stays empty so the report does not assert one.
func campaignSemantics(detail map[string]any) fuzzexplain.Semantics {
	if detail == nil {
		return ""
	}
	switch strings.TrimSpace(strings.ToLower(toString(detail["check_semantics"]))) {
	case string(fuzzengine.SemanticsDetector):
		return fuzzexplain.SemDetector
	case string(fuzzengine.SemanticsPoWGate):
		// pow_gate requires check to return 1, so a zero is the finding — which
		// is what "property" means to a reader.
		return fuzzexplain.SemProperty
	case string(fuzzengine.SemanticsInvariant):
		return fuzzexplain.SemProperty
	}
	return ""
}

// buildFindingBrief assembles the customer-facing explanation for one finding.
func buildFindingBrief(repoRoot string, f fuzzFinding, packID string) *fuzzexplain.Explanation {
	var title, invariant string
	if p, err := fuzzingcli.GuardPackFor(packID); err == nil {
		title = p.Title
		invariant = guardInvariant(repoRoot, p.SourceRelPath)
	}
	mode := ""
	if f.Detail != nil {
		mode = strings.TrimSpace(toString(f.Detail["input_mode"]))
	}
	native := strings.EqualFold(strings.TrimSpace(f.FindingType), "native_crash")
	if f.Detail != nil {
		trap := strings.ToLower(strings.TrimSpace(toString(f.Detail["trap"])))
		if strings.HasPrefix(trap, "hunt_crash:") || strings.TrimSpace(toString(f.Detail["upstream_target_id"])) != "" {
			native = true
		}
	}
	e := fuzzexplain.Explain(fuzzexplain.Request{
		FindingType:       f.FindingType,
		Severity:          f.Severity,
		Title:             f.Title,
		ReproCmd:          f.ReproCmd,
		Detail:            f.Detail,
		PackID:            packID,
		PackTitle:         title,
		Invariant:         invariant,
		Semantics:         campaignSemantics(f.Detail),
		DeclaredSemantics: declaredSemantics(packID),
		InputMode:         mode,
		NativeHunt:        native,
	})
	return &e
}

// reportRepoRoot locates the repository so a guard's source can be quoted. The
// report is generated inside a checkout; when it is not, the invariant is simply
// absent and fuzzexplain says so.
func reportRepoRoot() string {
	if v := strings.TrimSpace(os.Getenv("HACKME_REPO_ROOT")); v != "" {
		return v
	}
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}
	for i := 0; i < 6; i++ {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}
