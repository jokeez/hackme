package fuzzingcli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every guard pack must say what its return value means. A campaign that runs a
// property guard under detector semantics inverts every finding — a correct
// accept is reported as a security violation — so an unstated value is not a
// harmless default.
func TestEveryPackDeclaresCheckSemantics(t *testing.T) {
	// Pinned deliberately: changing one of these changes what a customer is told
	// a finding means, so it should never happen as a side effect.
	want := map[string]string{
		"secrets":         "detector",
		"script_bounds":   "detector",
		"filter_utf8":     "detector",
		"parser_expat":    "detector",
		"bounds_smoke":    "property",
		"overflow_smoke":  "property",
		"state_smoke":     "property",
		"malformed_state": "invariant",
	}
	for id, pack := range guardPacks {
		got := strings.TrimSpace(pack.CheckSemantics)
		if got == "" {
			t.Errorf("pack %q does not declare CheckSemantics", id)
			continue
		}
		if got != "detector" && got != "property" && got != "invariant" {
			t.Errorf("pack %q: CheckSemantics %q is neither detector, property, nor invariant", id, got)
		}
		if w, ok := want[id]; ok && got != w {
			t.Errorf("pack %q: semantics changed to %q, want %q — this changes what customers are told", id, got, w)
		}
	}
}

// The declaration has to match the guard it describes. A property guard returns
// 1 for a value it accepts; a detector returns 1 for something it found.
func TestDeclaredSemanticsMatchTheGuardSource(t *testing.T) {
	root := repoRootForTest(t)
	for id, pack := range guardPacks {
		if pack.SourceRelPath == "" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(root, pack.SourceRelPath))
		if err != nil {
			t.Logf("pack %q: source unreadable (%v), skipping", id, err)
			continue
		}
		src := strings.ToLower(string(b))
		detects := strings.Contains(src, "detect") || strings.Contains(src, "violat")
		accepts := strings.Contains(src, "accept only") || strings.Contains(src, "allow only") ||
			strings.Contains(src, "require that")

		switch strings.TrimSpace(pack.CheckSemantics) {
		case "detector":
			if !detects {
				t.Errorf("pack %q declares detector semantics but %s never detects or names a violation",
					id, pack.SourceRelPath)
			}
		case "property":
			if !accepts {
				t.Errorf("pack %q declares property semantics but %s does not state what it accepts",
					id, pack.SourceRelPath)
			}
		case "invariant":
			if !strings.Contains(src, "well-formed") && !strings.Contains(src, "malformed") {
				t.Errorf("pack %q declares invariant semantics but %s does not name a well-formed/malformed check",
					id, pack.SourceRelPath)
			}
		}
	}
}

func repoRootForTest(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6; i++ {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		dir = filepath.Dir(dir)
	}
	t.Skip("repo root not found")
	return ""
}
