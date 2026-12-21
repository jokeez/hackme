package chain

import (
	"context"
	"database/sql"
	"strings"
)

// settleEventAlreadyPaidTx is the shared v1/v2 settle gate. A v1 pay is
// recorded in fuzz_settle_applied. A v2 pay is recorded on an accepted
// settle receipt and, from this binary on, in fuzz_settle_applied as well.
// Either record stops the other path from paying the same event again.
func (s *Service) settleEventAlreadyPaidTx(ctx context.Context, tx *sql.Tx, eventID string) (bool, error) {
	eventID = strings.TrimSpace(eventID)
	if eventID == "" {
		return false, nil
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM fuzz_settle_applied WHERE event_id=?`, eventID).Scan(&n); err != nil {
		return false, err
	}
	if n > 0 {
		return true, nil
	}
	err := tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM fuzz_escrow_settle_receipts WHERE event_id=? AND outcome='accepted'`, eventID).Scan(&n)
	return n > 0, err
}

// rejectLegacyEscrowTerminalV1 refuses a v1 close or settle for a campaign
// that already has an accepted open-v2 receipt, but only at or above the
// close/settle activation height. Historical v1 closes of those campaigns
// stay replayable while the height is unset or the block is below it.
func (s *Service) rejectLegacyEscrowTerminalV1(ctx context.Context, tx *sql.Tx, blockIndex uint64, campaignID string) (string, error) {
	if !EscrowCloseV2ActiveForIndex(blockIndex) {
		return "", nil
	}
	ok, err := s.campaignHasAcceptedOpenV2(ctx, tx, strings.TrimSpace(campaignID))
	if err != nil || !ok {
		return "", err
	}
	return "v2_escrow", nil
}
