package chain

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Transactions-in-block (issue #2, phase 1): a block commits an ordered set of transfer bodies and
// a merkle root over that set (block.TxSet / block.TxSetRoot). Followers and resync apply exactly
// the block's set, instead of draining each node's local tx_pool in a wall-clock (received_at)
// order. This file holds the pure, deterministic pieces: the activation gate, the ordering rule and
// the merkle root. Wiring into the producer/apply paths is gated and phased (shadow first).

// defaultTxSetActivationHeight is a far-ahead sentinel: the feature is OFF until an operator sets a
// concrete height. Until then TxSetActiveForIndex is always false, the header fields stay empty,
// and block hashes are byte-identical to today.
const defaultTxSetActivationHeight uint64 = 1 << 62

var (
	txSetHeightOnce sync.Once
	txSetHeight     uint64
)

// TxSetActivationHeight is the first block index that commits and enforces a transaction set in the
// block. Disabled by default; set HACKME_TXSET_ACTIVATION_HEIGHT=<uint64 >= 1> only after the
// shadow window is clean and the boundary block has a hub-DB checkpoint.
func TxSetActivationHeight() uint64 {
	txSetHeightOnce.Do(func() {
		txSetHeight = defaultTxSetActivationHeight
		if v := strings.TrimSpace(os.Getenv("HACKME_TXSET_ACTIVATION_HEIGHT")); v != "" {
			if n, err := strconv.ParseUint(v, 10, 64); err == nil && n >= 1 {
				txSetHeight = n
			}
		}
	})
	return txSetHeight
}

// ResetTxSetActivationHeightForTest clears the cached env-resolved height (tests only).
func ResetTxSetActivationHeightForTest() {
	txSetHeightOnce = sync.Once{}
	txSetHeight = 0
}

// TxSetActiveForIndex reports whether block index commits (and enforces) a transaction set.
func TxSetActiveForIndex(index uint64) bool {
	return index >= 1 && index >= TxSetActivationHeight()
}

// TxSetShadowEnabled turns on compute-and-log of the deterministic block tx set + root WITHOUT
// changing the block header or how transfers are applied. Observation only, so it is safe to run on
// the live producer below the activation height. Toggle with HACKME_TXSET_SHADOW=1.
func TxSetShadowEnabled() bool {
	return strings.TrimSpace(os.Getenv("HACKME_TXSET_SHADOW")) == "1"
}

// orderTransfersForBlock returns pool ordered by the block-commit rule: fee descending, then
// tx_hash ascending. received_at is NOT part of the order, so every node derives the same order
// regardless of when it received each tx. tx_hash is unique per pending tx, so this is a strict
// total order (fully deterministic, no reliance on input order). Per-sender nonce ordering is NOT
// imposed here; it is enforced at apply time (a nonce-gapped tx is left pending for a later block),
// which keeps the order a clean total order instead of a non-transitive comparator.
func orderTransfersForBlock(pool []pendingTransfer) []pendingTransfer {
	out := make([]pendingTransfer, len(pool))
	copy(out, pool)
	sort.Slice(out, func(i, j int) bool {
		if out[i].tx.FeeUnits != out[j].tx.FeeUnits {
			return out[i].tx.FeeUnits > out[j].tx.FeeUnits
		}
		return out[i].hash < out[j].hash
	})
	return out
}

// txSetMerkleRoot is a domain-separated SHA-256 merkle root over the ordered tx hashes. Empty set
// -> "" (so block.TxSetRoot stays omitempty and out of the header hash). Leaves are tagged 0x00 and
// internal nodes 0x01 to prevent second-preimage/leaf-node confusion; an odd level duplicates its
// last node.
func txSetMerkleRoot(ordered []pendingTransfer) string {
	hashes := make([]string, len(ordered))
	for i, p := range ordered {
		hashes[i] = p.hash
	}
	return merkleRootHex(hashes)
}

// merkleRootHex is the one domain-separated SHA-256 merkle builder shared by every committed-set
// root (transfer shadow root, typed committed-set root, economy set root): 0x00 leaf / 0x01 node,
// odd level duplicates the last node, empty set -> "". Leaves are each entry's identity hash (hex);
// a non-hex hash is itself hashed so the entry is still bound in deterministically.
func merkleRootHex(hashes []string) string {
	if len(hashes) == 0 {
		return ""
	}
	level := make([][]byte, 0, len(hashes))
	for _, h := range hashes {
		raw, err := hex.DecodeString(h)
		if err != nil || len(raw) == 0 {
			sum := sha256.Sum256([]byte(h))
			raw = sum[:]
		}
		leaf := sha256.Sum256(append([]byte{0x00}, raw...))
		level = append(level, leaf[:])
	}
	for len(level) > 1 {
		next := make([][]byte, 0, (len(level)+1)/2)
		for i := 0; i < len(level); i += 2 {
			right := level[i]
			if i+1 < len(level) {
				right = level[i+1]
			}
			buf := make([]byte, 0, 1+len(level[i])+len(right))
			buf = append(buf, 0x01)
			buf = append(buf, level[i]...)
			buf = append(buf, right...)
			node := sha256.Sum256(buf)
			next = append(next, node[:])
		}
		level = next
	}
	return hex.EncodeToString(level[0])
}

// ErrTxSetRootMismatch is returned when a block's committed tx_set_root does not equal the merkle
// root recomputed over its tx_set. At/above the activation height such a block is not accepted.
var ErrTxSetRootMismatch = errors.New("tx_set_root_mismatch")

// The committed-set encode/decode/apply moved to economy_committed_set.go when block.TxSet was
// generalized from transfer-bodies-only to a typed BlockTx set (issue #2, step 3). txset.go keeps
// the transfer ordering, the shared merkle builder and the transfer shadow.

// recordTxSetShadow writes one observation row per block: the deterministic committed order and
// merkle root over the transfers this node applied, alongside the order it actually applied them in
// from its local mempool. diverged=1 means the apply order was not already the deterministic order
// (a precursor to a cross-node outcome difference under tight balances/nonces). It mutates only the
// observation table, never consensus state, and is called only when TxSetShadowEnabled().
//
// applied holds the pendingTransfer items in the order they were actually applied this block.
func (s *Service) recordTxSetShadow(ctx context.Context, txq queryRowExecContext, blockIndex uint64, blockHash string, applied []pendingTransfer) error {
	appliedHashes := make([]string, len(applied))
	for i, p := range applied {
		appliedHashes[i] = p.hash
	}
	det := orderTransfersForBlock(applied)
	detHashes := make([]string, len(det))
	for i, p := range det {
		detHashes[i] = p.hash
	}
	diverged := 0
	if len(detHashes) != len(appliedHashes) {
		diverged = 1
	} else {
		for i := range detHashes {
			if detHashes[i] != appliedHashes[i] {
				diverged = 1
				break
			}
		}
	}
	detJSON, _ := json.Marshal(detHashes)
	appliedJSON, _ := json.Marshal(appliedHashes)
	_, err := txq.ExecContext(ctx,
		`INSERT INTO txset_shadow (block_index, block_hash, det_root, det_hashes, applied_hashes, diverged, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, strftime('%s','now'))
		 ON CONFLICT(block_index) DO UPDATE SET block_hash=excluded.block_hash, det_root=excluded.det_root,
		   det_hashes=excluded.det_hashes, applied_hashes=excluded.applied_hashes,
		   diverged=excluded.diverged, created_at=excluded.created_at`,
		blockIndex, blockHash, txSetMerkleRoot(det), string(detJSON), string(appliedJSON), diverged)
	return err
}
