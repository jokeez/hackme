package chain

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// selectSelfFundedEscrowDebit picks the concrete account that locks a
// self-funded Dig/Hunt escrow. Long is preferred when that account alone
// covers the debit. Long and legacy balances are never added. The local
// prepaid key is not involved: this path has an empty payer.
func (s *Service) selectSelfFundedEscrowDebit(ctx context.Context, need uint64) (string, error) {
	short, err := s.WalletAddress(ctx)
	if err != nil {
		return "", err
	}
	if s == nil || s.signer == nil {
		return short, nil
	}
	if strings.TrimSpace(s.signer.Address()) != short {
		return short, nil
	}
	long := strings.TrimSpace(s.signer.LongAddress())
	if long == "" || long == short || !IsLongAddress(long) {
		return short, nil
	}
	if !LongAddressesActiveForIndex(s.FeeEraTipHeight(ctx) + 1) {
		return short, nil
	}
	if s.accountUnits(ctx, long) >= need {
		return long, nil
	}
	return short, nil
}

func (s *Service) accountUnits(ctx context.Context, addr string) uint64 {
	addr = strings.TrimSpace(addr)
	if s == nil || s.db == nil || addr == "" {
		return 0
	}
	var units uint64
	err := s.db.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address=?`, addr).Scan(&units)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return 0
		}
		return 0
	}
	return units
}
