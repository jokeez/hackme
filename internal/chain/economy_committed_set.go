package chain

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"hackme/internal/block"
)

// Typed committed set (issue #2, step 3 structural increment). Step 2 committed a block's HMC
// transfers as bare transfer bodies in block.TxSet. This generalizes block.TxSet to an ordered,
// tiered list of typed BlockTx{kind,body} envelopes under ONE tx_set_root, so HMC transfers, HMS/SUP
// transfers (later) and other economy transactions (order_create, …) all travel in one committed
// set. The format is only populated/enforced at/above the activation height, which stays unset.
//
// Total order is tiered by asset so a fixed tier never reshuffles when another asset's fee is larger
// (user decision): (1) HMC transfers fee DESC then tx_hash ASC — exactly step 2; (2) HMS transfers;
// (3) SUP transfers; (4) other economy txs by tx_hash. Tiers 2–3 land with HMS/SUP; this increment
// builds tier 1 (transfers) and the dispatch slot for the rest.
//
// The merkle leaf for every entry is its canonical identity hash — a transfer's own HashHex, an
// economy tx's BlockTx.HashHex — so a transfer-only set has the SAME root here as under step 2.

// committedTxIdentity returns the canonical identity hash of a committed entry (the merkle leaf).
func committedTxIdentity(bt BlockTx) (string, error) {
	if bt.Kind == BlockTxTransfer {
		var tx TransferTx
		if err := json.Unmarshal(bt.Body, &tx); err != nil {
			return "", fmt.Errorf("committed set: transfer body: %w", err)
		}
		return tx.HashHex()
	}
	return bt.HashHex(), nil
}

// committedSetRoot is the merkle root over the ordered set's identity hashes (shared scheme).
func committedSetRoot(ordered []BlockTx) (string, error) {
	if len(ordered) == 0 {
		return "", nil
	}
	hashes := make([]string, len(ordered))
	for i, bt := range ordered {
		h, err := committedTxIdentity(bt)
		if err != nil {
			return "", err
		}
		hashes[i] = h
	}
	return merkleRootHex(hashes), nil
}

// committedTransferTier wraps HMC transfers (already in step-2 order: fee DESC, tx_hash ASC) as
// transfer_v1 envelopes — the first tier of the committed set.
func committedTransferTier(ordered []pendingTransfer) ([]BlockTx, error) {
	out := make([]BlockTx, 0, len(ordered))
	for _, p := range ordered {
		body, err := json.Marshal(p.tx)
		if err != nil {
			return nil, err
		}
		out = append(out, BlockTx{Kind: BlockTxTransfer, Body: body})
	}
	return out, nil
}

// encodeCommittedSet serializes the ordered typed set into block.TxSet (nil for empty, so TxSet
// stays omitempty and an empty set keeps the legacy header hash).
func encodeCommittedSet(ordered []BlockTx) ([]json.RawMessage, error) {
	if len(ordered) == 0 {
		return nil, nil
	}
	out := make([]json.RawMessage, len(ordered))
	for i, bt := range ordered {
		raw, err := json.Marshal(bt)
		if err != nil {
			return nil, err
		}
		out[i] = raw
	}
	return out, nil
}

// decodeCommittedSet parses block.TxSet back into typed envelopes in committed order.
func decodeCommittedSet(b *block.Block) ([]BlockTx, error) {
	if len(b.TxSet) == 0 {
		return nil, nil
	}
	out := make([]BlockTx, 0, len(b.TxSet))
	for _, raw := range b.TxSet {
		var bt BlockTx
		if err := json.Unmarshal(raw, &bt); err != nil {
			return nil, fmt.Errorf("committed set decode: %w", err)
		}
		out = append(out, bt)
	}
	return out, nil
}

// applyCommittedBlockTxs applies exactly the typed set committed in the block, in its order, instead
// of draining local mempools. Used at/above the activation height so every node applies the same set
// identically. It verifies the committed merkle root first; on mismatch it returns ErrTxSetRootMismatch
// and applies nothing, so the caller rejects the block. A valid-but-unbookable economy tx (e.g.
// insufficient balance) is skipped (books nothing) without failing the block, mirroring an
// underfunded HMC transfer.
func (s *Service) applyCommittedBlockTxs(ctx context.Context, tx *sql.Tx, b *block.Block) error {
	items, err := decodeCommittedSet(b)
	if err != nil {
		return err
	}
	root, err := committedSetRoot(items)
	if err != nil {
		return err
	}
	if root != strings.TrimSpace(b.TxSetRoot) {
		return fmt.Errorf("%w: block %d committed %q computed %q", ErrTxSetRootMismatch, b.Index, b.TxSetRoot, root)
	}
	var walletAddr string
	if err := tx.QueryRowContext(ctx, `SELECT address FROM wallet WHERE id = 1`).Scan(&walletAddr); err != nil {
		return err
	}
	devAddr := DevFeeAddress
	for _, bt := range items {
		if bt.Kind == BlockTxTransfer {
			var txv TransferTx
			if err := json.Unmarshal(bt.Body, &txv); err != nil {
				return fmt.Errorf("committed set: transfer body: %w", err)
			}
			h, err := txv.HashHex()
			if err != nil {
				return err
			}
			if _, err := s.applyTransferItem(ctx, tx, b.Index, b.Hash, pendingTransfer{hash: h, tx: txv}, walletAddr, devAddr); err != nil {
				return err
			}
			continue
		}
		if _, _, err := s.applyEconomyBlockTx(ctx, tx, b.Index, b.Timestamp, bt); err != nil {
			return err
		}
	}
	return nil
}
