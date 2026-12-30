package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"hackme/internal/chain"
	"hackme/internal/logsafe"
	"hackme/internal/poolsync"
)

// errSettleOutboxUndrainableHead means the coordinator outbox head is all
// non-local or permanently stuck (closed escrow + unpaid run/finding). Other
// campaigns may still finalize; ops must recover the stuck campaign separately.
var errSettleOutboxUndrainableHead = errors.New("fuzz settle pull: undrainable outbox head")

func (a *app) pullFuzzSettleOutbox(ctx context.Context) error {
	if a.chain == nil || !poolSyncCoordinatorConfigured() {
		return nil
	}
	// Scoped publish token cannot list/ACK the global outbox — drain per local escrow.
	if poolsync.OrdersPublishToken() != "" {
		return a.pullLocalFuzzSettleEscrows(ctx)
	}
	// Admin global pull: Soft-OK returns nil on a foreign-only fair window, which used
	// to skip this node's campaigns forever when ≥32 older foreign camps filled the
	// window (audit H5). Always follow with scoped drains of local open escrows.
	// Honor caller ctx so close-drain (3m) is not outlived by Background×10m×N.
	globalErr := a.pullFuzzSettleOutboxWindow(ctx, "", false)
	if err := ctx.Err(); err != nil {
		if globalErr != nil {
			return globalErr
		}
		return err
	}
	localErr := a.pullLocalFuzzSettleEscrows(ctx)
	if globalErr != nil {
		return globalErr
	}
	return localErr
}

func (a *app) pullLocalFuzzSettleEscrows(ctx context.Context) error {
	ids, err := a.localOpenFuzzEscrowCampaignIDs(ctx)
	if err != nil {
		return err
	}
	publishScoped := poolsync.OrdersPublishToken() != ""
	var firstErr error
	var authErr error
	attempted := 0
	authFails := 0
	for _, cid := range ids {
		if err := ctx.Err(); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			break
		}
		// A campaign that never reached the pool (local order, or local fallback after a
		// refused publish) has nothing on the coordinator to drain.
		if a.db != nil {
			var cfgRaw string
			if err := a.db.QueryRowContext(ctx, `SELECT COALESCE(config_json,'{}') FROM fuzz_campaigns WHERE id=?`, cid).Scan(&cfgRaw); err == nil &&
				!poolDistributedCampaign(parseMapJSON(cfgRaw)) {
				continue
			}
		}

		// Shared publish token + hardened hub: settle GET/ACK need owner_ref +
		// per-campaign owner secret. Legacy open escrows without either only
		// produce 403 storms and exponential settle backoff that starves
		// campaigns that *can* drain — skip them (ops refund via admin token).
		// Skipping does not ACK and does not weaken SETTLE-01 / owner-secret gates.
		if publishScoped {
			owner := ""
			if a.db != nil {
				// Do not use the shared tick ctx here: a prior campaign ACK timeout
				// cancels it and made Scan fail → empty owner → false "legacy" skip
				// for siblings that already have secrets on disk.
				qctx, qcancel := context.WithTimeout(context.Background(), 5*time.Second)
				qerr := a.db.QueryRowContext(qctx,
					`SELECT COALESCE(owner_ref,'') FROM fuzz_campaigns WHERE id=?`, cid).Scan(&owner)
				qcancel()
				if qerr != nil {
					log.Printf("fuzz settle pull: owner_ref lookup %s: %v", cid, qerr)
					continue
				}
			}
			secret := poolsync.LoadOrdersOwnerSecret(cid)
			if strings.TrimSpace(owner) == "" || strings.TrimSpace(secret) == "" {
				log.Printf("fuzz settle pull: skip %s (publish token needs owner_ref+secret; legacy undrainable here)", cid)
				continue
			}
		}
		attempted++
		// Per-campaign budget under the caller ctx so close/tick deadlines still bind.
		campCtx, campCancel := context.WithTimeout(ctx, 90*time.Second)
		err := a.pullFuzzSettleOutboxWindow(campCtx, cid, true)
		campCancel()
		if err != nil {
			if poolsync.SettleOutboxErrAuth(err) {
				log.Printf("fuzz settle pull: auth error on %s (siblings keep draining): %v", cid, err)
				authFails++
				if authErr == nil {
					authErr = err
				}
				continue
			}
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return settleLocalPullResult(attempted, authFails, firstErr, authErr)
}

// settleLocalPullResult surfaces an error to the settle ticker.
// Auth backoff (1m→15m) runs only when every credentialed attempt failed auth.
// One 403 must not freeze siblings that already ACK'd — that sticks refunds
// behind the cooldown the legacy-skip path was meant to avoid.
func settleLocalPullResult(attempted, authFails int, firstErr, authErr error) error {
	if firstErr != nil {
		return firstErr
	}
	if authErr != nil && attempted > 0 && authFails == attempted {
		return authErr
	}
	return nil
}

// pullFuzzSettleOutboxWindow drains coordinator outbox (global admin or one campaign).
// When scoped is true, campaignID is required and ACKs include campaign_id.
// Multi-pass catch-up until the outbox window is empty (or hard-stuck).
// Early "acked < 64 → break" used to return nil while unpaid rows remained,
// then cancel/finalize refunded the payer (report #23 residual).
func (a *app) pullFuzzSettleOutboxWindow(ctx context.Context, campaignID string, scoped bool) error {
	const maxPasses = 32
	totalAcked := 0
	for pass := 0; pass < maxPasses; pass++ {
		var (
			items []poolsync.SettleOutboxItem
			err   error
		)
		if scoped {
			items, err = poolsync.FetchSettleOutboxForCampaign(ctx, campaignID, 256)
		} else {
			items, err = poolsync.FetchSettleOutbox(ctx, 256)
		}
		if err != nil {
			log.Printf("fuzz settle pull: fetch outbox: %v", err)
			return err
		}
		if len(items) == 0 {
			if totalAcked > 0 {
				log.Printf("fuzz settle pull: applied %d outbox row(s)", totalAcked)
			}
			return nil
		}
		receipts := make([]poolsync.SettleApplyReceipt, 0, len(items))
		localHits := 0
		undrainable := 0
		// Prefer run/crash_bonus/finding before finalize so refund cannot race ahead of payouts.
		ordered := make([]poolsync.SettleOutboxItem, 0, len(items))
		var finals []poolsync.SettleOutboxItem
		for _, it := range items {
			k := strings.TrimSpace(strings.ToLower(it.Kind))
			if k == "finalize" || k == "close" {
				finals = append(finals, it)
			} else {
				ordered = append(ordered, it)
			}
		}
		ordered = append(ordered, finals...)
		payFailed := map[string]bool{}
		waiting := 0
		for _, it := range ordered {
			st, local := a.localFuzzEscrowStatus(ctx, it.CampaignID)
			if !local {
				undrainable++
				continue
			}
			localHits++
			kind := strings.TrimSpace(strings.ToLower(it.Kind))
			// Do not finalize/close a campaign in the same pass after a non-drainable
			// pay failure — that refunds while unpaid rows stay pending forever.
			if fuzzSettleSkipFinalizeAfterPayFail(kind, it.CampaignID, payFailed) {
				log.Printf("fuzz settle pull: skip %s for %s after pay failure in batch", kind, it.CampaignID)
				continue
			}
			apply, drain := fuzzSettleOutboxAction(st, it.Kind)
			if drain {
				if rc, ok := a.settleApplyReceipt(ctx, it, poolsync.SettleOutcomeDrainClose, nil); ok {
					receipts = append(receipts, rc)
				}
				continue
			}
			if !apply {
				// Closed escrow + unpaid run/finding — must not ACK (miner pay).
				undrainable++
				continue
			}
			if a.chain != nil && a.chain.EconomyInBlockActive(ctx) {
				acked, wait, err := a.queueFuzzSettleForBlock(ctx, it)
				if err != nil {
					log.Printf("fuzz settle pull: campaign %s kind %s: %v", it.CampaignID, it.Kind, err)
					if kind != "finalize" && kind != "close" {
						payFailed[it.CampaignID] = true
					}
					continue
				}
				if wait {
					waiting++
					continue
				}
				if acked != "" {
					if rc, ok := a.settleApplyReceipt(ctx, it, acked, nil); ok {
						receipts = append(receipts, rc)
					}
				} else {
					undrainable++
				}
				continue
			}
			if err := a.applyLocalFuzzSettleOnce(ctx, it); err != nil {
				if fuzzSettleOutboxDrainOnErr(err) {
					outcome := poolsync.SettleOutcomeDepleted
					if errors.Is(err, chain.ErrFuzzEscrowAlreadyPaid) {
						outcome = poolsync.SettleOutcomeAlreadyPaid
					}
					if rc, ok := a.settleApplyReceipt(ctx, it, outcome, nil); ok {
						receipts = append(receipts, rc)
					}
					continue
				}
				log.Printf("fuzz settle pull: campaign %s kind %s: %v", it.CampaignID, it.Kind, err)
				if kind != "finalize" && kind != "close" {
					payFailed[it.CampaignID] = true
				}
				continue
			}
			row, _ := a.chain.GetFuzzEscrow(ctx, it.CampaignID)
			if rc, ok := a.settleApplyReceipt(ctx, it, poolsync.SettleOutcomeApplied, row); ok {
				receipts = append(receipts, rc)
			}
		}
		if len(payFailed) > 0 && len(receipts) == 0 {
			return fmt.Errorf("fuzz settle pull: pay failures blocked drain (%d campaign(s))", len(payFailed))
		}
		if len(receipts) == 0 && waiting > 0 && len(payFailed) == 0 {
			// Queued into the next block. ACK only after that block applies the credit.
			return nil
		}
		if len(receipts) == 0 {
			if undrainable == len(items) {
				log.Printf("fuzz settle pull: %d undrainable outbox head row(s) (local_hits=%d) — not blocking other campaigns",
					len(items), localHits)
				// Foreign-only window (no local escrow on this node): soft-OK so
				// reopen/finalize ops are not wedged by another customer's findings.
				if localHits == 0 {
					return nil
				}
				return fmt.Errorf("%w (%d pending, local_hits=%d)", errSettleOutboxUndrainableHead, len(items), localHits)
			}
			if localHits == 0 {
				log.Printf("fuzz settle pull: %d outbox row(s) not local to this node (head blocked)", len(items))
			}
			return fmt.Errorf("fuzz settle pull: outbox not drained (%d pending, local_hits=%d)", len(items), localHits)
		}
		var ackErr error
		// Receipt MAC only with publish token. Admin per-campaign drains (scoped=true
		// but no publish token) must hub_applied — unsigned receipts → 400/403 after pay.
		if poolsync.OrdersPublishToken() != "" {
			ackCamp := campaignID
			if ackCamp == "" && len(receipts) > 0 {
				ackCamp = receipts[0].CampaignID
			}
			ackErr = poolsync.AckSettleOutboxWithReceipts(ctx, ackCamp, receipts)
		} else {
			ids := make([]int64, 0, len(receipts))
			for _, rc := range receipts {
				if rc.OutboxID > 0 {
					ids = append(ids, rc.OutboxID)
				}
			}
			ackErr = poolsync.AckSettleOutbox(ctx, ids)
		}
		if ackErr != nil {
			log.Printf("fuzz settle pull: ack: %v", ackErr)
			return ackErr
		}
		totalAcked += len(receipts)
	}
	return fmt.Errorf("fuzz settle pull: outbox still pending after %d passes (acked=%d)", maxPasses, totalAcked)
}

// retryStrandedPoolEscrows closes unpaid remainder on campaigns that are already
// completed or cancelled while escrow is still open or bounty_paid. Progress
// sync and customer finalize/cancel are the primary close paths; this tick
// covers the leftover when those paths returned without a settle. Running and
// paused campaigns stay locked. A missing campaign row stays locked for review.
// Drain refusal leaves the row open.
func (a *app) retryStrandedPoolEscrows(ctx context.Context) {
	if a == nil || a.db == nil || a.chain == nil {
		return
	}
	rows, err := a.db.QueryContext(ctx, `
SELECT e.campaign_id, LOWER(TRIM(COALESCE(c.status,'')))
FROM fuzz_campaign_escrow e
LEFT JOIN fuzz_campaigns c ON c.id = e.campaign_id
WHERE e.status IN ('open','bounty_paid')
  AND (
    LOWER(TRIM(COALESCE(c.status,''))) IN ('completed','cancelled','failed')
    OR c.id IS NULL
  )
ORDER BY e.campaign_id ASC
LIMIT 50`)
	if err != nil {
		log.Printf("fuzz escrow: stranded close scan: %v", err)
		return
	}
	defer rows.Close()
	type stranded struct {
		id, status string
	}
	var list []stranded
	for rows.Next() {
		var row stranded
		if err := rows.Scan(&row.id, &row.status); err != nil {
			log.Printf("fuzz escrow: stranded close scan row: %v", err)
			return
		}
		row.id = strings.TrimSpace(row.id)
		if row.id == "" {
			continue
		}
		list = append(list, row)
	}
	if err := rows.Err(); err != nil {
		log.Printf("fuzz escrow: stranded close scan: %v", err)
		return
	}
	for _, row := range list {
		if err := ctx.Err(); err != nil {
			return
		}
		if row.status == "" {
			// Drain plan marks a missing campaign as hold_for_review. Do not invent
			// a close or refund from this ticker; keep the remainder locked and visible.
			log.Printf("fuzz escrow: stranded %s has no campaign row; remainder stays locked for review", logsafe.ID(row.id))
			continue
		}
		closeStatus := row.status
		if closeStatus == "failed" {
			closeStatus = "cancelled"
		}
		a.tryCloseFuzzEscrowForStatus(ctx, row.id, closeStatus)
	}
}

var pendingNoEscrowHoldLog sync.Map

// notePendingSettlesWithoutHubEscrow lists coordinator pending settles that
// have no hub escrow. Publish-scoped pull never sees those rows, so they
// would otherwise stick without a hub log. The hub cannot pay them: this
// path logs hold_for_review and leaves the outbox pending. It does not ACK,
// pay, or invent a close.
func (a *app) notePendingSettlesWithoutHubEscrow(ctx context.Context) {
	if a == nil || a.chain == nil {
		return
	}
	if poolsync.CoordinatorAdminToken() == "" {
		return
	}
	items, err := poolsync.FetchSettleOutboxAdmin(ctx, 500)
	if err != nil {
		log.Printf("fuzz settle pull: pending no-escrow scan: %v", err)
		return
	}
	seen := map[string]int{}
	for _, it := range items {
		cid := strings.TrimSpace(it.CampaignID)
		if cid == "" {
			continue
		}
		if _, local := a.localFuzzEscrowStatus(ctx, cid); local {
			continue
		}
		seen[cid]++
	}
	now := time.Now()
	for cid, n := range seen {
		if prev, ok := pendingNoEscrowHoldLog.Load(cid); ok {
			if last, ok := prev.(time.Time); ok && now.Sub(last) < 15*time.Minute {
				continue
			}
		}
		pendingNoEscrowHoldLog.Store(cid, now)
		log.Printf("fuzz settle pull: hold_for_review %s has %d pending settle row(s) and no hub escrow; hub cannot pay", logsafe.ID(cid), n)
	}
}

func (a *app) localOpenFuzzEscrowCampaignIDs(ctx context.Context) ([]string, error) {
	if a.db == nil {
		return nil, nil
	}
	rows, err := a.db.QueryContext(ctx,
		`SELECT campaign_id FROM fuzz_campaign_escrow
		 WHERE status IN ('open','bounty_paid')
		 ORDER BY campaign_id ASC LIMIT 500`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return out, err
		}
		id = strings.TrimSpace(id)
		if id != "" {
			out = append(out, id)
		}
	}
	return out, rows.Err()
}

func (a *app) localFuzzEscrowStatus(ctx context.Context, campaignID string) (status string, ok bool) {
	campaignID = strings.TrimSpace(campaignID)
	if campaignID == "" {
		return "", false
	}
	row, err := a.chain.GetFuzzEscrow(ctx, campaignID)
	if err != nil || row == nil {
		return "", false
	}
	return strings.TrimSpace(strings.ToLower(row.Status)), true
}

// fuzzSettleOutboxAction decides whether to apply a coordinator outbox row locally
// or ack it as stale (origin node escrow already moved past this settlement).
func fuzzSettleOutboxAction(escrowStatus, kind string) (apply bool, drain bool) {
	kind = strings.TrimSpace(strings.ToLower(kind))
	switch escrowStatus {
	case "closed":
		switch kind {
		case "finalize", "close":
			// Already closed — safe to ACK.
			return false, true
		default:
			// Do NOT ACK unpaid run/run_floor/finding/crash_bonus after a premature finalize:
			// that permanently burns miner payouts. Leave pending for ops replay.
			return false, false
		}
	case "open":
		return true, false
	case "bounty_paid":
		switch kind {
		case "run", "run_floor", "crash_bonus", "unique_crash":
			return true, false
		case "finding", "bounty":
			return false, true
		case "finalize", "close":
			return true, false
		}
		return false, true
	default:
		return false, false
	}
}

func fuzzSettleOutboxDrainOnErr(err error) bool {
	// Do NOT drain ErrFuzzEscrowClosed: that permanently ACKs unpaid run/crash rows
	// (C-01). Depleted / already-paid are terminal no-ops safe to ACK.
	return errors.Is(err, chain.ErrFuzzEscrowDepleted) ||
		errors.Is(err, chain.ErrFuzzEscrowAlreadyPaid)
}

// fuzzSettleSkipFinalizeAfterPayFail blocks same-batch refund after a stuck payout.
func fuzzSettleSkipFinalizeAfterPayFail(kind, campaignID string, payFailed map[string]bool) bool {
	kind = strings.TrimSpace(strings.ToLower(kind))
	if kind != "finalize" && kind != "close" {
		return false
	}
	return payFailed[strings.TrimSpace(campaignID)]
}

// queueFuzzSettleForBlock parks the outbox row in the economy pool.
// The returned outcome is empty while the credit is still waiting for a block;
// the coordinator is ACKed only for a pay that a block already booked, or for a
// terminal drain (depleted / already paid).
func (a *app) queueFuzzSettleForBlock(ctx context.Context, it poolsync.SettleOutboxItem) (outcome string, waiting bool, err error) {
	if a == nil || a.chain == nil {
		return "", false, fmt.Errorf("fuzz settle: no chain")
	}
	if it.ID <= 0 {
		return "", false, fmt.Errorf("fuzz settle: missing outbox event id")
	}
	disp, err := a.chain.QueueFuzzSettleForBlock(ctx, chain.FuzzSettleEventID(it.CampaignID, it.ID), it.Kind, it.CampaignID, it.MinerAddress, it.Severity)
	if err != nil {
		return "", false, err
	}
	switch {
	case disp.Applied:
		return poolsync.SettleOutcomeApplied, false, nil
	case disp.Pending:
		return "", true, nil
	case disp.Reject == "depleted":
		return poolsync.SettleOutcomeDepleted, false, nil
	case disp.Reject == "already_paid" || disp.Reject == "idempotent_replay":
		return poolsync.SettleOutcomeAlreadyPaid, false, nil
	default:
		// escrow_closed / unknown: leave the outbox pending. Do not ACK a miner out of a pay.
		return "", false, nil
	}
}

// applyLocalFuzzSettleOnce credits at most once per stable outbox event ID.
// Pay + applied-event share one chain transaction (no crash underpay / no double-pay).
func (a *app) applyLocalFuzzSettleOnce(ctx context.Context, it poolsync.SettleOutboxItem) error {
	if a == nil || a.chain == nil {
		return fmt.Errorf("fuzz settle: no chain")
	}
	if it.ID <= 0 {
		return fmt.Errorf("fuzz settle: missing outbox event id")
	}
	eventID := chain.FuzzSettleEventID(it.CampaignID, it.ID)
	_, _, err := a.chain.ApplyFuzzSettleOnce(ctx, eventID, it.Kind, it.CampaignID, it.MinerAddress, it.Severity)
	return err
}

// settleApplyReceipt builds an origin-verified ACK receipt after ApplyFuzzSettleOnce
// (or a terminal drain outcome). Requires the per-publish owner secret for MAC.
// units_hash is hub outbox-bound (PUB-07) — never a tenant-inventable escrow snapshot.
func (a *app) settleApplyReceipt(ctx context.Context, it poolsync.SettleOutboxItem, outcome string, row *chain.FuzzEscrowRow) (poolsync.SettleApplyReceipt, bool) {
	_ = row // escrow snapshot is local-only; ACK binds to outbox, not inventable units
	eventID := chain.FuzzSettleEventID(it.CampaignID, it.ID)
	rc := poolsync.SettleApplyReceipt{
		OutboxID:   it.ID,
		EventID:    eventID,
		CampaignID: it.CampaignID,
		Kind:       it.Kind,
		Outcome:    outcome,
		UnitsHash: poolsync.UnitsHashFromOutbox(
			eventID, it.CampaignID, it.Kind, it.MinerAddress, it.Severity, it.WorkItemID, outcome),
	}
	owner := ""
	secret := poolsync.LoadOrdersOwnerSecret(it.CampaignID)
	pubTok := poolsync.OrdersPublishToken()
	if a != nil && a.db != nil {
		// Independent of settle tick/campaign ctx: a cancelled parent left Scan
		// failing → empty owner → bad MAC / receipt ok=false after local pay.
		qctx, qcancel := context.WithTimeout(context.Background(), 5*time.Second)
		qerr := a.db.QueryRowContext(qctx,
			`SELECT COALESCE(owner_ref,'') FROM fuzz_campaigns WHERE id=?`, it.CampaignID).Scan(&owner)
		qcancel()
		// SYNC-01: never fall back to plaintext orders_owner_secret in config_json.
		if pubTok != "" && (qerr != nil || strings.TrimSpace(owner) == "") {
			return rc, false
		}
	}
	if secret == "" {
		// Admin settle-pull: hub_applied path does not need receipts; publish path does.
		if pubTok != "" {
			return rc, false
		}
		return rc, true // caller uses hub_applied admin ACK without MAC
	}
	if pubTok != "" && strings.TrimSpace(owner) == "" {
		return rc, false
	}
	poolsync.SignSettleReceipt(pubTok, owner, secret, &rc)
	return rc, true
}

func (a *app) startFuzzSettlePullTicker() {
	if !poolSyncCoordinatorConfigured() {
		return
	}
	if !poolsync.FuzzSettlePullEnabled() {
		return
	}
	poolsync.SetSettleOwnerRefLookup(func(campaignID string) string {
		if a == nil || a.db == nil || strings.TrimSpace(campaignID) == "" {
			return ""
		}
		var owner string
		qctx, qcancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = a.db.QueryRowContext(qctx,
			`SELECT COALESCE(owner_ref,'') FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&owner)
		qcancel()
		return strings.TrimSpace(owner)
	})
	poolsync.SetSettleOwnerSecretLookup(func(campaignID string) string {
		if strings.TrimSpace(campaignID) == "" {
			return ""
		}
		// SYNC-01: disk/env secret only — no config_json plaintext fallback.
		return poolsync.LoadOrdersOwnerSecret(campaignID)
	})
	go func() {
		interval := 15 * time.Second
		authBackoff := time.Duration(0)
		timer := time.NewTimer(interval)
		defer timer.Stop()
		for {
			<-timer.C
			// Long tick: many open escrows × per-campaign ACK budget. A short
			// shared deadline previously false-skipped later campaigns as legacy.
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
			err := a.pullFuzzSettleOutbox(ctx)
			// Completed/cancelled campaigns whose escrow stayed locked used to
			// wait for a later customer finalize/cancel. Retry the unpaid-
			// remainder close after the settle pull; running work stays open.
			a.retryStrandedPoolEscrows(ctx)
			a.notePendingSettlesWithoutHubEscrow(ctx)
			cancel()
			next := interval
			if poolsync.SettleOutboxErrAuth(err) {
				// 401/403 are permanent for a given token/URL — exponential cooldown
				// so desktop Orders nodes do not look like abuse to rate limiters.
				if authBackoff == 0 {
					authBackoff = time.Minute
				} else if authBackoff < 15*time.Minute {
					authBackoff *= 2
				}
				if authBackoff > 15*time.Minute {
					authBackoff = 15 * time.Minute
				}
				next = authBackoff
				log.Printf("fuzz settle pull: auth error — backing off %s (%v)", next, err)
			} else {
				authBackoff = 0
			}
			timer.Reset(next)
		}
	}()
}
