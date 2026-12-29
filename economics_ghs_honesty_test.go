package main

import (
	"os"
	"strings"
	"testing"
)

func TestEconomicsModelPublicPoolHashrateIsDelivered(t *testing.T) {
	raw, err := os.ReadFile("web/site/economics-model.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(raw)
	if strings.Contains(html, "blake3_pow_ghs") {
		t.Fatal("economics model still labels public pool GH/s as blake3_pow_ghs")
	}
	if !strings.Contains(html, "delivered verified shares") {
		t.Fatal("economics model must describe public pool GH/s as delivered verified shares")
	}
	if !strings.Contains(html, "board/device") {
		t.Fatal("economics model must keep board/device Σ separate from the public headline")
	}
}
