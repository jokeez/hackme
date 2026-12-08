package chain

import (
	"encoding/json"
	"testing"
)

func TestEconomyInBlockActivationGate(t *testing.T) {
	// Clear any inherited env so the default-off assertion is not defeated by a value another test set.
	t.Setenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT", "")
	ResetEconomyInBlockActivationHeightForTest()
	if EconomyInBlockActiveForIndex(0) || EconomyInBlockActiveForIndex(1_000_000) {
		t.Fatal("economy-in-block must be OFF by default (far-ahead sentinel)")
	}
	t.Setenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT", "900000")
	ResetEconomyInBlockActivationHeightForTest()
	defer ResetEconomyInBlockActivationHeightForTest()
	if EconomyInBlockActiveForIndex(899_999) {
		t.Fatal("below activation must be inactive")
	}
	if !EconomyInBlockActiveForIndex(900_000) || !EconomyInBlockActiveForIndex(900_001) {
		t.Fatal("at/above activation must be active")
	}
	if EconomyInBlockActiveForIndex(0) {
		t.Fatal("index 0 (genesis) never active")
	}
}

func TestBlockTxHashCanonical(t *testing.T) {
	a := BlockTx{Kind: "order_create_v1", Body: json.RawMessage(`{"a":1,  "b":2}`)}
	b := BlockTx{Kind: "order_create_v1", Body: json.RawMessage(`{"a":1,"b":2}`)}
	if a.HashHex() != b.HashHex() {
		t.Fatal("hash must ignore insignificant JSON whitespace")
	}
	// Kind participates in the hash: same body, different kind -> different hash.
	c := BlockTx{Kind: "order_fund_v1", Body: json.RawMessage(`{"a":1,"b":2}`)}
	if a.HashHex() == c.HashHex() {
		t.Fatal("kind must be part of the canonical hash")
	}
	// Kind/body boundary is unambiguous: "x"+"yz" must not collide with "xy"+"z".
	d := BlockTx{Kind: "x", Body: json.RawMessage(`"yz"`)}
	e := BlockTx{Kind: "xy", Body: json.RawMessage(`"z"`)}
	if d.HashHex() == e.HashHex() {
		t.Fatal("kind/body separator must prevent boundary collisions")
	}
}

func TestOrderBlockTxsDeterministicByHash(t *testing.T) {
	set := []BlockTx{
		{Kind: "order_create_v1", Body: json.RawMessage(`{"n":3}`)},
		{Kind: "order_create_v1", Body: json.RawMessage(`{"n":1}`)},
		{Kind: "order_fund_v1", Body: json.RawMessage(`{"n":2}`)},
	}
	a := orderBlockTxs(set)
	// Shuffle the input order; the result must be identical (sort by hash ASC).
	shuffled := []BlockTx{set[2], set[0], set[1]}
	b := orderBlockTxs(shuffled)
	for i := range a {
		if a[i].HashHex() != b[i].HashHex() {
			t.Fatalf("ordering not deterministic at %d", i)
		}
	}
	for i := 1; i < len(a); i++ {
		if a[i-1].HashHex() >= a[i].HashHex() {
			t.Fatal("not strictly ascending by hash")
		}
	}
}

func TestBlockTxMerkleRoot(t *testing.T) {
	if blockTxMerkleRoot(nil) != "" {
		t.Fatal("empty set root must be the empty string")
	}
	set := orderBlockTxs([]BlockTx{
		{Kind: "order_create_v1", Body: json.RawMessage(`{"n":1}`)},
		{Kind: "order_fund_v1", Body: json.RawMessage(`{"n":2}`)},
	})
	r1 := blockTxMerkleRoot(set)
	if r1 == "" {
		t.Fatal("non-empty set root must be non-empty")
	}
	if blockTxMerkleRoot(set) != r1 {
		t.Fatal("root must be deterministic")
	}
	// A changed body changes the root.
	set2 := make([]BlockTx, len(set))
	copy(set2, set)
	set2[0] = BlockTx{Kind: set2[0].Kind, Body: json.RawMessage(`{"n":999}`)}
	if blockTxMerkleRoot(orderBlockTxs(set2)) == r1 {
		t.Fatal("root must change when a tx body changes")
	}
}
