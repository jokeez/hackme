package chain

import (
	"context"
	"database/sql"
	"fmt"

	"hackme/api/escrowv2"
)

// applyFuzzEscrowOpenV2Committed applies one canonical v2 open inside the block
// transaction. Malformed envelopes book nothing and do not fail the block.
// Storage/kernel errors abort the block.
func (s *Service) applyFuzzEscrowOpenV2Committed(ctx context.Context, tx *sql.Tx, blockIndex uint64, blockTime int64, bt BlockTx) (bool, string, error) {
	body, err := escrowv2.DecodeCanonical(bt.Body)
	if err != nil {
		return false, "malformed_body", nil
	}
	res, err := s.applyFuzzEscrowOpenV2Kernel(ctx, tx, blockIndex, blockTime, body)
	if err != nil {
		return false, "", err
	}
	if res.Outcome == "accepted" {
		return true, "", nil
	}
	if res.Outcome == "" {
		return false, "", fmt.Errorf("chain: escrow v2 kernel returned empty outcome")
	}
	return false, res.Outcome, nil
}
