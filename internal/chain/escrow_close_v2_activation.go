package chain

import (
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
)

// Close and settle v2 share one future height. The default sentinel leaves both
// kinds unregistered. This gate is independent of the open-v2 height 645000.
const defaultEscrowCloseV2ActivationHeight uint64 = 1 << 62

const (
	escrowCloseV2Kind  = "fuzz_escrow_close_v2"
	escrowSettleV2Kind = "fuzz_escrow_settle_v2"
	escrowReopenV2Kind = "fuzz_escrow_reopen_v2"
)

var (
	escrowCloseV2HeightOnce sync.Once
	escrowCloseV2Height     uint64
)

// EscrowCloseV2ActivationHeight is the first block that may apply close or
// settle v2. Set HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT only after hub and
// witness rehearsal. Below this height the dispatcher returns unknown_kind.
func EscrowCloseV2ActivationHeight() uint64 {
	escrowCloseV2HeightOnce.Do(func() {
		escrowCloseV2Height = defaultEscrowCloseV2ActivationHeight
		if v := strings.TrimSpace(os.Getenv("HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT")); v != "" {
			if n, err := strconv.ParseUint(v, 10, 64); err == nil && n >= 1 && n <= math.MaxInt64 {
				escrowCloseV2Height = n
			}
		}
	})
	return escrowCloseV2Height
}

func ResetEscrowCloseV2ActivationHeightForTest() {
	escrowCloseV2HeightOnce = sync.Once{}
	escrowCloseV2Height = 0
}

func EscrowCloseV2ActiveForIndex(index uint64) bool {
	return index >= 1 && index >= EscrowCloseV2ActivationHeight()
}

func EscrowCloseV2ActivationConfigured() bool {
	return EscrowCloseV2ActivationHeight() < defaultEscrowCloseV2ActivationHeight
}
