package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readRepoFile(t *testing.T, parts ...string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(parts...))
	if err != nil {
		t.Fatalf("read %s: %v", filepath.Join(parts...), err)
	}
	return string(b)
}

func TestBugBountyPolicyLocksCurrentProgramRules(t *testing.T) {
	security := readRepoFile(t, "SECURITY.md")
	bounty := readRepoFile(t, "docs", "BUG_BOUNTY.md")
	page := readRepoFile(t, "web", "site", "security-rewards.html")
	docsSec := readRepoFile(t, "docs", "SECURITY.md")
	specSec := readRepoFile(t, "spec", "SECURITY.md")
	notes := readRepoFile(t, "web", "site", "security-notes.html")

	if strings.Contains(security, "200 HMC/month") || strings.Contains(security, "~200 HMC") {
		t.Fatal("SECURITY.md still publishes a 200 HMC monthly cap")
	}
	if strings.Contains(security, "1–200 HMC** per issue, ~200") {
		t.Fatal("SECURITY.md still describes the old 200 HMC monthly program")
	}

	for _, doc := range []struct {
		name, body string
	}{
		{"SECURITY.md", security},
		{"docs/BUG_BOUNTY.md", bounty},
		{"web/site/security-rewards.html", page},
	} {
		need := []string{
			"exchange",
			"Hunt",
			"escrow",
			"HMC-719006d93916ad52",
			"500 HMC",
		}
		for _, s := range need {
			if !strings.Contains(doc.body, s) {
				t.Errorf("%s missing required program text %q", doc.name, s)
			}
		}
		if strings.Contains(doc.body, "miner payout disputes") {
			t.Errorf("%s still uses the over-broad 'miner payout disputes' exclusion", doc.name)
		}
		if !strings.Contains(doc.body, "HMC-91fe007e4036c602") {
			t.Errorf("%s must name the miner wallet that must never pay bounties", doc.name)
		}
	}

	if !strings.Contains(strings.ToLower(bounty), "never truncate") {
		t.Error("docs/BUG_BOUNTY.md must forbid truncating payout addresses")
	}
	if !strings.Contains(bounty, "wait until the next month") {
		t.Error("docs/BUG_BOUNTY.md must say accepted capped findings wait until the next month")
	}
	if !strings.Contains(bounty, "inputs_hex") || !strings.Contains(bounty, "synth_include") {
		t.Error("docs/BUG_BOUNTY.md must publish Hunt fail-closed limits")
	}
	if !strings.Contains(bounty, "v1.2.0") {
		t.Error("docs/BUG_BOUNTY.md must state that published Action v1.2.0 is the node/CI-token path")
	}
	if !strings.Contains(bounty, "v1.2.1") {
		t.Error("docs/BUG_BOUNTY.md must state that the hub payer path is Action v1.2.1 or newer")
	}
	if strings.Contains(bounty, "not a claim that Action v1.2.0 already speaks that hub path") {
		t.Error("docs/BUG_BOUNTY.md still describes hub CI Hunt as if v1.2.1 did not exist")
	}
	if !strings.Contains(bounty, "support@hackme.tech") {
		t.Error("docs/BUG_BOUNTY.md must use the real report channel")
	}
	if !strings.Contains(bounty, "/pool/coordinator/") || !strings.Contains(bounty, "/api/") {
		t.Error("docs/BUG_BOUNTY.md must name live API prefixes")
	}

	if strings.Contains(specSec, "does not have separate authentication") {
		t.Fatal("spec/SECURITY.md still says POST /api/tasks has no authentication")
	}
	if !strings.Contains(docsSec, "POST /api/tasks` requires developer authentication") && !strings.Contains(docsSec, "POST /api/tasks requires developer") {
		if !strings.Contains(docsSec, "requires developer auth") {
			t.Fatal("docs/SECURITY.md must say POST /api/tasks requires developer auth")
		}
	}
	if !strings.Contains(docsSec, "not** localhost-only") && !strings.Contains(docsSec, "not localhost-only") {
		t.Fatal("docs/SECURITY.md must say the live hub API is public, not localhost-only")
	}
	if strings.Contains(notes, "optional fail-closed startup") {
		t.Fatal("security-notes.html still describes coordinator admin-token require as optional")
	}
}
