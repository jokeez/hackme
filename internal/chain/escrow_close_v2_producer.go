package chain

// Gated producer for close and settle v2. Queues stay on fuzz_escrow_close_v1
// and fuzz_settle_v1 until HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT is set and
// the next block is at or above that height. This file does not set that
// height and does not claim escrow v2 is complete.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"hackme/api/escrowclosev2"
	"hackme/api/escrowsettlev2"
)

func (s *Service) escrowCloseV2ProducerActive(ctx context.Context) bool {
	if s == nil {
		return false
	}
	return EscrowCloseV2ActiveForIndex(s.FeeEraTipHeight(ctx) + 1)
}

func (s *Service) campaignHasAcceptedOpenV2(ctx context.Context, q queryRowContext, campaignID string) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_escrow_open_receipts WHERE campaign_id=? AND outcome='accepted'`, campaignID).Scan(&n)
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

func escrowCloseV2OperationID(campaignID string, generation int, runs, bounty uint64) string {
	sum := sha256.Sum256([]byte(campaignID))
	return fmt.Sprintf("close-%s-%d-%d-%d", hex.EncodeToString(sum[:8]), generation, runs, bounty)
}

func escrowReopenV2OperationID(campaignID string, generation int, need uint64) string {
	sum := sha256.Sum256([]byte(campaignID))
	return fmt.Sprintf("reopen-%s-%d-%d", hex.EncodeToString(sum[:8]), generation, need)
}

func escrowSettleV2OperationID(eventID string, pay, fee uint64) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s:%d:%d", eventID, pay, fee)))
	return "settle-" + hex.EncodeToString(sum[:16])
}

func (s *Service) fuzzEscrowCloseV2BodyTx(ctx context.Context, tx *sql.Tx, campaignID string) (escrowclosev2.Body, bool, error) {
	ok, err := s.campaignHasAcceptedOpenV2(ctx, tx, campaignID)
	if err != nil || !ok {
		return escrowclosev2.Body{}, false, err
	}
	row, code, err := s.loadEscrowV2Ledger(ctx, tx, campaignID)
	if err != nil {
		return escrowclosev2.Body{}, false, err
	}
	if code != "" {
		return escrowclosev2.Body{}, false, nil
	}
	var closes int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_escrow_close_receipts WHERE campaign_id=? AND outcome='accepted'`, campaignID).Scan(&closes); err != nil {
		return escrowclosev2.Body{}, false, err
	}
	body := escrowclosev2.Body{
		OperationID:       escrowCloseV2OperationID(campaignID, closes+1, row.runsLeft(), row.bountyLeft()),
		CampaignID:        campaignID,
		RunsRefundUnits:   row.runsLeft(),
		BountyRefundUnits: row.bountyLeft(),
		RefundUnits:       row.runsLeft() + row.bountyLeft(),
		DebitAddress:      row.debitAddress,
		PayerAddress:      row.payerAddress,
	}
	if err := body.ValidateTerms(); err != nil {
		return escrowclosev2.Body{}, false, err
	}
	return body, true, nil
}

func insertEscrowCloseV2Tx(ctx context.Context, tx *sql.Tx, body escrowclosev2.Body) error {
	var pending int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM economy_pool WHERE kind=? AND status='pending' AND json_extract(body_json,'$.campaign_id')=?`, escrowCloseV2Kind, body.CampaignID).Scan(&pending); err != nil {
		return err
	}
	if pending > 0 {
		return nil
	}
	raw, err := body.CanonicalJSON()
	if err != nil {
		return err
	}
	bt := BlockTx{Kind: escrowCloseV2Kind, Body: raw}
	_, err = tx.ExecContext(ctx,
		`INSERT INTO economy_pool (tx_hash, kind, body_json, from_address, received_at, status, reject_code)
		 VALUES (?,?,?,?,?, 'pending', '') ON CONFLICT(tx_hash) DO NOTHING`,
		bt.HashHex(), escrowCloseV2Kind, string(raw), body.DebitAddress, time.Now().Unix())
	return err
}

func (s *Service) queueEscrowTerminalV2(ctx context.Context, body FuzzSettleBody) (FuzzSettleQueue, bool, error) {
	var out FuzzSettleQueue
	ok, err := s.campaignHasAcceptedOpenV2(ctx, s.db, body.CampaignID)
	if err != nil || !ok {
		return out, false, err
	}
	switch body.SettleKind {
	case "finalize", "close":
		if err := s.queueEscrowCloseV2Now(ctx, body.CampaignID); err != nil {
			return out, true, err
		}
		out.Pending = true
		return out, true, nil
	}
	settle, err := s.fuzzEscrowSettleV2Body(ctx, body)
	if err != nil {
		return out, true, err
	}
	if err := s.retirePendingLegacySettle(ctx, settle.EventID); err != nil {
		return out, true, err
	}
	if err := s.insertEscrowSettleV2(ctx, settle); err != nil {
		return out, true, err
	}
	pending, reject, err := s.escrowSettleV2PoolState(ctx, settle.EventID)
	if err != nil {
		return out, true, err
	}
	if reject != "" {
		out.Reject = reject
		return out, true, nil
	}
	if pending {
		out.Pending = true
		return out, true, nil
	}
	out.Pending = true
	return out, true, nil
}

func (s *Service) queueEscrowCloseV2Now(ctx context.Context, campaignID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	body, ok, err := s.fuzzEscrowCloseV2BodyTx(ctx, tx, campaignID)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("chain: v2 close requires an accepted open receipt")
	}
	if err := insertEscrowCloseV2Tx(ctx, tx, body); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) fuzzEscrowSettleV2Body(ctx context.Context, body FuzzSettleBody) (escrowsettlev2.Body, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return escrowsettlev2.Body{}, err
	}
	defer func() { _ = tx.Rollback() }()
	row, code, err := s.loadEscrowV2Ledger(ctx, tx, body.CampaignID)
	if err != nil {
		return escrowsettlev2.Body{}, err
	}
	if code != "" {
		return escrowsettlev2.Body{}, fmt.Errorf("chain: v2 settle ledger %s", code)
	}
	out := escrowsettlev2.Body{
		EventID:      body.EventID,
		SettleKind:   body.SettleKind,
		CampaignID:   body.CampaignID,
		MinerAddress: body.MinerAddress,
		Severity:     body.Severity,
	}
	if body.SettleKind == "run_floor" {
		out.FloorBPS = HuntEngineFloorPayBPS()
		if body.FloorBPS != nil {
			out.FloorBPS = *body.FloorBPS
		}
	}
	pay, fee, _, quote := quoteEscrowSettleV2(row, out)
	if quote != "" {
		return escrowsettlev2.Body{}, fmt.Errorf("chain: v2 settle quote %s", quote)
	}
	out.PayUnits, out.FeeUnits = pay, fee
	out.OperationID = escrowSettleV2OperationID(out.EventID, pay, fee)
	if err := out.ValidateTerms(); err != nil {
		return escrowsettlev2.Body{}, err
	}
	return out, nil
}

func (s *Service) insertEscrowSettleV2(ctx context.Context, body escrowsettlev2.Body) error {
	pending, reject, err := s.escrowSettleV2PoolState(ctx, body.EventID)
	if err != nil || pending {
		return err
	}
	if reject != "" && reject != "amount_mismatch" {
		return nil
	}
	if reject == "amount_mismatch" {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM economy_pool WHERE kind=? AND status='rejected' AND reject_code='amount_mismatch' AND json_extract(body_json,'$.event_id')=?`, escrowSettleV2Kind, body.EventID); err != nil {
			return err
		}
	}
	raw, err := body.CanonicalJSON()
	if err != nil {
		return err
	}
	bt := BlockTx{Kind: escrowSettleV2Kind, Body: raw}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO economy_pool (tx_hash, kind, body_json, from_address, received_at, status, reject_code)
		 VALUES (?,?,?,?,?, 'pending', '') ON CONFLICT(tx_hash) DO NOTHING`,
		bt.HashHex(), escrowSettleV2Kind, string(raw), body.MinerAddress, time.Now().Unix())
	return err
}

func (s *Service) retirePendingLegacySettle(ctx context.Context, eventID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM economy_pool WHERE kind=? AND status='pending' AND json_extract(body_json,'$.event_id')=?`, BlockTxFuzzSettle, eventID)
	return err
}

func (s *Service) escrowSettleV2PoolState(ctx context.Context, eventID string) (pending bool, reject string, err error) {
	var status, code string
	err = s.db.QueryRowContext(ctx, `SELECT status, reject_code FROM economy_pool WHERE kind=? AND json_extract(body_json,'$.event_id')=? ORDER BY received_at DESC LIMIT 1`, escrowSettleV2Kind, eventID).Scan(&status, &code)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	if status == "rejected" {
		return false, code, nil
	}
	return true, "", nil
}

// refreshEscrowCloseV2ProducerTier rewrites queued v2 amounts from the current
// ledger and holds a v2 close while any settle for that campaign is still
// pending. Below the close activation height the tier is unchanged.
func (s *Service) refreshEscrowCloseV2ProducerTier(ctx context.Context, econ []BlockTx) ([]BlockTx, error) {
	if !s.escrowCloseV2ProducerActive(ctx) || len(econ) == 0 {
		return econ, nil
	}
	pendingSettle := map[string]bool{}
	for _, bt := range econ {
		campaign := escrowProducerCampaign(bt)
		if campaign == "" {
			continue
		}
		if bt.Kind == BlockTxFuzzSettle || bt.Kind == escrowSettleV2Kind {
			pendingSettle[campaign] = true
		}
	}
	out := make([]BlockTx, 0, len(econ))
	sim := map[string]escrowV2LedgerRow{}
	for _, bt := range econ {
		switch bt.Kind {
		case escrowSettleV2Kind:
			fresh, err := s.refreshEscrowSettleV2Body(ctx, bt, sim)
			if err != nil {
				return nil, err
			}
			out = append(out, fresh)
		case escrowCloseV2Kind:
			body, err := escrowclosev2.DecodeCanonical(bt.Body)
			if err != nil {
				out = append(out, bt)
				continue
			}
			if pendingSettle[body.CampaignID] {
				continue
			}
			fresh, err := s.refreshEscrowCloseV2Body(ctx, body)
			if err != nil {
				return nil, err
			}
			out = append(out, fresh)
		default:
			out = append(out, bt)
		}
	}
	return out, nil
}

func escrowProducerCampaign(bt BlockTx) string {
	var body struct {
		CampaignID string `json:"campaign_id"`
	}
	if json.Unmarshal(bt.Body, &body) != nil {
		return ""
	}
	return strings.TrimSpace(body.CampaignID)
}

func (s *Service) refreshEscrowCloseV2Body(ctx context.Context, body escrowclosev2.Body) (BlockTx, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return BlockTx{}, err
	}
	defer func() { _ = tx.Rollback() }()
	fresh, ok, err := s.fuzzEscrowCloseV2BodyTx(ctx, tx, body.CampaignID)
	if err != nil {
		return BlockTx{}, err
	}
	if !ok {
		raw, _ := body.CanonicalJSON()
		return BlockTx{Kind: escrowCloseV2Kind, Body: raw}, tx.Commit()
	}
	raw, err := fresh.CanonicalJSON()
	if err != nil {
		return BlockTx{}, err
	}
	next := BlockTx{Kind: escrowCloseV2Kind, Body: raw}
	prev := BlockTx{Kind: escrowCloseV2Kind, Body: mustCanonicalClose(body)}
	if next.HashHex() != prev.HashHex() {
		if err := replaceEconomyPoolTx(ctx, tx, prev, next, fresh.DebitAddress); err != nil {
			return BlockTx{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return BlockTx{}, err
	}
	return next, nil
}

func (s *Service) refreshEscrowSettleV2Body(ctx context.Context, bt BlockTx, sim map[string]escrowV2LedgerRow) (BlockTx, error) {
	body, err := escrowsettlev2.DecodeCanonical(bt.Body)
	if err != nil {
		return bt, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return BlockTx{}, err
	}
	defer func() { _ = tx.Rollback() }()
	row, ok := sim[body.CampaignID]
	if !ok {
		loaded, code, err := s.loadEscrowV2Ledger(ctx, tx, body.CampaignID)
		if err != nil {
			return BlockTx{}, err
		}
		if code != "" {
			return bt, tx.Commit()
		}
		row = loaded
	}
	pay, fee, paidSlice, quote := quoteEscrowSettleV2(row, body)
	if quote != "" {
		sim[body.CampaignID] = row
		return bt, tx.Commit()
	}
	applyEscrowSettleV2Quote(&row, body, pay, paidSlice)
	sim[body.CampaignID] = row
	if pay == body.PayUnits && fee == body.FeeUnits {
		return bt, tx.Commit()
	}
	body.PayUnits, body.FeeUnits = pay, fee
	body.OperationID = escrowSettleV2OperationID(body.EventID, pay, fee)
	raw, err := body.CanonicalJSON()
	if err != nil {
		return BlockTx{}, err
	}
	next := BlockTx{Kind: escrowSettleV2Kind, Body: raw}
	if err := replaceEconomyPoolTx(ctx, tx, bt, next, body.MinerAddress); err != nil {
		return BlockTx{}, err
	}
	if err := tx.Commit(); err != nil {
		return BlockTx{}, err
	}
	return next, nil
}

func applyEscrowSettleV2Quote(row *escrowV2LedgerRow, body escrowsettlev2.Body, pay, paidSlice uint64) {
	switch body.SettleKind {
	case "run", "run_floor":
		row.runsPaidUnits += pay
	case "finding", "bounty":
		row.bountyPaidUnits = paidSlice
		row.findingWinner = body.MinerAddress
		row.status = "bounty_paid"
	case "crash_bonus", "unique_crash":
		row.crashBonusPaidUnits = pay
	}
}

func mustCanonicalClose(body escrowclosev2.Body) []byte {
	raw, err := body.CanonicalJSON()
	if err != nil {
		return nil
	}
	return raw
}

func replaceEconomyPoolTx(ctx context.Context, tx *sql.Tx, prev, next BlockTx, from string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM economy_pool WHERE tx_hash=? AND status='pending'`, prev.HashHex()); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx,
		`INSERT INTO economy_pool (tx_hash, kind, body_json, from_address, received_at, status, reject_code)
		 VALUES (?,?,?,?,?, 'pending', '') ON CONFLICT(tx_hash) DO NOTHING`,
		next.HashHex(), next.Kind, string(next.Body), strings.TrimSpace(from), time.Now().Unix())
	return err
}
