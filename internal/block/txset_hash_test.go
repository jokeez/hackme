package block

import (
	"encoding/json"
	"testing"
)

func TestHeaderHashCommitsTxSetRootNotBodies(t *testing.T) {
	base := Block{
		Index: 5, Timestamp: 100, PrevHash: "p", Nonce: 7, MinerAddress: "HMC-x",
		Task: Task{ID: "t", Kind: "poh_v1"},
	}
	h0 := base.HeaderHashHex()

	// tx_set bodies present but root empty: the header hash must be unchanged, because only the
	// root is in the header (the root commits the bodies).
	withBodies := base
	withBodies.TxSet = []json.RawMessage{json.RawMessage(`{"a":1}`)}
	if withBodies.HeaderHashHex() != h0 {
		t.Fatal("tx_set bodies must not affect the header hash")
	}

	// Empty root string: omitempty keeps legacy JSON/hashes byte-identical.
	withEmptyRoot := base
	withEmptyRoot.TxSetRoot = ""
	if withEmptyRoot.HeaderHashHex() != h0 {
		t.Fatal("empty tx_set_root must leave the header hash identical to legacy blocks")
	}

	// Non-empty root: the header hash must change — the root is committed.
	withRoot := base
	withRoot.TxSetRoot = "deadbeef"
	if withRoot.HeaderHashHex() == h0 {
		t.Fatal("a committed tx_set_root must change the header hash")
	}

	// Account state root is advisory. It must not change the hash the signature covers.
	withState := base
	withState.StateRoot = "abc"
	if withState.HeaderHashHex() != h0 {
		t.Fatal("state_root must not affect the header hash")
	}
}
