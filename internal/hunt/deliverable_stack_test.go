package hunt

import (
	"strings"
	"testing"
)

func TestSanitizeCrashStackRedactsPaths(t *testing.T) {
	blob := strings.Join([]string{
		"ERROR: AddressSanitizer: heap-buffer-overflow",
		"    #0 0x4c3a11 in parse /var/lib/hackme/hunt-repos/secret/parser.c:12",
		"    #1 0x401000 in LLVMFuzzerTestOneInput /tmp/customer/fuzz.c:4",
		"    #2 0x7f00 in main harness.bin+0x12",
		"SUMMARY: AddressSanitizer: heap-buffer-overflow",
	}, "\n")
	got := SanitizeCrashStack(blob)
	if len(got) != 3 {
		t.Fatalf("frames=%v", got)
	}
	joined := strings.Join(got, "\n")
	for _, leak := range []string{"/var/lib", "/tmp/customer", "hunt-repos", "secret"} {
		if strings.Contains(joined, leak) {
			t.Fatalf("path leaked %q in %q", leak, joined)
		}
	}
	if !strings.Contains(joined, "parser.c:12") || !strings.Contains(joined, "fuzz.c:4") {
		t.Fatalf("basename missing: %q", joined)
	}
}

func TestPortableHuntReproCmdRejectsJunk(t *testing.T) {
	if PortableHuntReproCmd("") != "" || PortableHuntReproCmd("zz") != "" || PortableHuntReproCmd("abc") != "" {
		t.Fatal("invalid hex must not produce a repro")
	}
	if PortableHuntReproCmd("../etc/passwd") != "" {
		t.Fatal("path must not produce a repro")
	}
	got := PortableHuntReproCmd("0a0b")
	if !strings.Contains(got, "./harness.bin") || strings.Contains(got, "/") && strings.Contains(got, "tmp") {
		t.Fatalf("repro=%q", got)
	}
	if strings.Contains(got, "/var/") || strings.Contains(got, "hunt-repos") {
		t.Fatalf("repro leaked a path: %q", got)
	}
}

func TestDeliverablePortableRequiresProof(t *testing.T) {
	if DeliverablePortable(false, true, false, false) {
		t.Fatal("unproven coverage must not be portable")
	}
	if DeliverablePortable(true, false, false, false) {
		t.Fatal("unminimized corpus must not be portable")
	}
	if DeliverablePortable(true, true, true, false) {
		t.Fatal("sealed campaign must not be portable")
	}
	if DeliverablePortable(true, true, false, true) {
		t.Fatal("missing public crash stack must not be portable")
	}
	if !DeliverablePortable(true, true, false, false) {
		t.Fatal("proven minimized public bundle should be portable")
	}
}
