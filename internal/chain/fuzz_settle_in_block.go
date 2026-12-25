package chain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Fuzz settlement above the economy activation height is a committed block transaction.
// The hub enqueues the outbox event and does not ACK the coordinator until a block has
// applied it. Both nodes then run the same escrow pay inside the block transaction.
// Below the height, ApplyFuzzSettleOnce still pays immediately.

// FuzzSettleBody is the committed payload. PayUnits (and FloorBPS, when the amount
// depends on HACKME_HUNT_ENGINE_FLOOR_PAY_BPS) are fixed at queue time so two nodes
// with different floor env pay the same units. Old bodies leave the pointers nil and
// the applier still derives the amount from the local escrow row.
type FuzzSettleBody struct {
	EventID      string  `json:"event_id"`
	SettleKind   string  `json:"settle_kind"`
	CampaignID   string  `json:"campaign_id"`
	MinerAddress string  `json:"miner_address"`
	Severity     string  `json:"severity"`
	PayUnits     *uint64 `json:"pay_units,omitempty"`
	FloorBPS     *int    `json:"floor_bps,omitempty"`
}

// FuzzSettleQueue is the hub-local disposition of one outbox event.
type FuzzSettleQueue struct {
	Pending bool
	Applied bool
	Reject  string
}

// QueueFuzzSettleForBlock parks an outbox event until a block commits it.
// Applied means a block (or the pre-activation path) already paid it.
// Pending means it is waiting for inclusion and must not be ACKed yet.
// Reject is a terminal pool code from an earlier block (depleted, already_paid, …).
func (s *Service) QueueFuzzSettleForBlock(ctx context.Context, eventID, kind, campaignID, minerAddress, severity string) (FuzzSettleQueue, error) {
	var out FuzzSettleQueue
	if s == nil || s.db == nil {
		return out, errors.New("chain: no database")
	}
	body, err := fuzzSettleBody(eventID, kind, campaignID, minerAddress, severity)
	if err != nil {
		return out, err
	}
	s.stampFuzzSettleAmounts(ctx, &body)
	applied, err := s.HasFuzzSettleApplied(ctx, body.EventID)
	if err != nil {
		return out, err
	}
	if applied {
		out.Applied = true
		return out, nil
	}
	if s.escrowCloseV2ProducerActive(ctx) {
		queued, handled, err := s.queueEscrowTerminalV2(ctx, body)
		if err != nil {
			return out, err
		}
		if handled {
			return queued, nil
		}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return out, err
	}
	bt := BlockTx{Kind: BlockTxFuzzSettle, Body: raw}
	hash := bt.HashHex()
	var status, reject string
	err = s.db.QueryRowContext(ctx, `SELECT status, reject_code FROM economy_pool WHERE tx_hash=?`, hash).Scan(&status, &reject)
	if err == nil {
		switch status {
		case "pending":
			out.Pending = true
			return out, nil
		case "rejected":
			// escrow_closed is not terminal: a reopen can make the same event payable.
			// Other rejects stay terminal so a depleted or already-paid event is not
			// submitted again under the same hash.
			if reject != "escrow_closed" {
				out.Reject = reject
				return out, nil
			}
		default:
			out.Pending = true
			return out, nil
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO economy_pool (tx_hash, kind, body_json, from_address, received_at, status, reject_code)
		 VALUES (?,?,?,?,?, 'pending', '')
		 ON CONFLICT(tx_hash) DO UPDATE SET status='pending', reject_code='', received_at=excluded.received_at
		   WHERE economy_pool.status='rejected' AND economy_pool.reject_code='escrow_closed'`,
		hash, BlockTxFuzzSettle, string(raw), strings.TrimSpace(minerAddress), time.Now().Unix()); err != nil {
		return out, err
	}
	out.Pending = true
	return out, nil
}

func fuzzSettleBody(eventID, kind, campaignID, minerAddress, severity string) (FuzzSettleBody, error) {
	body := FuzzSettleBody{
		EventID:      strings.TrimSpace(eventID),
		SettleKind:   strings.TrimSpace(strings.ToLower(kind)),
		CampaignID:   strings.TrimSpace(campaignID),
		MinerAddress: strings.TrimSpace(minerAddress),
		Severity:     strings.TrimSpace(strings.ToLower(severity)),
	}
	if body.EventID == "" || body.CampaignID == "" || body.SettleKind == "" {
		return body, errors.New("chain: fuzz settle requires event_id, campaign_id, kind")
	}
	return body, nil
}

// stampFuzzSettleAmounts records the pay the hub would make from its row and env.
// A missing row leaves the pointers nil so apply keeps the legacy derivation.
func (s *Service) stampFuzzSettleAmounts(ctx context.Context, body *FuzzSettleBody) {
	if s == nil || body == nil || s.db == nil {
		return
	}
	row, err := s.readFuzzEscrow(ctx, s.db, body.CampaignID)
	if err != nil || row == nil {
		return
	}
	switch body.SettleKind {
	case "run":
		if pay, ok := fuzzPreviewRunPay(row, 0); ok {
			body.PayUnits = &pay
		}
	case "run_floor":
		bps := HuntEngineFloorPayBPS()
		body.FloorBPS = &bps
		if pay, ok := fuzzPreviewRunPay(row, bps); ok {
			body.PayUnits = &pay
		}
	default:
	}
}

// applyFuzzSettleV1 books one committed settle. A repeat of the same event_id credits nothing.
// A drained or closed escrow is a soft reject so it cannot fail the block.
func (s *Service) applyFuzzSettleV1(ctx context.Context, tx *sql.Tx, blockIndex uint64, body FuzzSettleBody) (bool, string, error) {
	payUnits, floorBPS := body.PayUnits, body.FloorBPS
	normalized, err := fuzzSettleBody(body.EventID, body.SettleKind, body.CampaignID, body.MinerAddress, body.Severity)
	if err != nil {
		return false, "malformed_body", nil
	}
	body = normalized
	body.PayUnits, body.FloorBPS = payUnits, floorBPS
	paid, err := s.settleEventAlreadyPaidTx(ctx, tx, body.EventID)
	if err != nil {
		return false, "", err
	}
	if paid {
		return false, "idempotent_replay", nil
	}
	var payErr error
	switch body.SettleKind {
	case "run":
		if body.PayUnits != nil {
			payErr = s.payFuzzRunFixedTx(ctx, tx, body.CampaignID, body.MinerAddress, *body.PayUnits)
		} else {
			payErr = s.payFuzzRunTx(ctx, tx, body.CampaignID, body.MinerAddress)
		}
	case "run_floor":
		if body.PayUnits != nil {
			payErr = s.payFuzzRunFixedTx(ctx, tx, body.CampaignID, body.MinerAddress, *body.PayUnits)
		} else if body.FloorBPS != nil {
			payErr = s.payFuzzRunAmountTx(ctx, tx, body.CampaignID, body.MinerAddress, *body.FloorBPS)
		} else {
			payErr = s.payFuzzRunFloorTx(ctx, tx, body.CampaignID, body.MinerAddress)
		}
	case "finding", "bounty":
		payErr = s.payFuzzBountyTx(ctx, tx, body.CampaignID, body.MinerAddress, body.Severity)
	case "crash_bonus", "unique_crash":
		payErr = s.payFuzzCrashBonusTx(ctx, tx, body.CampaignID, body.MinerAddress)
	case "finalize", "close":
		payErr = s.finalizeFuzzEscrowTx(ctx, tx, body.CampaignID)
	default:
		return false, "unknown_kind", nil
	}
	if payErr != nil {
		switch {
		case errors.Is(payErr, errFuzzSettlePayUnits):
			return false, "amount_mismatch", nil
		case errors.Is(payErr, errFuzzSettleSeverity):
			return false, "invalid_severity", nil
		case errors.Is(payErr, ErrFuzzEscrowDepleted):
			return false, "depleted", nil
		case errors.Is(payErr, ErrFuzzEscrowAlreadyPaid):
			return false, "already_paid", nil
		case errors.Is(payErr, ErrFuzzEscrowClosed), errors.Is(payErr, ErrFuzzEscrowNotFound):
			return false, "escrow_closed", nil
		default:
			return false, "", payErr
		}
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO fuzz_settle_applied (event_id, campaign_id, kind, applied_at) VALUES (?, ?, ?, ?)`,
		body.EventID, body.CampaignID, body.SettleKind, time.Now().Unix()); err != nil {
		return false, "", err
	}
	_ = blockIndex
	return true, "", nil
}
