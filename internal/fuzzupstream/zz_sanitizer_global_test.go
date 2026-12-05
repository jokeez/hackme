package fuzzupstream

import "testing"

// A global-buffer-overflow used to come back as "stack-buffer-overflow": the
// class table had no entry for it, so it fell through to a guess that looked
// for the bare word "stack" — which appears in the stack trace of every ASAN
// report ever printed. Found by fuzzing a parser with a planted global
// overflow and reading the label the pool put on it.
func TestASANGlobalOverflowIsNotCalledStack(t *testing.T) {
	// Shortened but faithful: the real report names the subtype on the ERROR
	// line and carries stack frames below it.
	blob := `==1643054==ERROR: AddressSanitizer: global-buffer-overflow on address 0x59f1596d72e0 at pc 0x59f158cc6d18
    #0 0x55 in __asan_memcpy
    #1 0x66 in kvcfg_parse kvcfg.c:72
SUMMARY: AddressSanitizer: global-buffer-overflow (/tmp/kvcfg_fuzzer+0xfed17) in __asan_memcpy
Shadow bytes around the buggy address:`

	got, ok := ClassifySanitizerOutput(blob)
	if !ok {
		t.Fatal("a global-buffer-overflow must classify")
	}
	if got.Subtype != "global-buffer-overflow" {
		t.Fatalf("subtype = %q, want global-buffer-overflow (this is how it got called stack)", got.Subtype)
	}
	if got.Class != "asan" || !got.Security {
		t.Fatalf("class=%q security=%v, want asan/true", got.Class, got.Security)
	}

	// The neighbours must keep working.
	for _, c := range []struct{ blob, want string }{
		{"ERROR: AddressSanitizer: stack-buffer-overflow on address 0x1\nSUMMARY: AddressSanitizer: stack-buffer-overflow", "stack-buffer-overflow"},
		{"ERROR: AddressSanitizer: heap-buffer-overflow on address 0x1\nSUMMARY: AddressSanitizer: heap-buffer-overflow", "heap-buffer-overflow"},
		{"ERROR: AddressSanitizer: heap-use-after-free on address 0x1\nSUMMARY: AddressSanitizer: heap-use-after-free", "use-after-free"},
	} {
		got, ok := ClassifySanitizerOutput(c.blob)
		if !ok || got.Subtype != c.want {
			t.Fatalf("subtype = %q (ok=%v), want %q", got.Subtype, ok, c.want)
		}
	}

	// And an ASAN report it cannot place must say so rather than guess "stack"
	// off the trace.
	vague := "SUMMARY: AddressSanitizer: something-new-we-do-not-know\n    #0 in frame\nstack trace follows"
	got, ok = ClassifySanitizerOutput(vague)
	if !ok {
		t.Fatal("an unrecognised ASAN report must still classify as asan")
	}
	if got.Subtype != "address-sanitizer" {
		t.Fatalf("unknown subtype = %q, want address-sanitizer — guessing a class is worse than admitting none", got.Subtype)
	}
}
