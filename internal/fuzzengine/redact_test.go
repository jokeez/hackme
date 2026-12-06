package fuzzengine

import (
	"encoding/hex"
	"strings"
	"testing"
)

func TestRedactSensitiveString(t *testing.T) {
	in := "AWS_ACCESS_KEY_ID=AKIAIOSFODNN7EXAMPLE"
	out := RedactSensitiveString(in)
	if out == in {
		t.Fatalf("expected redaction, got %q", out)
	}
	if ContainsSensitivePattern(out) {
		t.Fatalf("redacted output still matches secret pattern: %q", out)
	}
}

func TestRedactKVSecretsNoInfiniteGrowth(t *testing.T) {
	in := "ENV API_SECRET=FAKE_EXAMPLE_DOCKER_SECRET_DO_NOT_USE"
	out := RedactSensitiveString(in)
	if len(out) > len(in)+64 {
		t.Fatalf("redact grew too much: in=%d out=%d %q", len(in), len(out), out)
	}
	if !strings.Contains(out, "SECRET=") {
		t.Fatalf("key should remain: %q", out)
	}
	if strings.Contains(out, "FAKE_EXAMPLE_DOCKER_SECRET_DO_NOT_USE") {
		t.Fatalf("value should be redacted: %q", out)
	}
}

func TestRedactInputForReportBytes(t *testing.T) {
	raw := []byte("GITHUB_PAT=ghp_FAKEEXAMPLETOKENX1234567890123456789")
	hexIn := "4749544855425f5041543d6768705f46414b454558414d504c45544f4b454e5831323334353637383930313233343536373839"
	out := RedactInputForReport(hexIn)
	if out == string(raw) {
		t.Fatal("expected redacted preview")
	}
	if !ContainsSensitivePattern(string(raw)) {
		t.Fatal("test setup: raw should contain secret")
	}
}

func TestRedactInputForReportBinaryTruncated(t *testing.T) {
	long := make([]byte, 40)
	for i := range long {
		long[i] = byte(i)
	}
	hexIn := hexEncode(long)
	out := RedactInputForReport(hexIn)
	if len(out) >= len(hexIn) {
		t.Fatalf("expected truncation for binary: %q", out)
	}
}

func hexEncode(b []byte) string {
	const hexdigits = "0123456789abcdef"
	out := make([]byte, len(b)*2)
	for i, v := range b {
		out[i*2] = hexdigits[v>>4]
		out[i*2+1] = hexdigits[v&0x0f]
	}
	return string(out)
}

// A finding's input is marshalled into detail_json, and encoding/json replaces
// every invalid UTF-8 byte with U+FFFD. Returning the text form for half-binary
// input therefore corrupted the reproducing input in the customer's report: the
// bytes they copied back were not the bytes that triggered the finding.
func TestRedactInputForReportKeepsNonUTF8Exact(t *testing.T) {
	// Half printable, so mostlyPrintableASCII accepts it, but 0xed is not valid
	// UTF-8 on its own.
	raw := []byte("key=v\xedlue")
	in := hex.EncodeToString(raw)

	out := RedactInputForReport(in)

	if strings.ContainsRune(out, '�') {
		t.Fatalf("a byte was replaced: %q", out)
	}
	decoded, err := hex.DecodeString(strings.TrimSuffix(out, " (binary truncated)"))
	if err != nil {
		t.Fatalf("non-UTF8 input should come back as hex, got %q", out)
	}
	if string(decoded) != string(raw) {
		t.Fatalf("hex round trip lost bytes: %x vs %x", decoded, raw)
	}
}

// Valid UTF-8 text must still read as text — that is the whole point of the
// redacted form.
func TestRedactInputForReportStillReturnsTextForValidUTF8(t *testing.T) {
	out := RedactInputForReport(hex.EncodeToString([]byte("name = value")))
	if out != "name = value" {
		t.Fatalf("printable utf-8 should stay readable, got %q", out)
	}
}

// Requiring valid UTF-8 before returning the text form must not let a secret
// out through the hex branch. A corpus entry derived from a real config with one
// mutated byte is printable, not valid UTF-8, and still holds the credential —
// hex is trivially decodable, so skipping redaction there leaks it.
func TestRedactionWinsOverExactnessForNonUTF8Secrets(t *testing.T) {
	raw := []byte("AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMI/K7MDENG/bPxRfiCY\xedEXAMPLEKEY")
	out := RedactInputForReport(hex.EncodeToString(raw))

	if strings.Contains(out, "wJalrXUtnFEMI") {
		t.Fatalf("secret returned verbatim: %q", out)
	}
	// And not as hex either, which decodes straight back to the secret.
	if decoded, err := hex.DecodeString(strings.TrimSuffix(out, " (binary truncated)")); err == nil {
		if strings.Contains(string(decoded), "wJalrXUtnFEMI") {
			t.Fatalf("secret returned as decodable hex: %q", out)
		}
	}
}
