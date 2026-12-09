package chain

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"

	"hackme/internal/block"
)

// stateRootDomain is the version tag for the account-state hash.
// The hash is stored on the block and is not part of HeaderHash.
const stateRootDomain = "hackme-state-root-v1"

// Sentinel errors a witness returns at or above the state-root consensus height so the
// block is rejected (the import transaction rolls back) instead of merely logged.
var (
	ErrStateRootMismatch = errors.New("chain: state_root mismatch")
	ErrStateRootMissing  = errors.New("chain: state_root missing above consensus height")
)

// defaultStateRootConsensusHeight keeps enforcement off until an operator sets a concrete
// height that the producer and every witness will apply. Below the height the account
// state root is advisory (recorded and compared, never rejected), exactly as in phase 1;
// at and above it a witness rejects a block whose committed state_root does not equal its
// own computed root, or that carries no root. The root does NOT enter the PoH header hash
// — it is pinned by tx_set_root, which the header already commits — so enabling it needs
// no change to mining or to the signed header. Set it only after the shadow logs show the
// producer and the follower agree on the root, set the SAME height on both nodes, and keep
// it at or above the tx-set activation height so the committed set is applied the same way
// everywhere.
const defaultStateRootConsensusHeight uint64 = 1 << 62

var (
	stateRootHeightOnce sync.Once
	stateRootHeight     uint64
)

// StateRootConsensusHeight is the first block index at which the account state root is
// enforced. HACKME_STATE_ROOT_CONSENSUS_HEIGHT overrides the default-off height.
func StateRootConsensusHeight() uint64 {
	stateRootHeightOnce.Do(func() {
		stateRootHeight = defaultStateRootConsensusHeight
		if v := strings.TrimSpace(os.Getenv("HACKME_STATE_ROOT_CONSENSUS_HEIGHT")); v != "" {
			if n, err := strconv.ParseUint(v, 10, 64); err == nil && n >= 1 {
				stateRootHeight = n
			}
		}
	})
	return stateRootHeight
}

// ResetStateRootConsensusHeightForTest clears the cached env height.
func ResetStateRootConsensusHeightForTest() {
	stateRootHeightOnce = sync.Once{}
	stateRootHeight = 0
}

// StateRootConsensusActiveForIndex reports whether block index enforces the state root.
func StateRootConsensusActiveForIndex(index uint64) bool {
	return index >= 1 && index >= StateRootConsensusHeight()
}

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

// stampStateRootShadow records or verifies the post-apply account root.
//
// rewrite=true is the producer: it computes the root, stores it on its own block, and logs.
// rewrite=false is a witness importing a peer block: it recomputes the root and compares.
//
// Below StateRootConsensusHeight the root is advisory — a mismatch is logged and the block
// is kept, exactly as in phase 1. At and above that height a witness instead returns an
// error (ErrStateRootMismatch / ErrStateRootMissing), which rolls back the import and
// rejects the block. The producer returns an error at or above the height only if it cannot
// compute, encode, or store its own root, so it never emits a block that no witness could
// verify. With enforcement off (the default) the return is always nil and behaviour is
// identical to phase 1.
func (s *Service) stampStateRootShadow(ctx context.Context, tx *sql.Tx, b *block.Block, rewrite bool) error {
	if b == nil {
		return nil
	}
	enforce := StateRootConsensusActiveForIndex(b.Index)
	root, err := s.stateRoot(ctx, tx)
	if err != nil {
		if enforce {
			return fmt.Errorf("chain: state_root compute failed at consensus height block=%d: %w", b.Index, err)
		}
		log.Printf("state_root block=%d err=%v", b.Index, err)
		return nil
	}
	if rewrite {
		b.StateRoot = root
		raw, err := json.Marshal(b)
		if err != nil {
			if enforce {
				return fmt.Errorf("chain: state_root encode failed block=%d: %w", b.Index, err)
			}
			log.Printf("state_root block=%d encode err=%v", b.Index, err)
			return nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE blocks SET json=? WHERE block_index=?`, string(raw), b.Index); err != nil {
			if enforce {
				return fmt.Errorf("chain: state_root store failed block=%d: %w", b.Index, err)
			}
			log.Printf("state_root block=%d store err=%v", b.Index, err)
			return nil
		}
		log.Printf("state_root block=%d %s", b.Index, root)
		return nil
	}
	// Witness path.
	if enforce {
		if b.StateRoot == "" {
			return fmt.Errorf("%w: block=%d", ErrStateRootMissing, b.Index)
		}
		if b.StateRoot != root {
			return fmt.Errorf("%w: block=%d committed=%s computed=%s", ErrStateRootMismatch, b.Index, b.StateRoot, root)
		}
		log.Printf("state_root block=%d verified %s", b.Index, root)
		return nil
	}
	if b.StateRoot != "" && b.StateRoot != root {
		log.Printf("state_root mismatch block=%d committed=%s computed=%s", b.Index, b.StateRoot, root)
		return nil
	}
	log.Printf("state_root block=%d %s", b.Index, root)
	return nil
}
