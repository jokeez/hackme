package block

import "encoding/json"

// Task is a Proof-of-Hack challenge payload (MVP: metadata + opaque bytes).
type Task struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Payload    []byte `json:"payload,omitempty"`
	TargetHint string `json:"target_hint,omitempty"`
}

// Block is a single chain link (header fields + hash).
type Block struct {
	Index        uint64 `json:"index"`
	Timestamp    int64  `json:"timestamp_unix"`
	PrevHash     string `json:"prev_hash"`
	Hash         string `json:"hash"`
	MinerSigAlg  string `json:"miner_sig_alg,omitempty"`
	MinerPubKey  string `json:"miner_pubkey_ed25519,omitempty"`
	MinerSig     string `json:"miner_sig_ed25519,omitempty"`
	Nonce        uint64 `json:"nonce"`
	MinerAddress string `json:"miner_address"`
	Task         Task   `json:"task"`
	// Economics v2 header (empty before activation, so legacy JSON and hashes are unchanged).
	ChainID  string `json:"chain_id,omitempty"`  // network id the block belongs to
	RewardTo string `json:"reward_to,omitempty"` // empty-block subsidy recipient (signed)

	// Committed transaction set (empty before the tx-set activation height, so legacy JSON
	// and hashes are byte-identical). TxSet carries the ordered transfer bodies that this
	// block commits; TxSetRoot is the merkle root over that set and is the only one of the
	// two folded into the header hash (headerForHash), so the root commits the bodies.
	TxSet     []json.RawMessage `json:"tx_set,omitempty"`
	TxSetRoot string            `json:"tx_set_root,omitempty"`

	// StateRoot is the account-state hash after this block is applied. It is recorded
	// for comparison and is not part of headerForHash, so a mismatch cannot split the chain.
	StateRoot string `json:"state_root,omitempty"`
}
