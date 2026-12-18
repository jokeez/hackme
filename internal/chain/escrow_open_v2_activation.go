package chain

import (
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
)

// defaultEscrowOpenV2ActivationHeight is a far-ahead sentinel: fuzz_escrow_open_v2
// stays unregistered until an operator sets a concrete height. Independent of
// the economy-in-block and tx-set heights. Hub and witness must set the same
// concrete height; the default sentinel keeps the kind unregistered.
const defaultEscrowOpenV2ActivationHeight uint64 = 1 << 62

var (
	escrowOpenV2HeightOnce sync.Once
	escrowOpenV2Height     uint64
)

// EscrowOpenV2ActivationHeight is the first block index that may carry and apply
// fuzz_escrow_open_v2. Disabled by default. Set
// HACKME_ESCROW_OPEN_V2_ACTIVATION_HEIGHT=<uint64 >= 1> only after hub/witness
// rehearsal. Below this height the live dispatcher still returns unknown_kind.
func EscrowOpenV2ActivationHeight() uint64 {
	escrowOpenV2HeightOnce.Do(func() {
		escrowOpenV2Height = defaultEscrowOpenV2ActivationHeight
		if v := strings.TrimSpace(os.Getenv("HACKME_ESCROW_OPEN_V2_ACTIVATION_HEIGHT")); v != "" {
			if n, err := strconv.ParseUint(v, 10, 64); err == nil && n >= 1 && n <= math.MaxInt64 {
				escrowOpenV2Height = n
			}
		}
	})
	return escrowOpenV2Height
}

// ResetEscrowOpenV2ActivationHeightForTest clears the cached env-resolved height.
func ResetEscrowOpenV2ActivationHeightForTest() {
	escrowOpenV2HeightOnce = sync.Once{}
	escrowOpenV2Height = 0
}

// EscrowOpenV2ActiveForIndex reports whether block index may include v2 opens.
func EscrowOpenV2ActiveForIndex(index uint64) bool {
	return index >= 1 && index >= EscrowOpenV2ActivationHeight()
}

// EscrowOpenV2ActivationConfigured reports whether an operator set a concrete
// height. The far-ahead default is not a configuration.
func EscrowOpenV2ActivationConfigured() bool {
	return EscrowOpenV2ActivationHeight() < defaultEscrowOpenV2ActivationHeight
}

func escrowOpenV2SelectionKey(height uint64) string {
	return "escrow-v2-h-" + strconv.FormatUint(height, 10)
}

func parseEscrowOpenV2SelectionKey(key string) (uint64, bool) {
	const prefix = "escrow-v2-h-"
	if !strings.HasPrefix(key, prefix) {
		return 0, false
	}
	n, err := strconv.ParseUint(strings.TrimPrefix(key, prefix), 10, 64)
	if err != nil || n == 0 || n > math.MaxInt64 {
		return 0, false
	}
	return n, true
}
