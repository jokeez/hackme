package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExplorerHTMLLoadsExternalScript(t *testing.T) {
	if strings.Contains(embeddedExplorer, "<script>") {
		t.Fatal("explorer.html still has an inline script; public CSP script-src 'self' blocks it")
	}
	if !strings.Contains(embeddedExplorer, `<script src="/explorer.js"></script>`) {
		t.Fatal("explorer.html must load /explorer.js")
	}
	if strings.Contains(embeddedExplorer, "fonts.googleapis.com") {
		t.Fatal("explorer.html must not block first paint on Google Fonts")
	}
	if !strings.Contains(embeddedExplorerJS, "async function refreshAll()") {
		t.Fatal("explorer.js missing refreshAll")
	}
	if strings.Contains(embeddedExplorerJS, "liteR, poolR, workR, metricsR") {
		t.Fatal("first paint must not wait on /api/metrics")
	}
}

func TestExplorerJSServesEmbeddedScript(t *testing.T) {
	a := &app{}
	req := httptest.NewRequest(http.MethodGet, "/explorer.js", nil)
	rec := httptest.NewRecorder()
	a.handleExplorerJS(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Fatalf("content-type %q", ct)
	}
	if !strings.Contains(rec.Body.String(), "function apiUrl(") {
		t.Fatal("body is not the explorer script")
	}
}
