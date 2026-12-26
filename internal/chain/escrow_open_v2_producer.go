package chain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"

	"hackme/api/escrowv2"
	"hackme/internal/block"
)

func (s *Service) escrowLocalTablesReady(ctx context.Context) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='local_fuzz_escrow_pending_owners'`).Scan(&n)
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// escrowOpenV2ProducerTier selects queued v2 opens for this height. Selection is
// persisted before bytes are returned. Bodies stay out of economy_pool. The
// caller must merge the result into the economy tier and re-order by apply rank.
func (s *Service) escrowOpenV2ProducerTier(ctx context.Context, nextIdx uint64, prefix []BlockTx, economy []BlockTx) ([]BlockTx, error) {
	if !EscrowOpenV2ActiveForIndex(nextIdx) || !EconomyInBlockActiveForIndex(nextIdx) {
		return nil, nil
	}
	ready, err := s.escrowLocalTablesReady(ctx)
	if err != nil {
		return nil, err
	}
	if !ready {
		return nil, nil
	}
	if err := s.reconcileEscrowCommittedSelectionsV2(ctx, nextIdx); err != nil {
		return nil, err
	}
	key := escrowOpenV2SelectionKey(nextIdx)
	cands, err := s.listEscrowOpenV2ProducerCandidates(ctx, key)
	if err != nil {
		return nil, err
	}
	chosen := make([]BlockTx, 0, len(cands))
	for _, cand := range cands {
		trialEcon := orderBlockTxs(append(append([]BlockTx{}, economy...), append(chosen, cand.preview)...))
		trial := append(append([]BlockTx{}, prefix...), trialEcon...)
		kept, err := truncateCommittedSetToBudget(trial)
		if err != nil {
			return nil, err
		}
		if !committedSetContains(kept, cand.preview) {
			// A previously selected body that no longer fits stays selected for
			// this height. The block still ships without it; post-commit reconcile
			// releases the omission. Halting production here would stall the chain.
			continue
		}
		bt, err := s.selectEscrowPendingV2(ctx, cand.operationID, key)
		if err != nil {
			return nil, err
		}
		chosen = append(chosen, bt)
	}
	return chosen, nil
}

type escrowOpenV2ProducerCandidate struct {
	operationID     string
	preview         BlockTx
	alreadySelected bool
}

func (s *Service) listEscrowOpenV2ProducerCandidates(ctx context.Context, key string) ([]escrowOpenV2ProducerCandidate, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT o.operation_id, o.body_json, d.state, COALESCE(d.selection_key,'')
FROM local_fuzz_escrow_pending_owners o
JOIN local_fuzz_escrow_pending_delivery d ON d.operation_id=o.operation_id
WHERE o.state='unqueued' AND d.state IN ('queued','selected')
ORDER BY CASE WHEN d.state='selected' AND d.selection_key=? THEN 0 ELSE 1 END, o.body_hash ASC`, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []escrowOpenV2ProducerCandidate
	for rows.Next() {
		var op, raw, state, storedKey string
		if err := rows.Scan(&op, &raw, &state, &storedKey); err != nil {
			return nil, err
		}
		if state == "selected" && storedKey != key {
			continue
		}
		if _, err := escrowv2.DecodeCanonical([]byte(raw)); err != nil {
			return nil, err
		}
		out = append(out, escrowOpenV2ProducerCandidate{
			operationID:     op,
			preview:         BlockTx{Kind: escrowv2.Kind, Body: json.RawMessage(raw)},
			alreadySelected: state == "selected",
		})
	}
	return out, rows.Err()
}

func committedSetContains(set []BlockTx, want BlockTx) bool {
	wantHash := want.HashHex()
	for _, bt := range set {
		if bt.Kind == want.Kind && bt.HashHex() == wantHash {
			return true
		}
	}
	return false
}

func (s *Service) afterEscrowOpenV2Commit(ctx context.Context, b *block.Block) error {
	if b == nil {
		return nil
	}
	ready, err := s.escrowLocalTablesReady(ctx)
	if err != nil {
		log.Printf("escrow v2 local recovery after block %d: %v", b.Index, err)
		return nil
	}
	if !ready {
		return nil
	}
	if err := s.reconcileEscrowCommittedSelectionsV2(ctx, b.Index+1); err != nil {
		log.Printf("escrow v2 selection reconcile after block %d: %v", b.Index, err)
		return nil
	}
	if _, err := s.recoverEscrowLocalV2(ctx); err != nil {
		log.Printf("escrow v2 local recovery after block %d: %v", b.Index, err)
	}
	if err := s.projectEscrowCloseAcceptedV2(ctx); err != nil {
		log.Printf("escrow v2 close prepaid projection after block %d: %v", b.Index, err)
	}
	if err := s.projectEscrowReopenAcceptedV2(ctx); err != nil {
		log.Printf("escrow v2 reopen prepaid projection after block %d: %v", b.Index, err)
	}
	if err := s.releaseClosedPrepaidHolds(ctx); err != nil {
		log.Printf("escrow v2 prepaid hold release after block %d: %v", b.Index, err)
	}
	if err := s.cancelTerminalEscrowV2Campaigns(ctx); err != nil {
		log.Printf("escrow v2 terminal campaign cancel after block %d: %v", b.Index, err)
	}
	if err := s.MirrorWalletRowFromAccounts(ctx); err != nil {
		log.Printf("escrow v2 wallet mirror after block %d: %v", b.Index, err)
	}
	// The block is already committed. Local cursor repair retries on the next
	// block, import, dispatch tick or startup; it must not rewind chain progress.
	return nil
}

// RecoverEscrowOpenV2 advances local v2 cursors from canonical receipts and
// releases producer selections omitted by already committed heights. Missing
// pending tables are a no-op so a fuzz-only store cannot fail chain import.
func (s *Service) RecoverEscrowOpenV2(ctx context.Context) error {
	ready, err := s.escrowLocalTablesReady(ctx)
	if err != nil {
		return err
	}
	if !ready {
		return nil
	}
	var maxIdx sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(block_index) FROM blocks`).Scan(&maxIdx); err != nil {
		return err
	}
	nextIdx := uint64(1)
	if maxIdx.Valid && maxIdx.Int64 >= 0 {
		nextIdx = uint64(maxIdx.Int64) + 1
	}
	if err := s.reconcileEscrowCommittedSelectionsV2(ctx, nextIdx); err != nil {
		return err
	}
	_, recoverErr := s.recoverEscrowLocalV2(ctx)
	if err := s.projectEscrowCloseAcceptedV2(ctx); err != nil {
		if recoverErr != nil {
			return recoverErr
		}
		return err
	}
	if err := s.projectEscrowReopenAcceptedV2(ctx); err != nil {
		if recoverErr != nil {
			return recoverErr
		}
		return err
	}
	if err := s.releaseClosedPrepaidHolds(ctx); err != nil {
		if recoverErr != nil {
			return recoverErr
		}
		return err
	}
	if err := s.cancelTerminalEscrowV2Campaigns(ctx); err != nil {
		if recoverErr != nil {
			return recoverErr
		}
		return err
	}
	return recoverErr
}

// cancelTerminalEscrowV2Campaigns marks Dig/Hunt rows cancelled after a v2 open
// is rejected or omitted. Prepaid reservations are already released; leaving
// pending_escrow would hold the drain plan and look like live work.
func (s *Service) cancelTerminalEscrowV2Campaigns(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `SELECT o.campaign_id FROM local_fuzz_escrow_reconciliation j JOIN local_fuzz_escrow_pending_owners o ON o.operation_id=j.operation_id WHERE j.state IN ('rejected','omitted')`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var campaigns []string
	for rows.Next() {
		var campaign string
		if err := rows.Scan(&campaign); err != nil {
			return err
		}
		campaigns = append(campaigns, campaign)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	now := timeNowUnix()
	for _, campaign := range campaigns {
		if _, err := s.db.ExecContext(ctx, `UPDATE fuzz_campaigns SET status='cancelled', completed_at=? WHERE id=? AND status IN (?, ?)`,
			now, campaign, escrowCampaignPendingEscrow, escrowCampaignAwaitingLaunch); err != nil {
			return err
		}
		if err := s.ReleaseEscrowSUPDiscount(ctx, campaign); err != nil {
			return err
		}
	}
	return nil
}

// reconcileEscrowCommittedSelectionsV2 resolves producer selection keys whose
// height is already committed. A missing receipt is omission only after that
// committed set is observed. Custom test selection keys are left untouched.
func (s *Service) reconcileEscrowCommittedSelectionsV2(ctx context.Context, nextIdx uint64) error {
	rows, err := s.db.QueryContext(ctx, `SELECT operation_id, selection_key FROM local_fuzz_escrow_pending_delivery WHERE state='selected'`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type sel struct{ op, key string }
	var selected []sel
	for rows.Next() {
		var row sel
		if err := rows.Scan(&row.op, &row.key); err != nil {
			return err
		}
		selected = append(selected, row)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, row := range selected {
		height, ok := parseEscrowOpenV2SelectionKey(row.key)
		if !ok {
			continue
		}
		if height >= nextIdx {
			if height > nextIdx {
				return fmt.Errorf("chain: escrow v2 selection key height %d is ahead of next block %d", height, nextIdx)
			}
			continue
		}
		var receipts int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_escrow_open_receipts WHERE operation_id=?`, row.op).Scan(&receipts); err != nil {
			return err
		}
		if receipts != 0 {
			continue
		}
		included, err := s.escrowOpenV2IncludedAtHeight(ctx, row.op, height)
		if err != nil {
			return err
		}
		if included {
			return fmt.Errorf("chain: escrow v2 %s included at height %d without a receipt", row.op, height)
		}
		if height > math.MaxInt64 {
			return fmt.Errorf("chain: escrow v2 selection height %d exceeds int64", height)
		}
		if _, err := s.releaseEscrowSelectedOmissionV2(ctx, row.op, row.key, int64(height)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) escrowOpenV2IncludedAtHeight(ctx context.Context, operationID string, height uint64) (bool, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT json FROM blocks WHERE block_index=?`, height).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("chain: escrow v2 selection height %d is not committed", height)
	}
	if err != nil {
		return false, err
	}
	var b block.Block
	if err := json.Unmarshal([]byte(raw), &b); err != nil {
		return false, err
	}
	items, err := decodeCommittedSet(&b)
	if err != nil {
		return false, err
	}
	var bodyJSON string
	if err := s.db.QueryRowContext(ctx, `SELECT body_json FROM local_fuzz_escrow_pending_owners WHERE operation_id=?`, operationID).Scan(&bodyJSON); err != nil {
		return false, err
	}
	want := BlockTx{Kind: escrowv2.Kind, Body: json.RawMessage(bodyJSON)}
	return committedSetContains(items, want), nil
}
