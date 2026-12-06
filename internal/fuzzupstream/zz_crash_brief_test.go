package fuzzupstream

import (
	"encoding/json"
	"strings"
	"testing"

	"hackme/internal/crashexplain"
)

// A finding must carry the human brief through serialization, because the JSON
// is what the site and the upstream report are built from. If the explanation
// only exists in memory on the build host it does not exist at all.
func TestCrashFindingCarriesBriefThroughJSON(t *testing.T) {
	raw := strings.Join([]string{
		"==9==ERROR: AddressSanitizer: heap-buffer-overflow on address 0x602000000014 at pc 0x4f1a2b bp 0x7f sp 0x7f",
		"READ of size 4 at 0x602000000014 thread T0",
		"    #0 0x4f1a2a in cfg_read_u32 /src/cfgpack/reader.c:412:9",
		"    #1 0x4e9c01 in LLVMFuzzerTestOneInput /src/harness.c:21:3",
		"",
		"0x602000000014 is located 2 bytes to the right of 16-byte region [0x602000000000,0x602000000010)",
		"allocated by thread T0 here:",
		"    #0 0x49d2b1 in malloc /llvm/compiler-rt/lib/asan/asan_malloc_linux.cpp:69:3",
		"    #1 0x4f0a04 in cfg_alloc_section /src/cfgpack/parse.c:61:16",
		"",
		"SUMMARY: AddressSanitizer: heap-buffer-overflow /src/cfgpack/reader.c:412:9 in cfg_read_u32",
	}, "\n")

	ex := crashexplain.Explain(raw, crashexplain.Options{})
	cf := CrashFinding{
		TargetID:    "cfgpack",
		Sanitizer:   raw,
		Explanation: &ex,
		Brief:       ex.Report(crashexplain.ReportOptions{Target: "cfgpack", Input: []byte("CFG\x01\xff")}),
	}

	blob, err := json.Marshal(cf)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var back CrashFinding
	if err := json.Unmarshal(blob, &back); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if back.Explanation == nil {
		t.Fatal("explanation did not survive the round trip")
	}
	if back.Explanation.Crash == nil || back.Explanation.Crash.Function != "cfg_read_u32" {
		t.Fatalf("crash frame lost: %+v", back.Explanation.Crash)
	}
	if back.Explanation.Region.Size != 16 || back.Explanation.Region.Offset != 2 {
		t.Fatalf("region lost: %+v", back.Explanation.Region)
	}
	for _, want := range []string{"cfg_read_u32", "16-byte buffer", "Why", "Input (5 bytes)"} {
		if !strings.Contains(back.Brief, want) {
			t.Fatalf("brief missing %q:\n%s", want, back.Brief)
		}
	}
}

// A finding with no explanation must serialize without empty scaffolding, so old
// consumers of the JSON see exactly what they saw before.
func TestFindingWithoutExplanationStaysClean(t *testing.T) {
	blob, err := json.Marshal(CrashFinding{TargetID: "x"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, absent := range []string{"explanation", "brief"} {
		if strings.Contains(string(blob), absent) {
			t.Fatalf("%q should be omitted when unset: %s", absent, blob)
		}
	}
}
