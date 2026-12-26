package main

import (
	"bytes"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWriteFuzzPublicErrorQuotesDiagnostics(t *testing.T) {
	var output bytes.Buffer
	writer, flags, prefix := log.Writer(), log.Flags(), log.Prefix()
	log.SetOutput(&output)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(writer)
		log.SetFlags(flags)
		log.SetPrefix(prefix)
	})

	rec := httptest.NewRecorder()
	writeFuzzPublicError(rec, http.StatusInternalServerError, "test\nkind", "request failed", errors.New("diagnostic\r\nnext\tfield\x1b"))
	got := output.String()
	if strings.Count(got, "\n") != 1 || strings.ContainsAny(got, "\r\t\x1b") {
		t.Fatalf("diagnostics must occupy one escaped log line: %q", got)
	}
	if !strings.Contains(got, `kind="test\nkind"`) || !strings.Contains(got, `error="diagnostic\r\nnext\tfield\x1b"`) {
		t.Fatalf("diagnostic fields were not quoted: %q", got)
	}
	if rec.Code != http.StatusInternalServerError || rec.Body.String() != "request failed\n" {
		t.Fatalf("public response changed: status=%d body=%q", rec.Code, rec.Body.String())
	}
}
