package crashexplain

import "testing"

// Explain parses sanitizer output, which is produced by the crashing target and
// is therefore attacker-influenced on a hostile corpus. It must not panic.
func FuzzExplain(f *testing.F) {
	f.Add("ERROR: AddressSanitizer: heap-buffer-overflow on address 0x1\nREAD of size 4 at 0x1\n    #0 0x1 in f /a.c:1:2\nSUMMARY: AddressSanitizer: heap-buffer-overflow /a.c:1 in f")
	f.Add("/a.c:1:2: runtime error: signed integer overflow")
	f.Add("    #0 0x1  (/home/u/x.bin+0x1) (BuildId: aa)")
	f.Add("is located 4 bytes to the right of 16-byte region")
	f.Add("")

	f.Fuzz(func(t *testing.T, raw string) {
		e := Explain(raw, Options{SourceRoot: "/src", KnownSanitizer: "asan", KnownKind: "k"})
		// Rendering must survive anything the parser produced.
		_ = e.Report(ReportOptions{Target: "t", Repo: "r", Input: []byte(raw)})
		_ = e.HTML(HTMLOptions{ReportOptions: ReportOptions{Target: "t"}, RawOutput: raw})
	})
}
