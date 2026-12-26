package chain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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
// (3) SUP transfers; (4) other economy txs by apply rank (open/create, then settle/burn, then
// close) and tx_hash. Tiers 2–3 land with HMS/SUP; this increment builds tier 1 (transfers) and
// the dispatch slot for the rest.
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

const (
	// maxEncodedBlockTxBytes bounds a single committed ENVELOPE (json.Marshal(BlockTx), not the raw
	// body) at admission, for every kind. The encoded envelope is what counts against the block byte
	// budget, and JSON escaping can expand a body several-fold (e.g. a memo of '<' runes becomes
	// <, 6 bytes each), so bounding the raw request size is not enough. Kept strictly below
	// maxCommittedSetBytes so any single surviving entry always fits — truncation never strands one.
	maxEncodedBlockTxBytes = 1 << 20 // 1 MiB
	// maxCommittedSetBytes bounds the whole committed set a producer puts in one block. Producer-side
	// only: a follower verifies tx_set_root over whatever the block carries, so truncation cannot
	// cause divergence. This is DEFENSE-IN-DEPTH, not a full sync-safety guarantee: the linear-sync
	// preview reads several WHOLE blocks through a 4 MiB limit (p2p/manager.go:569) before the 8 MiB
	// block-fetch limit applies, so no fixed per-block budget makes a backlog of near-budget blocks
	// reliably syncable. The real fix (header-only preview + byte-bounded paged fetch) is an
	// ACTIVATION BLOCKER tracked in step3-economy-impl.md; the conservative 2 MiB here keeps a single
	// block well under the 4 MiB preview in the meantime.
	maxCommittedSetBytes = 2 << 20 // 2 MiB
)

// transferEnvelopeTooLarge reports whether a marshalled transfer body would exceed
// the per-entry committed envelope cap. Admission uses this so one SUP/HMS memo
// cannot sit pending forever and stall later tiers.
func transferEnvelopeTooLarge(kind string, body []byte) bool {
	n, err := encodedBlockTxSize(BlockTx{Kind: kind, Body: body})
	return err != nil || n > maxEncodedBlockTxBytes
}

// encodedBlockTxSize is the byte length of the committed envelope exactly as encodeCommittedSet
// marshals it — the size that counts against the block byte budget.
func encodedBlockTxSize(bt BlockTx) (int, error) {
	raw, err := json.Marshal(bt)
	if err != nil {
		return 0, err
	}
	return len(raw), nil
}

// truncateCommittedSetToBudget returns the longest prefix of the ordered set whose encoded size
// (as encodeCommittedSet marshals it, plus array-element overhead) stays within maxCommittedSetBytes.
// Transfer tiers sort ahead of the economy tier, so when a block is over budget it is the lower-
// priority economy entries that spill to the next block, not transfers. Every economy entry has been
// bounded to maxEncodedBlockTxBytes (< budget) at admission/selection, so no single entry can stall
// truncation here.
func truncateCommittedSetToBudget(ordered []BlockTx) ([]BlockTx, error) {
	sizes := make([]int, len(ordered))
	total := 2
	for i, bt := range ordered {
		raw, err := json.Marshal(bt)
		if err != nil {
			return nil, err
		}
		sizes[i] = len(raw) + 1
		total += sizes[i]
	}
	if total <= maxCommittedSetBytes {
		return ordered, nil
	}
	// Keep the transfer prefix, then reserve part of the remaining budget for
	// settlement and finalize so a padded order_create prefix cannot drop them.
	keep := make([]bool, len(ordered))
	used := 2
	econStart := 0
	for i, bt := range ordered {
		if isEconomyCommittedKind(bt.Kind) {
			econStart = i
			break
		}
		if used+sizes[i] > maxCommittedSetBytes {
			return ordered[:i], nil
		}
		keep[i] = true
		used += sizes[i]
		econStart = i + 1
	}
	remain := maxCommittedSetBytes - used
	reserve := remain / 2
	later := 0
	for i := econStart; i < len(ordered); i++ {
		if blockTxApplyRank(ordered[i]) >= 1 && later+sizes[i] <= reserve {
			keep[i] = true
			later += sizes[i]
		}
	}
	left := remain - later
	for i := econStart; i < len(ordered); i++ {
		if keep[i] || blockTxApplyRank(ordered[i]) != 0 {
			continue
		}
		if sizes[i] <= left {
			keep[i] = true
			left -= sizes[i]
		}
	}
	for i := econStart; i < len(ordered); i++ {
		if keep[i] || blockTxApplyRank(ordered[i]) < 1 {
			continue
		}
		if sizes[i] <= left {
			keep[i] = true
			left -= sizes[i]
		}
	}
	out := make([]BlockTx, 0, len(ordered))
	for i, bt := range ordered {
		if keep[i] {
			out = append(out, bt)
		}
	}
	return out, nil
}

func isEconomyCommittedKind(kind string) bool {
	switch kind {
	case BlockTxHmsMint, BlockTxHmsMarketPay, BlockTxSupMint, BlockTxSupBurnFee,
		BlockTxOrderCreate, BlockTxFuzzSettle, BlockTxFuzzEscrowOpen, BlockTxFuzzEscrowClose,
		BlockTxFuzzEscrowReopen, BlockTxServiceBurn, escrowOpenV2Kind, escrowCloseV2Kind,
		escrowReopenV2Kind, escrowSettleV2Kind:
		return true
	default:
		return false
	}
}

// maxEconomyLoadBytes caps the body bytes one block build pulls out of economy_pool while holding
// s.mu. The committed economy tier can contribute at most maxCommittedSetBytes to a block (and the
// transfer tiers compete for that same budget), so loading far past it is wasted memory — the excess
// would only be dropped by truncateCommittedSetToBudget. Without this cap a backlog of up to
// defaultEconomyTxMaxBatch entries at maxEncodedBlockTxBytes each (~512 MiB) could be materialized
// under the lock on every block. The cap sits comfortably above the committed budget so filtering
// (oversized / over-cap) still has headroom to leave a full block's worth of valid entries.
const maxEconomyLoadBytes = 8 << 20

// loadPendingEconomyTxs reads pending economy pool entries as typed envelopes (producer side),
// in the same order orderBlockTxs commits (apply rank, then tx_hash), so the bounded prefix
// loaded here is the prefix the committed set would keep. The caller re-orders/tiers; this
// bounds both the row count (limit) and the bytes materialized (maxEconomyLoadBytes).
// The CASE ranks must match blockTxApplyRank.
func (s *Service) loadPendingEconomyTxs(ctx context.Context, limit int) ([]BlockTx, error) {
	if limit <= 0 {
		limit = defaultEconomyTxMaxBatch
	}
	// Load settlement and finalize before rank-0 creates. A padded order backlog
	// used to fill the 8 MiB read and hide every later settle row.
	settle, err := s.loadPendingEconomyRank(ctx, limit, 1)
	if err != nil {
		return nil, err
	}
	closeRows, err := s.loadPendingEconomyRank(ctx, limit, 2)
	if err != nil {
		return nil, err
	}
	creates, err := s.loadPendingEconomyRank(ctx, limit, 0)
	if err != nil {
		return nil, err
	}
	out := make([]BlockTx, 0, len(settle)+len(closeRows)+len(creates))
	out = append(out, creates...)
	out = append(out, settle...)
	out = append(out, closeRows...)
	return out, nil
}

func (s *Service) loadPendingEconomyRank(ctx context.Context, limit, rank int) ([]BlockTx, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT kind, body_json FROM economy_pool WHERE status='pending'
		 AND CASE
		   WHEN kind IN ('fuzz_escrow_open_v1','fuzz_escrow_open_v2','order_create_v1','hms_market_pay_v1','fuzz_escrow_reopen_v1','fuzz_escrow_reopen_v2') THEN 0
		   WHEN kind IN ('fuzz_escrow_close_v1','fuzz_escrow_close_v2') THEN 2
		   WHEN kind = 'fuzz_settle_v1' AND lower(COALESCE(json_extract(body_json,'$.settle_kind'),'')) IN ('finalize','close') THEN 2
		   ELSE 1
		 END = ?
		 ORDER BY tx_hash ASC LIMIT ?`, rank, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BlockTx
	var loaded int
	budget := maxEconomyLoadBytes / 2
	if rank == 0 {
		budget = maxEconomyLoadBytes
	}
	for rows.Next() {
		var kind, body string
		if err := rows.Scan(&kind, &body); err != nil {
			return nil, err
		}
		out = append(out, BlockTx{Kind: kind, Body: json.RawMessage(body)})
		if loaded += len(body); loaded >= budget {
			break
		}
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
	econ, err = s.refreshEscrowCloseV2ProducerTier(ctx, econ)
	if err != nil {
		return nil, err
	}
	kept, err := s.filterOversizedEconomyTxs(ctx, orderBlockTxs(econ))
	if err != nil {
		return nil, err
	}
	kept, err = s.filterReservedEconomySpends(ctx, kept)
	if err != nil {
		return nil, err
	}
	return s.filterOverCapMints(ctx, kept)
}

// filterReservedEconomySpends is producer-only. Consensus apply still books a
// committed order_create from canonical balances; local v2 holds must not become
// a block-validity input.
func (s *Service) filterReservedEconomySpends(ctx context.Context, ordered []BlockTx) ([]BlockTx, error) {
	var walletAddr string
	_ = s.db.QueryRowContext(ctx, `SELECT address FROM wallet WHERE id = 1`).Scan(&walletAddr)
	var walletBal uint64
	_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(balance_units,0) FROM wallet WHERE id = 1`).Scan(&walletBal)
	kept := make([]BlockTx, 0, len(ordered))
	for _, bt := range ordered {
		if bt.Kind != BlockTxOrderCreate {
			kept = append(kept, bt)
			continue
		}
		var body OrderCreateBody
		if json.Unmarshal(bt.Body, &body) != nil {
			kept = append(kept, bt)
			continue
		}
		blocked, err := s.escrowReservationBlocksSpend(ctx, "hmc", walletAddr, walletBal, body.TotalDebitUnits)
		if err != nil {
			return nil, err
		}
		if blocked {
			continue
		}
		kept = append(kept, bt)
	}
	return kept, nil
}

// filterOversizedEconomyTxs drops any pending economy entry whose encoded envelope exceeds
// maxEncodedBlockTxBytes and marks its pool row rejected(oversized). Admission bounds the envelope
// for every kind, so this only cleans up entries that predate the bound (or a future kind that
// forgot it); without it an oversized entry would never fit the budget, stay pending, and block
// every higher-hash economy entry forever.
func (s *Service) filterOversizedEconomyTxs(ctx context.Context, ordered []BlockTx) ([]BlockTx, error) {
	kept := make([]BlockTx, 0, len(ordered))
	for _, bt := range ordered {
		n, err := encodedBlockTxSize(bt)
		if err != nil {
			return nil, err
		}
		if n > maxEncodedBlockTxBytes {
			if err := s.markEconomyPoolRejected(ctx, bt.HashHex(), "oversized"); err != nil {
				return nil, err
			}
			continue
		}
		kept = append(kept, bt)
	}
	return kept, nil
}

// filterOverCapMints drops mint candidates that would breach the token supply cap at their apply
// point from the producer's ordered tier, mirroring the applier's cap arithmetic in tier order
// (idempotent replays and — for SUP — retired-admin mints book nothing, so they are left for the
// applier to no-op). Excluded candidates are marked rejected in the pool so the producer does not
// keep re-selecting them and hard-fail block production every round. The import/replay path keeps
// the authoritative hard reject (ErrHmsMintCapExceeded / ErrSupMintCapExceeded), so a block that a
// (misbehaving) producer still fills with an over-cap mint is rejected by followers.
func (s *Service) filterOverCapMints(ctx context.Context, ordered []BlockTx) ([]BlockTx, error) {
	var hasHms, hasSup bool
	for _, bt := range ordered {
		switch bt.Kind {
		case BlockTxHmsMint:
			hasHms = true
		case BlockTxSupMint:
			hasSup = true
		}
	}
	if !hasHms && !hasSup {
		return ordered, nil
	}
	var hmsMinted, hmsMax, supMinted, supMax uint64
	var err error
	if hasHms {
		if hmsMax, err = s.hmsMaxSupplyUnits(ctx, s.db); err != nil {
			return nil, err
		}
		if hmsMinted, err = s.hmsTotalMintedUnits(ctx, s.db); err != nil {
			return nil, err
		}
	}
	supRetired := false
	if hasSup {
		if ec, _ := s.SUPEconomics(ctx); ec.AdminMintRetired {
			supRetired = true // applier soft-skips every SUP mint; leave them for the applier to no-op
		} else {
			if supMax, err = s.supMintCapUnits(ctx, s.db); err != nil {
				return nil, err
			}
			if supMinted, err = s.supTotalMintedUnits(ctx, s.db); err != nil {
				return nil, err
			}
		}
	}
	kept := make([]BlockTx, 0, len(ordered))
	for _, bt := range ordered {
		switch bt.Kind {
		case BlockTxHmsMint:
			var body HmsMintBody
			if err := json.Unmarshal(bt.Body, &body); err != nil {
				return nil, err
			}
			seen, err := s.mintHistoryHas(ctx, "hms_tx_history", "hms-"+mintIdempotencyMetaKey(metaHMSMintIdemPrefix, strings.TrimSpace(body.To), body.AmountUnits, body.Memo))
			if err != nil {
				return nil, err
			}
			if seen { // idempotent replay: books nothing, applier no-ops it
				kept = append(kept, bt)
				continue
			}
			if hmsMinted > hmsMax || body.AmountUnits > hmsMax-hmsMinted {
				if err := s.markEconomyPoolRejected(ctx, bt.HashHex(), "cap_exceeded"); err != nil {
					return nil, err
				}
				continue
			}
			hmsMinted += body.AmountUnits
			kept = append(kept, bt)
		case BlockTxSupMint:
			if supRetired {
				kept = append(kept, bt)
				continue
			}
			var body SupMintBody
			if err := json.Unmarshal(bt.Body, &body); err != nil {
				return nil, err
			}
			seen, err := s.mintHistoryHas(ctx, "sup_tx_history", "sup-"+mintIdempotencyMetaKey(metaSUPMintIdemPrefix, strings.TrimSpace(body.To), body.AmountUnits, body.Memo))
			if err != nil {
				return nil, err
			}
			if seen {
				kept = append(kept, bt)
				continue
			}
			if supMinted > supMax || body.AmountUnits > supMax-supMinted {
				if err := s.markEconomyPoolRejected(ctx, bt.HashHex(), "cap_exceeded"); err != nil {
					return nil, err
				}
				continue
			}
			supMinted += body.AmountUnits
			kept = append(kept, bt)
		default:
			kept = append(kept, bt)
		}
	}
	return kept, nil
}

// mintHistoryHas reports whether a mint with txHash was already applied (its history row exists),
// mirroring the idempotency check the appliers run. table is a fixed internal identifier, not input.
func (s *Service) mintHistoryHas(ctx context.Context, table, txHash string) (bool, error) {
	var seen string
	err := s.db.QueryRowContext(ctx, `SELECT tx_hash FROM `+table+` WHERE tx_hash=?`, txHash).Scan(&seen)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return false, err
}

// markEconomyPoolRejected records a producer-side disposition for a pending candidate the producer
// excluded, so the next production round advances instead of re-selecting the same failing entry.
func (s *Service) markEconomyPoolRejected(ctx context.Context, txHash, code string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE economy_pool SET status='rejected', reject_code=? WHERE tx_hash=? AND status='pending'`,
		code, txHash)
	return err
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
			if _, err := s.applyTransferItem(ctx, tx, b.Index, b.Hash, pendingTransfer{hash: h, tx: txv}, walletAddr, devAddr, b.Timestamp); err != nil {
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
			if _, err := s.applyHmsTransferItem(ctx, tx, b.Index, b.Hash, pendingHms{hash: h, tx: txv}, hmsTreasury, b.Timestamp); err != nil {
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
			if _, err := s.applySupTransferItem(ctx, tx, b.Index, b.Hash, pendingSup{hash: h, tx: txv}, b.Timestamp); err != nil {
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
