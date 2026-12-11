package chain

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
)

// v1PhantomBurnUnits is the counter-only burn the pre-Economics-v2 order path
// booked without debiting any balance (order_tasks.go). It is 61.48985163 HMC,
// fixed since v2 took over the order path at height 600356. The coin was never
// lost: it sits in accounts. minted-burned under-reports circulating by exactly
// this many units until the reversal height.
const v1PhantomBurnUnits uint64 = 6148985163

const metaV1PhantomBurnReversed = "econ_v1_phantom_burn_reversed"

// metaV1PhantomBurnBooked marks a database that actually recorded the hub-local
// v1 counter-only order burn. That booking was InsertOrderTask, not a block, so
// a genesis import never has it. The reversal subtracts only when this flag is set.
const metaV1PhantomBurnBooked = "econ_v1_phantom_burn_booked"

// defaultPhantomBurnReversalHeight keeps the reversal off until an operator
// sets a concrete height both nodes will apply.
const defaultPhantomBurnReversalHeight uint64 = 1 << 62

var (
	phantomBurnHeightOnce sync.Once
	phantomBurnHeight     uint64
)

// PhantomBurnReversalHeight is the first block index that subtracts
// v1PhantomBurnUnits from the burn counter, once. Set
// HACKME_PHANTOM_BURN_REVERSAL_HEIGHT only after this binary is running on the
// hub and the follower. The subtraction is inside the block transaction, so
// both nodes do it when they apply that block and a reorg rolls it back.
func PhantomBurnReversalHeight() uint64 {
	phantomBurnHeightOnce.Do(func() {
		phantomBurnHeight = defaultPhantomBurnReversalHeight
		if v := strings.TrimSpace(os.Getenv("HACKME_PHANTOM_BURN_REVERSAL_HEIGHT")); v != "" {
			if n, err := strconv.ParseUint(v, 10, 64); err == nil && n >= 1 {
				phantomBurnHeight = n
			}
		}
	})
	return phantomBurnHeight
}

// ResetPhantomBurnReversalHeightForTest clears the cached env height.
func ResetPhantomBurnReversalHeightForTest() {
	phantomBurnHeightOnce = sync.Once{}
	phantomBurnHeight = 0
}

// PhantomBurnReversalActiveForIndex reports whether block index applies the reversal.
func PhantomBurnReversalActiveForIndex(index uint64) bool {
	return index >= 1 && index >= PhantomBurnReversalHeight()
}

// reverseV1PhantomBurnTx subtracts the historical counter-only burn once, and
// only on a database that booked it. Below the height it is a no-op. At and
// above the height the first apply writes the done flag in the same transaction;
// later blocks see the flag and leave the counter alone.
//
// A genesis import never booked that burn (it was hub-local InsertOrderTask, not
// a committed tx). Subtracting the constant there either fails the block, when
// burned is smaller, or takes 61.49 HMC off real burns. Those databases mark the
// reversal done and do not touch the counter. The done flag is not part of the
// state root; burned units are, and they already match a database that added the
// phantom and then subtracted it.
func (s *Service) reverseV1PhantomBurnTx(ctx context.Context, tx *sql.Tx, blockIndex uint64) error {
	if !PhantomBurnReversalActiveForIndex(blockIndex) {
		return nil
	}
	done, err := s.metaUint(ctx, tx, metaV1PhantomBurnReversed, 0)
	if err != nil {
		return err
	}
	if done != 0 {
		return nil
	}
	booked, err := s.metaUint(ctx, tx, metaV1PhantomBurnBooked, 0)
	if err != nil {
		return err
	}
	if booked == 0 {
		return s.upsertMetaUint(ctx, tx, metaV1PhantomBurnReversed, 1)
	}
	_, burnedUnits, err := s.econTotalsUnits(ctx, tx)
	if err != nil {
		return err
	}
	if burnedUnits < v1PhantomBurnUnits {
		return fmt.Errorf("chain: v1 phantom burn reversal: burned %d < %d", burnedUnits, v1PhantomBurnUnits)
	}
	next := burnedUnits - v1PhantomBurnUnits
	if err := s.upsertMetaUint(ctx, tx, metaTotalBurnedUnits, next); err != nil {
		return err
	}
	if err := s.upsertMetaFloat(ctx, tx, metaTotalBurnedHMC, UnitsToHMC(next)); err != nil {
		return err
	}
	return s.upsertMetaUint(ctx, tx, metaV1PhantomBurnReversed, 1)
}
