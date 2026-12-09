package main

import (
	"encoding/json"
	"strings"
	"testing"

	"hackme/internal/block"
)

func TestAnnotateChainBlockJSONPreservesLargeNonce(t *testing.T) {
	const nonce uint64 = 4724562593768112000
	raw := json.RawMessage(`{"index":618465,"timestamp_unix":1796812577,"prev_hash":"` + strings.Repeat("ab", 32) + `","hash":"` + strings.Repeat("cd", 32) + `","nonce":4724562593768112000,"miner_address":"HMC-dfc143732a1fc3bc","task":{"id":"t","kind":"poh_wasm_v1","payload":"YQ=="}}`)
	out, ok := annotateChainBlockJSON(raw).(json.RawMessage)
	if !ok {
		t.Fatalf("annotate returned %T", annotateChainBlockJSON(raw))
	}
	var got block.Block
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if got.Nonce != nonce {
		t.Fatalf("nonce %d, want %d", got.Nonce, nonce)
	}
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}
	if _, ok := m["miner_address_effective"]; !ok {
		t.Fatal("explorer address field missing")
	}
}
