package chain

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"sort"

	"hackme/internal/block"
)

// stateRootDomain is the version tag for the phase-1 account-state hash.
// The hash is a shadow only: it is not a header field and not part of HeaderHash.
const stateRootDomain = "hackme-state-root-v1"

// AccountState is one consensus account row. updated_at is intentionally absent.
type AccountState struct {
	Address         string
	BalanceUnits    uint64
	BalanceSUPUnits uint64
	BalanceHMSUnits uint64
	NextNonce       uint64
	SUPNextNonce    uint64
	HMSNextNonce    uint64
}

// StateCounters are the integer meta totals appended after the accounts.
// Float mirrors (econ_total_*_hmc) and campaign escrow are not included:
// the float is derived, and open campaign escrow has no canonical definition yet.
type StateCounters struct {
	MintedUnits          uint64
	BurnedUnits          uint64
	OrderEscrowUnits     uint64
	HMSMarketEscrowUnits uint64
	SUPMintedUnits       uint64
	SUPBurnedUnits       uint64
	HMSMintedUnits       uint64
	HMSBurnedUnits       uint64
}

// HashStateRoot is sha256 of the domain tag, accounts sorted by address, then counters.
// Each address is a uint16 length prefix plus raw bytes. Every integer is 8-byte big-endian.
func HashStateRoot(accounts []AccountState, c StateCounters) (string, error) {
	sorted := append([]AccountState(nil), accounts...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Address < sorted[j].Address })
	buf := make([]byte, 0, len(stateRootDomain)+len(sorted)*64+64)
	buf = append(buf, stateRootDomain...)
	var nbuf [4]byte
	binary.BigEndian.PutUint32(nbuf[:], uint32(len(sorted)))
	buf = append(buf, nbuf[:]...)
	var u16 [2]byte
	for _, a := range sorted {
		if len(a.Address) > 65535 {
			return "", fmt.Errorf("state root: address longer than uint16")
		}
		binary.BigEndian.PutUint16(u16[:], uint16(len(a.Address)))
		buf = append(buf, u16[:]...)
		buf = append(buf, a.Address...)
		buf = appendU64(buf, a.BalanceUnits)
		buf = appendU64(buf, a.BalanceSUPUnits)
		buf = appendU64(buf, a.BalanceHMSUnits)
		buf = appendU64(buf, a.NextNonce)
		buf = appendU64(buf, a.SUPNextNonce)
		buf = appendU64(buf, a.HMSNextNonce)
	}
	buf = appendU64(buf, c.MintedUnits)
	buf = appendU64(buf, c.BurnedUnits)
	buf = appendU64(buf, c.OrderEscrowUnits)
	buf = appendU64(buf, c.HMSMarketEscrowUnits)
	buf = appendU64(buf, c.SUPMintedUnits)
	buf = appendU64(buf, c.SUPBurnedUnits)
	buf = appendU64(buf, c.HMSMintedUnits)
	buf = appendU64(buf, c.HMSBurnedUnits)
	sum := sha256.Sum256(buf)
	return hex.EncodeToString(sum[:]), nil
}

func appendU64(buf []byte, v uint64) []byte {
	var u [8]byte
	binary.BigEndian.PutUint64(u[:], v)
	return append(buf, u[:]...)
}

// stateRoot reads the account table and the integer counters inside the caller's transaction.
func (s *Service) stateRoot(ctx context.Context, q queryRowContext) (string, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT address, balance_units, balance_sup_units, balance_hms_units,
		       next_nonce, sup_next_nonce, hms_next_nonce
		FROM accounts`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var accounts []AccountState
	for rows.Next() {
		var a AccountState
		if err := rows.Scan(&a.Address, &a.BalanceUnits, &a.BalanceSUPUnits, &a.BalanceHMSUnits,
			&a.NextNonce, &a.SUPNextNonce, &a.HMSNextNonce); err != nil {
			return "", err
		}
		accounts = append(accounts, a)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	c, err := s.stateCounters(ctx, q)
	if err != nil {
		return "", err
	}
	return HashStateRoot(accounts, c)
}

func (s *Service) stateCounters(ctx context.Context, q queryRowContext) (StateCounters, error) {
	var c StateCounters
	var err error
	if c.MintedUnits, err = s.metaUint(ctx, q, metaTotalMintedUnits, 0); err != nil {
		return c, err
	}
	if c.BurnedUnits, err = s.metaUint(ctx, q, metaTotalBurnedUnits, 0); err != nil {
		return c, err
	}
	if c.OrderEscrowUnits, err = s.metaUint(ctx, q, metaOrderEscrowUnits, 0); err != nil {
		return c, err
	}
	if c.HMSMarketEscrowUnits, err = s.metaUint(ctx, q, metaHMSMarketEscrowUnits, 0); err != nil {
		return c, err
	}
	if c.SUPMintedUnits, err = s.metaUint(ctx, q, metaSUPTotalMintedUnits, 0); err != nil {
		return c, err
	}
	if c.SUPBurnedUnits, err = s.metaUint(ctx, q, metaSUPTotalBurnedUnits, 0); err != nil {
		return c, err
	}
	if c.HMSMintedUnits, err = s.metaUint(ctx, q, metaHMSTotalMintedUnits, 0); err != nil {
		return c, err
	}
	if c.HMSBurnedUnits, err = s.metaUint(ctx, q, metaHMSTotalBurnedUnits, 0); err != nil {
		return c, err
	}
	return c, nil
}

// stampStateRootShadow records the post-apply account root. rewrite persists it on the
// producer's stored block. A witness only compares a root the producer already wrote.
// Neither path rejects the block: the root is not part of the header hash.
func (s *Service) stampStateRootShadow(ctx context.Context, tx *sql.Tx, b *block.Block, rewrite bool) {
	if b == nil {
		return
	}
	root, err := s.stateRoot(ctx, tx)
	if err != nil {
		log.Printf("state_root block=%d err=%v", b.Index, err)
		return
	}
	if rewrite {
		b.StateRoot = root
		raw, err := json.Marshal(b)
		if err != nil {
			log.Printf("state_root block=%d encode err=%v", b.Index, err)
			return
		}
		if _, err := tx.ExecContext(ctx, `UPDATE blocks SET json=? WHERE block_index=?`, string(raw), b.Index); err != nil {
			log.Printf("state_root block=%d store err=%v", b.Index, err)
			return
		}
	}
	if b.StateRoot != "" && b.StateRoot != root {
		log.Printf("state_root mismatch block=%d committed=%s computed=%s", b.Index, b.StateRoot, root)
		return
	}
	log.Printf("state_root block=%d %s", b.Index, root)
}
