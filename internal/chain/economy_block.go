package chain

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Economy-in-block (issue #2, step 3): the order / HMS / SUP operations that today mutate the hub DB
// outside any block become typed transactions carried in the block's committed set and applied
// deterministically by block timestamp, like transfers in step 2. This file holds the pure,
// off-by-default foundation: the activation gate, the typed block-transaction envelope with its
// canonical hash, and the deterministic ordering + merkle root over a typed set. No live economy
// path is touched here, and nothing runs until an activation height is set.

// Block transaction kinds. transfer_v1 is the step-2 transfer; the rest are the economy operations
// that step 3 moves on-chain. Kinds are added here as their appliers land (later increments).
const (
	BlockTxTransfer        = "transfer_v1"
	BlockTxHmsTransfer     = "hms_transfer_v1"
	BlockTxHmsMint         = "hms_mint_v1"
	BlockTxHmsMarketPay    = "hms_market_pay_v1"
	BlockTxSupTransfer     = "sup_transfer_v1"
	BlockTxSupMint         = "sup_mint_v1"
	BlockTxSupBurnFee      = "sup_burn_fee_v1"
	BlockTxOrderCreate     = "order_create_v1"
	BlockTxFuzzSettle      = "fuzz_settle_v1"
	BlockTxFuzzEscrowOpen  = "fuzz_escrow_open_v1"
	BlockTxFuzzEscrowClose = "fuzz_escrow_close_v1"
	// BlockTxFuzzEscrowReopen re-locks a closed run pool. It creates a debit, so it sorts
	// with opens (before settles that spend the re-locked pool).
	BlockTxFuzzEscrowReopen = "fuzz_escrow_reopen_v1"
)

// defaultEconomyInBlockActivationHeight is a far-ahead sentinel: economy-in-block is OFF until an
// operator sets a concrete height. It is independent of the tx-set (transfer) activation height.
const defaultEconomyInBlockActivationHeight uint64 = 1 << 62

var (
	economyHeightOnce sync.Once
	economyHeight     uint64
)

// EconomyInBlockActivationHeight is the first block index that commits and enforces the economy
// transaction set. Disabled by default; set HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT=<uint64 >= 1>
// only after step 2 is deployed and exercised, a hub-DB checkpoint is pinned and a second node runs
// the binary. Mirrors the ASERT / v2 / tx-set activation pattern.
func EconomyInBlockActivationHeight() uint64 {
	economyHeightOnce.Do(func() {
		economyHeight = defaultEconomyInBlockActivationHeight
		if v := strings.TrimSpace(os.Getenv("HACKME_ECONOMY_IN_BLOCK_ACTIVATION_HEIGHT")); v != "" {
			if n, err := strconv.ParseUint(v, 10, 64); err == nil && n >= 1 {
				economyHeight = n
			}
		}
	})
	return economyHeight
}

// ResetEconomyInBlockActivationHeightForTest clears the cached env-resolved height (tests only).
func ResetEconomyInBlockActivationHeightForTest() {
	economyHeightOnce = sync.Once{}
	economyHeight = 0
}

// EconomyInBlockActiveForIndex reports whether block index commits (and enforces) the economy set.
func EconomyInBlockActiveForIndex(index uint64) bool {
	return index >= 1 && index >= EconomyInBlockActivationHeight()
}

// BlockTx is a typed economy transaction carried in a block's committed set. Kind selects the
// deterministic applier; Body is the kind-specific payload. The pair hashes canonically so a set of
// mixed kinds commits to one merkle root.
type BlockTx struct {
	Kind string          `json:"kind"`
	Body json.RawMessage `json:"body"`
}

// canonicalBytes returns deterministic bytes for hashing: the kind tag, a separator, then the body
// with insignificant JSON whitespace removed so re-serialization does not change the hash.
func (t BlockTx) canonicalBytes() []byte {
	var buf bytes.Buffer
	buf.WriteString(t.Kind)
	buf.WriteByte(0x1f) // unit separator: kind and body cannot run together
	if len(t.Body) > 0 {
		// Compact strips insignificant whitespace; on malformed JSON fall back to the raw bytes so
		// the hash is still a deterministic function of the input rather than silently empty.
		if err := json.Compact(&buf, t.Body); err != nil {
			buf.Write(t.Body)
		}
	}
	return buf.Bytes()
}

// HashHex is the canonical SHA-256 of the typed transaction, hex-encoded.
func (t BlockTx) HashHex() string {
	sum := sha256.Sum256(t.canonicalBytes())
	return hex.EncodeToString(sum[:])
}

// blockTxApplyRank is the consensus apply order inside one committed economy set.
// Debit-creating kinds run first so a same-block open exists before a settle spends it.
// Settles and service burns run next. Finalize, cancel, and close run last so they refund
// only what those spends left. Hash is the tiebreak: the order stays total and identical
// on every producer. Apply does not re-sort; both producing nodes must ship this together.
func blockTxApplyRank(bt BlockTx) int {
	switch bt.Kind {
	case BlockTxFuzzEscrowOpen, escrowOpenV2Kind, BlockTxOrderCreate, BlockTxHmsMarketPay, BlockTxFuzzEscrowReopen, escrowReopenV2Kind:
		return 0
	case BlockTxFuzzEscrowClose, escrowCloseV2Kind:
		return 2
	case BlockTxFuzzSettle:
		if fuzzSettleKindCloses(bt.Body) {
			return 2
		}
		return 1
	default:
		// fuzz_settle spends, service_burn_v1 / sup_burn_fee_v1, and every other kind.
		return 1
	}
}

func fuzzSettleKindCloses(raw json.RawMessage) bool {
	var body struct {
		SettleKind string `json:"settle_kind"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &body) != nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(body.SettleKind)) {
	case "finalize", "close":
		return true
	default:
		return false
	}
}

// orderBlockTxs returns the set in apply rank, then tx hash ascending. Hash remains the
// tiebreak so the order is a strict total order, independent of arrival time.
func orderBlockTxs(set []BlockTx) []BlockTx {
	out := make([]BlockTx, len(set))
	copy(out, set)
	sort.Slice(out, func(i, j int) bool {
		ri, rj := blockTxApplyRank(out[i]), blockTxApplyRank(out[j])
		if ri != rj {
			return ri < rj
		}
		return out[i].HashHex() < out[j].HashHex()
	})
	return out
}

// blockTxMerkleRoot is the domain-separated SHA-256 merkle root over the ordered typed set,
// intentionally the same scheme as txSetMerkleRoot (0x00 leaf / 0x01 node, odd duplicated, empty
// set -> ""). Leaves are each tx's canonical hash.
func blockTxMerkleRoot(ordered []BlockTx) string {
	hashes := make([]string, len(ordered))
	for i, t := range ordered {
		hashes[i] = t.HashHex()
	}
	return merkleRootHex(hashes)
}
