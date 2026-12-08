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

// committedTxIdentity returns the merkle leaf of a committed entry: the hash of the WHOLE typed
// envelope (kind + body), the signature included for signed transfers — never just a transfer's
// signing payload. The block hash commits only tx_set_root, not the raw TxSet bytes, so if the leaf
// covered only the payload an in-flight signature swap (same payload, garbage sig) would keep the
// root and header hash intact while the applier re-verified the sig and skipped a transfer the
// producer had settled — same root, divergent state. Binding the full body closes that. The transfer
// identity hash (tx.HashHex) is still used inside the appliers for pool/history lookups.
func committedTxIdentity(bt BlockTx) (string, error) {
	return bt.HashHex(), nil
}

// committedSetRoot is the merkle root over the ordered set's identity hashes (shared scheme). It
// rejects a set with two identical leaves: the shared tree duplicates the last leaf for an odd count
// (CVE-2012-2459 shape), so an attacker could append a duplicate of the last entry and keep the root
// — and since the block hash commits only the root, the forged block would pass and apply that entry
// twice. No legitimate set has duplicate identities (transfers are unique by from/nonce, economy txs
// by id/payment), so rejecting duplicates closes the forgery without touching the shared builder.
func committedSetRoot(ordered []BlockTx) (string, error) {
	if len(ordered) == 0 {
		return "", nil
	}
	hashes := make([]string, len(ordered))
	seen := make(map[string]struct{}, len(ordered))
	for i, bt := range ordered {
		h, err := committedTxIdentity(bt)
		if err != nil {
			return "", err
		}
		if _, dup := seen[h]; dup {
			return "", fmt.Errorf("%w: duplicate committed entry %s", ErrTxSetRootMismatch, h)
		}
		seen[h] = struct{}{}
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

// committedHmsTransferTier wraps HMS transfers (ordered fee DESC, tx_hash ASC) as hms_transfer_v1
// envelopes — tier 2 of the committed set.
func committedHmsTransferTier(ordered []pendingHms) ([]BlockTx, error) {
	out := make([]BlockTx, 0, len(ordered))
	for _, p := range ordered {
		body, err := json.Marshal(p.tx)
		if err != nil {
			return nil, err
		}
		out = append(out, BlockTx{Kind: BlockTxHmsTransfer, Body: body})
	}
	return out, nil
}

// hmsTransferTier loads + orders the pending HMS transfers for the committed set (producer side).
func (s *Service) hmsTransferTier(ctx context.Context) ([]BlockTx, error) {
	pool, err := s.loadPendingHmsForBlock(ctx, DefaultHMSTransferMaxBatch)
	if err != nil {
		return nil, err
	}
	return committedHmsTransferTier(orderHmsTransfersForBlock(pool))
}

// committedSupTransferTier wraps SUP transfers (ordered fee DESC, tx_hash ASC) as sup_transfer_v1
// envelopes — tier 3 of the committed set.
func committedSupTransferTier(ordered []pendingSup) ([]BlockTx, error) {
	out := make([]BlockTx, 0, len(ordered))
	for _, p := range ordered {
		body, err := json.Marshal(p.tx)
		if err != nil {
			return nil, err
		}
		out = append(out, BlockTx{Kind: BlockTxSupTransfer, Body: body})
	}
	return out, nil
}

// supTransferTier loads + orders the pending SUP transfers for the committed set (producer side).
func (s *Service) supTransferTier(ctx context.Context) ([]BlockTx, error) {
	pool, err := s.loadPendingSupForBlock(ctx, DefaultSUPTransferMaxBatch)
	if err != nil {
		return nil, err
	}
	return committedSupTransferTier(orderSupTransfersForBlock(pool))
}

// defaultEconomyTxMaxBatch caps how many pending economy txs a block drains.
const defaultEconomyTxMaxBatch = 512

// loadPendingEconomyTxs reads pending economy pool entries as typed envelopes (producer side). The
// caller tiers/orders them; this just decodes kind+body.
func (s *Service) loadPendingEconomyTxs(ctx context.Context, limit int) ([]BlockTx, error) {
	if limit <= 0 {
		limit = defaultEconomyTxMaxBatch
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT kind, body_json FROM economy_pool WHERE status='pending' LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BlockTx
	for rows.Next() {
		var kind, body string
		if err := rows.Scan(&kind, &body); err != nil {
			return nil, err
		}
		out = append(out, BlockTx{Kind: kind, Body: json.RawMessage(body)})
	}
	return out, rows.Err()
}

// economyTier returns the pending economy txs ordered deterministically (tx_hash ASC) — the tier
// after the HMC/HMS/SUP transfer tiers in the committed set.
func (s *Service) economyTier(ctx context.Context) ([]BlockTx, error) {
	econ, err := s.loadPendingEconomyTxs(ctx, defaultEconomyTxMaxBatch)
	if err != nil {
		return nil, err
	}
	return orderBlockTxs(econ), nil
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
	hmsTreasury := ""
	hmsTreasuryLoaded := false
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
		if bt.Kind == BlockTxHmsTransfer {
			var txv HmsTransferTx
			if err := json.Unmarshal(bt.Body, &txv); err != nil {
				return fmt.Errorf("committed set: hms transfer body: %w", err)
			}
			h, err := txv.HashHex()
			if err != nil {
				return err
			}
			if !hmsTreasuryLoaded {
				hmsTreasury, err = s.hmsTreasuryAddress(ctx, tx)
				if err != nil {
					return err
				}
				// Fail closed: an unresolved treasury must not settle the fee leg to the empty
				// address (a valid fee would credit accounts.address='' — an address the validator
				// rejects). Reject the committed HMS tier instead; blocks without HMS transfers are
				// unaffected because this only runs when an HMS transfer is present.
				if strings.TrimSpace(hmsTreasury) == "" {
					return fmt.Errorf("%w: block %d carries HMS transfers but HMS treasury is unresolved", ErrTxSetRootMismatch, b.Index)
				}
				hmsTreasuryLoaded = true
			}
			// applyHmsTransferItem manages its own hms_tx_pool row (same as the HMC transfer path).
			if _, err := s.applyHmsTransferItem(ctx, tx, b.Index, b.Hash, pendingHms{hash: h, tx: txv}, hmsTreasury); err != nil {
				return err
			}
			continue
		}
		if bt.Kind == BlockTxSupTransfer {
			var txv SupTransferTx
			if err := json.Unmarshal(bt.Body, &txv); err != nil {
				return fmt.Errorf("committed set: sup transfer body: %w", err)
			}
			h, err := txv.HashHex()
			if err != nil {
				return err
			}
			// applySupTransferItem manages its own sup_tx_pool row (same as the HMC transfer path).
			if _, err := s.applySupTransferItem(ctx, tx, b.Index, b.Hash, pendingSup{hash: h, tx: txv}); err != nil {
				return err
			}
			continue
		}
		// Economy kinds (order_create, mints, market, SUP fee burn) are only valid at/above the
		// economy activation height. The producer only appends them when active, but a follower/replay
		// applies whatever the set carries; if the tx-set height is below the economy height, a block
		// in that interval could otherwise book an economy tx early. Reject it (the block is invalid),
		// while the transfer tiers above still apply in that interval.
		if !EconomyInBlockActiveForIndex(b.Index) {
			return fmt.Errorf("%w: block %d carries economy tx %q below the economy activation height", ErrTxSetRootMismatch, b.Index, bt.Kind)
		}
		applied, rej, err := s.applyEconomyBlockTx(ctx, tx, b.Index, b.Timestamp, bt)
		if err != nil {
			return err
		}
		// Clear the producer's local pool entry for this committed tx (no-op on a follower that
		// never held it): drop it when booked, mark it rejected otherwise so it is not re-drained.
		idh := bt.HashHex()
		if applied {
			if _, err := tx.ExecContext(ctx, `DELETE FROM economy_pool WHERE tx_hash=?`, idh); err != nil {
				return err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `UPDATE economy_pool SET status='rejected', reject_code=? WHERE tx_hash=?`, rej, idh); err != nil {
				return err
			}
		}
	}
	return nil
}
