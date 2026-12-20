package chain

import (
	"context"
	"database/sql"
	"fmt"

	"hackme/api/escrowclosev2"
	"hackme/api/escrowsettlev2"
)

func (s *Service) applyFuzzEscrowCloseV2Committed(ctx context.Context, tx *sql.Tx, blockIndex uint64, blockTime int64, bt BlockTx) (bool, string, error) {
	body, err := escrowclosev2.DecodeCanonical(bt.Body)
	if err != nil {
		return false, "malformed_body", nil
	}
	res, err := s.applyFuzzEscrowCloseV2Kernel(ctx, tx, blockIndex, blockTime, body)
	if err != nil {
		return false, "", err
	}
	if res.Outcome == "accepted" {
		return true, "", nil
	}
	if res.Outcome == "" {
		return false, "", fmt.Errorf("chain: escrow close v2 kernel returned empty outcome")
	}
	return false, res.Outcome, nil
}

func (s *Service) applyFuzzEscrowSettleV2Committed(ctx context.Context, tx *sql.Tx, blockIndex uint64, blockTime int64, bt BlockTx) (bool, string, error) {
	body, err := escrowsettlev2.DecodeCanonical(bt.Body)
	if err != nil {
		return false, "malformed_body", nil
	}
	res, err := s.applyFuzzEscrowSettleV2Kernel(ctx, tx, blockIndex, blockTime, body)
	if err != nil {
		return false, "", err
	}
	if res.Outcome == "accepted" {
		return true, "", nil
	}
	if res.Outcome == "" {
		return false, "", fmt.Errorf("chain: escrow settle v2 kernel returned empty outcome")
	}
	return false, res.Outcome, nil
}
