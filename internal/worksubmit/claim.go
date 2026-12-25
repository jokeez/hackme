package worksubmit

import (
	"encoding/json"
	"strings"
)

// ClaimSignPayload is the Ed25519 message a miner signs before a pool claim.
// A copied public key is not enough: the claim-rate bucket and lease stay bound
// to the holder of the private key.
type ClaimSignPayload struct {
	WorkerID   string `json:"worker_id"`
	BatchSize  uint64 `json:"batch_size"`
	ClaimNonce uint64 `json:"claim_nonce"`
	Lane       string `json:"lane"`
}

// CanonicalClaimBytes returns the byte-for-byte claim signing material.
func CanonicalClaimBytes(workerID string, batchSize, claimNonce uint64, lane string) []byte {
	p := ClaimSignPayload{
		WorkerID:   strings.TrimSpace(workerID),
		BatchSize:  batchSize,
		ClaimNonce: claimNonce,
		Lane:       strings.TrimSpace(lane),
	}
	if p.Lane == "" {
		p.Lane = "poh"
	}
	raw, _ := json.Marshal(p)
	return raw
}
