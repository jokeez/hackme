package chain

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"hackme/internal/sandbox"
)

// Economy-in-block (issue #2, step 3), increment 2: order creation through the pool + a deterministic
// block applier. This is a NEW, separate code path reached only when EconomyInBlockActiveForIndex is
// true. InsertOrderTask (the current synchronous create) is deliberately NOT touched and NOT shared:
// orders gain new, block-committed semantics here, so the booking SQL is duplicated rather than
// extracted into a helper that would also sit on the old path.
//
// Split:
//   - SubmitOrderCreateV1 (enqueue): validates + prices the order against the submit-time tip (the
//     same pricing primitives as today) and admission-checks it (balance, hourly escrow cap). It
//     writes NO balance/escrow state; it stores one fully-priced order_create_v1 body in the economy
//     pool. Pricing and admission are pre-consensus, exactly like validateTransferTx at submit.
//   - applyOrderCreateV1 (applier): books the carried, already-priced body deterministically by block
//     timestamp and block height — no wall clock, no live tip. Balance is re-checked at apply time
//     (it may have moved since enqueue); an order that no longer fits is rejected and books nothing,
//     mirroring an underfunded transfer.

// OrderCreateBody is the priced, validated order carried in the pool and (later) in the block's
// committed set. Every amount is fixed at enqueue so the applier is a pure booking.
type OrderCreateBody struct {
	ID           string `json:"id"`
	Artifact     string `json:"artifact_hash"`
	Kind         string `json:"kind"`
	ManifestJSON string `json:"manifest_json"`
	TargetSolves int    `json:"target_solves"`
	// payer_ref is intentionally NOT committed (#181): it is a non-consensus payer label used
	// nowhere in execution, and /api/chain serves committed bodies unauthenticated. It is stripped
	// from the committed manifest and kept hub-local (order_payer_ref), served access-controlled.
	RewardHMC       float64     `json:"reward_hmc"`
	PrepaidHMC      float64     `json:"prepaid_hmc"`
	PrepaidUnits    uint64      `json:"prepaid_units"`
	OrderFeeUnits   uint64      `json:"order_fee_units"`
	TotalDebitUnits uint64      `json:"total_debit_units"`
	FeeAsset        string      `json:"fee_asset"`
	FeeV2           *OrderFeeV2 `json:"fee_v2,omitempty"`
	BurnUnitsV1     uint64      `json:"burn_units_v1,omitempty"`
	TTLSeconds      int64       `json:"ttl_sec"`
	// PayerAddress is the accounts address the producer debits. Empty bodies from
	// older code keep the local-wallet path only below the economy height.
	PayerAddress string `json:"payer_address,omitempty"`
}

// stripManifestPayerRef returns the manifest with any "payer_ref" key removed, for committing
// publicly (#181). If the key is absent the original bytes are returned unchanged (no churn to the
// committed manifest or any artifact hash derived from it); otherwise the object is re-marshaled
// without it (object key order is not consensus — the artifact hash is taken over these bytes, and
// solvers read fields by name, not by byte layout).
func stripManifestPayerRef(manifestJSON []byte) ([]byte, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(manifestJSON, &obj); err != nil {
		return nil, err
	}
	// Keep only fields the order schema and wasm loader understand. Unknown
	// padding used to inflate a committed entry toward the 1 MiB cap and starve
	// later settlement rows. Historical bodies already in blocks are not rewritten.
	keep := map[string]struct{}{
		"id": {}, "kind": {}, "artifact_hash": {}, "wasm_artifact_path": {},
		"wasm_check_hex": {}, "reward_hmc": {}, "difficulty_score": {},
		"timeout_ms": {}, "target_solves": {}, "ttl_sec": {}, "fee_asset": {},
	}
	changed := false
	for k := range obj {
		if _, ok := keep[k]; !ok {
			delete(obj, k)
			changed = true
		}
	}
	if !changed {
		return manifestJSON, nil
	}
	return json.Marshal(obj)
}

func pendingOrderCreateDebitTx(ctx context.Context, tx *sql.Tx, walletAddr string) (debitUnits uint64, prepaidHMC float64, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT body_json FROM economy_pool WHERE status='pending' AND kind=? AND from_address=?`, BlockTxOrderCreate, walletAddr)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var bodyJSON string
		if err := rows.Scan(&bodyJSON); err != nil {
			return 0, 0, err
		}
		var body OrderCreateBody
		if json.Unmarshal([]byte(bodyJSON), &body) != nil {
			continue
		}
		debitUnits += body.TotalDebitUnits
		prepaidHMC += body.PrepaidHMC
	}
	return debitUnits, prepaidHMC, rows.Err()
}

// priceOrderCreateV1 runs the read-only validation + pricing of a create manifest and returns the
// fully-priced body. It intentionally duplicates InsertOrderTask's validation/pricing orchestration
// (not its mutation) so the old synchronous path stays exactly as it is.
func (s *Service) priceOrderCreateV1(ctx context.Context, manifestJSON []byte) (OrderCreateBody, error) {
	var m orderManifestJSON
	if err := json.Unmarshal(manifestJSON, &m); err != nil {
		return OrderCreateBody{}, fmt.Errorf("chain: invalid manifest json: %w", err)
	}
	id := strings.TrimSpace(m.ID)
	if id == "" {
		return OrderCreateBody{}, errors.New("chain: manifest id required")
	}
	kind := TaskKind(strings.TrimSpace(m.Kind))
	if kind == "" {
		kind = TaskKindSyntheticPoH
	}
	if kind != TaskKindSyntheticPoH {
		return OrderCreateBody{}, fmt.Errorf("chain: unsupported task kind %q (only %s for now)", kind, TaskKindSyntheticPoH)
	}
	if m.RewardHMC <= 0 {
		return OrderCreateBody{}, errors.New("chain: reward_hmc must be > 0 for paid orders")
	}
	diffScore := m.DifficultyScore
	if diffScore <= 0 {
		diffScore = MinDifficultyScore
	}
	if diffScore < MinDifficultyScore || diffScore > MaxDifficultyScore {
		return OrderCreateBody{}, fmt.Errorf("chain: difficulty_score must be %d..%d", MinDifficultyScore, MaxDifficultyScore)
	}
	minReward := float64(diffScore) * RewardPerDifficultyUnit
	if m.RewardHMC+1e-12 < minReward {
		return OrderCreateBody{}, fmt.Errorf("chain: reward_hmc too low for difficulty_score=%d (min %.6f HMC)", diffScore, minReward)
	}
	if wb, err := s.WasmCheckFromManifestJSON(manifestJSON); err != nil {
		return OrderCreateBody{}, err
	} else if len(wb) > 0 {
		if err := sandbox.ValidateCheckWasm(ctx, wb); err != nil {
			return OrderCreateBody{}, fmt.Errorf("chain: wasm check module: %w", err)
		}
	}
	payerRef := strings.TrimSpace(m.PayerRef)
	if utf8.RuneCountInString(payerRef) > maxPayerRefRunes {
		return OrderCreateBody{}, fmt.Errorf("chain: payer_ref too long (max %d runes)", maxPayerRefRunes)
	}
	// #181: strip payer_ref from the manifest that gets committed (served publicly via /api/chain);
	// it is kept hub-local. The committed manifest and any derived artifact hash use the sanitized
	// bytes so every node reproduces the same committed order from the block alone.
	committedManifest, err := stripManifestPayerRef(manifestJSON)
	if err != nil {
		return OrderCreateBody{}, fmt.Errorf("chain: sanitize manifest: %w", err)
	}
	artifact := strings.TrimSpace(m.ArtifactHash)
	if strings.TrimSpace(m.WasmArtifactPath) != "" {
		if artifact == "" {
			return OrderCreateBody{}, errors.New("chain: artifact_hash required when wasm_artifact_path is set")
		}
	} else if artifact == "" {
		sum := sha256.Sum256(committedManifest)
		artifact = hex.EncodeToString(sum[:])
	}
	target := m.TargetSolves
	if target < 1 {
		target = 1
	}
	if target > maxOrderTargetSolves {
		return OrderCreateBody{}, fmt.Errorf("chain: target_solves too large (max %d)", maxOrderTargetSolves)
	}
	ttlSec, err := resolveOrderTTLSeconds(m.TTLSeconds, target)
	if err != nil {
		return OrderCreateBody{}, err
	}
	prepaid := m.RewardHMC * float64(target)
	if prepaid <= 0 || prepaid != prepaid { // NaN
		return OrderCreateBody{}, errors.New("chain: invalid prepaid total")
	}
	if prepaid+1e-12 < MinOrderPrepaidHMC {
		return OrderCreateBody{}, fmt.Errorf("chain: prepaid total too low (min %.2f HMC for reward_hmc × target_solves)", MinOrderPrepaidHMC)
	}
	rewardUnits := HMCToUnits(m.RewardHMC)
	if rewardUnits == 0 {
		return OrderCreateBody{}, errors.New("chain: invalid reward_hmc in units")
	}
	if uint64(target) > 0 && rewardUnits > (^uint64(0))/uint64(target) {
		return OrderCreateBody{}, errors.New("chain: prepaid units overflow")
	}
	prepaidUnits := rewardUnits * uint64(target)

	// Pricing is taken against the submit-time tip, like transfer fees at submit. The resulting
	// units are frozen into the body and committed by the block; the applier never re-prices.
	tipH := s.FeeEraTipHeight(ctx)
	feeAsset, err := NormalizeFeeAsset(m.FeeAsset)
	if err != nil {
		return OrderCreateBody{}, err
	}
	if err := s.checkFeeAssetAllowed(feeAsset); err != nil {
		return OrderCreateBody{}, err
	}
	var feeV2 *OrderFeeV2
	if EconomicsV2ActiveForIndex(tipH + 1) {
		f, err := OrderFeeV2ForEscrow(tipH, prepaidUnits, feeAsset)
		if err != nil {
			return OrderCreateBody{}, err
		}
		feeV2 = &f
	} else if feeAsset != FeeAssetHMC {
		return OrderCreateBody{}, errors.New("chain: fee_asset SUP requires Economics v2")
	}
	orderFee := UnitsToHMC(prepaidUnits) * OrderPlatformFeeRateAt(tipH)
	if orderFee < 0 || orderFee != orderFee {
		return OrderCreateBody{}, errors.New("chain: invalid order fee total")
	}
	orderFeeUnits := HMCToUnits(orderFee)
	if feeV2 != nil {
		orderFeeUnits = feeV2.HMCUnits()
	}
	totalDebitUnits := prepaidUnits
	if ^uint64(0)-totalDebitUnits < orderFeeUnits {
		return OrderCreateBody{}, errors.New("chain: total debit overflow")
	}
	totalDebitUnits += orderFeeUnits

	var burnUnitsV1 uint64
	if feeV2 == nil {
		burnUnitsV1 = HMCToUnits(prepaid * OrderBurnRateAt(tipH)) // v1 counter-only burn
	}

	var payerAddr string
	_ = s.db.QueryRowContext(ctx, `SELECT address FROM wallet WHERE id=1`).Scan(&payerAddr)
	return OrderCreateBody{
		ID:              id,
		Artifact:        artifact,
		Kind:            string(kind),
		ManifestJSON:    string(committedManifest),
		TargetSolves:    target,
		RewardHMC:       m.RewardHMC,
		PrepaidHMC:      prepaid,
		PrepaidUnits:    prepaidUnits,
		OrderFeeUnits:   orderFeeUnits,
		TotalDebitUnits: totalDebitUnits,
		FeeAsset:        feeAsset,
		FeeV2:           feeV2,
		BurnUnitsV1:     burnUnitsV1,
		TTLSeconds:      ttlSec,
		PayerAddress:    strings.TrimSpace(payerAddr),
	}, nil
}

// SubmitOrderCreateV1 prices + admits an order and enqueues it into the economy pool. It mutates no
// balance/escrow state; the booking happens when a block includes the tx and applyOrderCreateV1 runs.
// Returns the pool tx hash. Reached only on the economy-in-block path.
// submitOrderCreateInBlock is the API create path at/above the economy activation height: it prices +
// admits + enqueues the order into the economy pool (booked when the producer includes it) and returns
// an InsertOrderResult built from the priced body with a projected post-book balance. The order is
// pending until the next block, so ExpiresAtUnix (measured from block time) is left for the applier.
func (s *Service) submitOrderCreateInBlock(ctx context.Context, manifestJSON []byte) (*InsertOrderResult, error) {
	body, err := s.priceOrderCreateV1(ctx, manifestJSON)
	if err != nil {
		return nil, err
	}
	if _, err := s.SubmitOrderCreateV1(ctx, manifestJSON); err != nil {
		return nil, err
	}
	var walletAddr string
	var balUnits uint64
	s.mu.Lock()
	err = s.db.QueryRowContext(ctx, `SELECT address FROM wallet WHERE id=1`).Scan(&walletAddr)
	if err == nil {
		err = s.db.QueryRowContext(ctx, `SELECT COALESCE(balance_units,0) FROM accounts WHERE address=?`, strings.TrimSpace(walletAddr)).Scan(&balUnits)
	}
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	after := balUnits
	if after >= body.TotalDebitUnits {
		after -= body.TotalDebitUnits
	} else {
		after = 0
	}
	// Burn is in FeeV2.BurnUnits for a v2 HMC order (BurnUnitsV1 is zero then); fall back to the v1
	// field otherwise, matching the synchronous create response.
	burnUnits := body.BurnUnitsV1
	if body.FeeV2 != nil {
		burnUnits = body.FeeV2.BurnUnits
	}
	// payer_ref is not committed; echo the submitter's own label back in the API response (hub-local).
	var mref struct {
		PayerRef string `json:"payer_ref"`
	}
	_ = json.Unmarshal(manifestJSON, &mref)
	return &InsertOrderResult{
		ID:            body.ID,
		PayerRef:      strings.TrimSpace(mref.PayerRef),
		PrepaidHMC:    body.PrepaidHMC,
		OrderFeeHMC:   UnitsToHMC(body.OrderFeeUnits),
		TotalDebitHMC: UnitsToHMC(body.TotalDebitUnits),
		BurnHMC:       UnitsToHMC(burnUnits),
		BalanceAfter:  UnitsToHMC(after),
		Fee:           body.FeeV2,
		TTLSeconds:    body.TTLSeconds,
	}, nil
}

func (s *Service) SubmitOrderCreateV1(ctx context.Context, manifestJSON []byte) (string, error) {
	body, err := s.priceOrderCreateV1(ctx, manifestJSON)
	if err != nil {
		return "", err
	}
	// Admission (read-only): current balance and the hourly escrow cap. Consensus booking re-checks
	// balance at apply time; this is a courtesy rejection at submit, like an underfunded transfer.
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	var walletAddrHold string
	if err := tx.QueryRowContext(ctx, `SELECT address FROM wallet WHERE id = 1`).Scan(&walletAddrHold); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", errors.New("chain: genesis required (wallet row missing)")
		}
		return "", err
	}
	walletAddrHold = strings.TrimSpace(walletAddrHold)
	var balUnits uint64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(balance_units,0) FROM accounts WHERE address=?`, walletAddrHold).Scan(&balUnits); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if balUnits < body.TotalDebitUnits {
		return "", ErrInsufficientBalance
	}
	blocked, err := s.escrowReservationBlocksSpend(ctx, "hmc", walletAddrHold, balUnits, body.TotalDebitUnits)
	if err != nil {
		return "", err
	}
	if blocked {
		return "", ErrInsufficientBalance
	}
	pendingDebit, pendingPrepaid, err := pendingOrderCreateDebitTx(ctx, tx, walletAddrHold)
	if err != nil {
		return "", err
	}
	if pendingDebit > balUnits || balUnits-pendingDebit < body.TotalDebitUnits {
		return "", ErrInsufficientBalance
	}
	// Hourly escrow cap: ADMISSION-ONLY anti-spam courtesy, deliberately NOT a consensus rule. It uses
	// a per-node env value and wall-clock, so it must never gate canonical booking (applyOrderCreateV1
	// does not consult it). Two orders admitted concurrently can jointly exceed the cap in one block;
	// that is acceptable because the escrow is fully funded by the payer's debit — no invariant breaks,
	// only the rate limit is soft. Do not move this check into the applier with the env value.
	hourCap := defaultMaxOrderEscrowPerHourHMC
	if v := strings.TrimSpace(os.Getenv("HACKME_MAX_ORDER_ESCROW_PER_HOUR_HMC")); v != "" {
		if x, err := strconv.ParseFloat(v, 64); err == nil && x > 0 {
			hourCap = x
		}
	}
	var hourEscrow float64
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(prepaid_hmc),0) FROM tasks WHERE created_at >= ?`,
		time.Now().Unix()-3600).Scan(&hourEscrow); err != nil {
		return "", err
	}
	if hourEscrow+pendingPrepaid+body.PrepaidHMC > hourCap+1e-12 {
		return "", ErrOrderEscrowRateLimited
	}
	bodyJSON, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	bt := BlockTx{Kind: BlockTxOrderCreate, Body: bodyJSON}
	// Bound the ENCODED envelope so no single entry can exceed the block byte budget (JSON escaping
	// can expand the body, so bounding the raw body is not enough).
	if n, err := encodedBlockTxSize(bt); err != nil {
		return "", err
	} else if n > maxEncodedBlockTxBytes {
		return "", ErrCommittedEntryTooLarge
	}
	hash := bt.HashHex()
	var walletAddr string
	_ = tx.QueryRowContext(ctx, `SELECT address FROM wallet WHERE id = 1`).Scan(&walletAddr)
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO economy_pool (tx_hash, kind, body_json, from_address, received_at, status, reject_code)
		 VALUES (?,?,?,?,?, 'pending', '')
		 ON CONFLICT(tx_hash) DO UPDATE SET status='pending', reject_code='', received_at=excluded.received_at
		   WHERE economy_pool.status='rejected'`,
		hash, BlockTxOrderCreate, string(bodyJSON), walletAddr, time.Now().Unix()); err != nil {
		return "", err
	}
	// Keep the payer_ref hub-local (#181): it is NOT in the committed body, so persist the
	// submitter's own label keyed by order id. applyOrderCreateV1 reads it here when it books the
	// task row on this node; other nodes simply have no row and serve an empty payer_ref.
	var mref struct {
		PayerRef string `json:"payer_ref"`
	}
	_ = json.Unmarshal(manifestJSON, &mref)
	if pr := strings.TrimSpace(mref.PayerRef); pr != "" {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO order_payer_ref (order_id, payer_ref) VALUES (?, ?)
			 ON CONFLICT(order_id) DO UPDATE SET payer_ref=excluded.payer_ref`,
			body.ID, pr); err != nil {
			return "", err
		}
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return hash, nil
}

// applyEconomyBlockTx dispatches one committed economy transaction to its deterministic applier.
// Reached only at/above the economy activation height. rejectCode is non-empty (and applied false)
// when the tx is valid-but-unbookable now (e.g. insufficient balance), which books nothing.
func (s *Service) applyEconomyBlockTx(ctx context.Context, tx *sql.Tx, blockIndex uint64, blockTime int64, bt BlockTx) (applied bool, rejectCode string, err error) {
	switch bt.Kind {
	case BlockTxOrderCreate:
		var body OrderCreateBody
		if err := json.Unmarshal(bt.Body, &body); err != nil {
			return false, "malformed_body", nil
		}
		return s.applyOrderCreateV1(ctx, tx, blockIndex, blockTime, body)
	case BlockTxHmsMint:
		var body HmsMintBody
		if err := json.Unmarshal(bt.Body, &body); err != nil {
			return false, "malformed_body", nil
		}
		return s.applyHmsMintV1(ctx, tx, blockIndex, blockTime, body)
	case BlockTxHmsMarketPay:
		var body HmsMarketPayBody
		if err := json.Unmarshal(bt.Body, &body); err != nil {
			return false, "malformed_body", nil
		}
		return s.applyHmsMarketPayV1(ctx, tx, blockIndex, blockTime, body)
	case BlockTxSupMint:
		var body SupMintBody
		if err := json.Unmarshal(bt.Body, &body); err != nil {
			return false, "malformed_body", nil
		}
		return s.applySupMintV1(ctx, tx, blockIndex, blockTime, body)
	case BlockTxSupBurnFee:
		var body SUPFeeBurn
		if err := json.Unmarshal(bt.Body, &body); err != nil {
			return false, "malformed_body", nil
		}
		return s.applySupBurnFeeV1(ctx, tx, blockIndex, blockTime, body)
	case BlockTxServiceBurn:
		var body ServiceBurnBody
		if err := json.Unmarshal(bt.Body, &body); err != nil {
			return false, "malformed_body", nil
		}
		return s.applyServiceBurnV1(ctx, tx, blockIndex, blockTime, body)
	case BlockTxFuzzSettle:
		var body FuzzSettleBody
		if err := json.Unmarshal(bt.Body, &body); err != nil {
			return false, "malformed_body", nil
		}
		if reject, err := s.rejectLegacyEscrowTerminalV1(ctx, tx, blockIndex, body.CampaignID); reject != "" || err != nil {
			return false, reject, err
		}
		return s.applyFuzzSettleV1(ctx, tx, blockIndex, body)
	case BlockTxFuzzEscrowOpen:
		var body FuzzEscrowOpenBody
		if err := json.Unmarshal(bt.Body, &body); err != nil {
			return false, "malformed_body", nil
		}
		return s.applyFuzzEscrowOpenV1(ctx, tx, body)
	case BlockTxFuzzEscrowClose:
		var body FuzzEscrowCloseBody
		if err := json.Unmarshal(bt.Body, &body); err != nil {
			return false, "malformed_body", nil
		}
		if !body.UndoUnstartedFee {
			if reject, err := s.rejectLegacyEscrowTerminalV1(ctx, tx, blockIndex, body.CampaignID); reject != "" || err != nil {
				return false, reject, err
			}
		}
		return s.applyFuzzEscrowCloseV1(ctx, tx, body)
	case BlockTxFuzzEscrowReopen:
		var body FuzzEscrowReopenBody
		if err := json.Unmarshal(bt.Body, &body); err != nil {
			return false, "malformed_body", nil
		}
		if reject, err := s.rejectLegacyEscrowReopenV1(ctx, tx, blockIndex, body.CampaignID); reject != "" || err != nil {
			return false, reject, err
		}
		return s.applyFuzzEscrowReopenV1(ctx, tx, body)
	case escrowOpenV2Kind:
		if !EscrowOpenV2ActiveForIndex(blockIndex) {
			return false, "unknown_kind", fmt.Errorf("chain: unknown economy tx kind %q", bt.Kind)
		}
		return s.applyFuzzEscrowOpenV2Committed(ctx, tx, blockIndex, blockTime, bt)
	case escrowSettleV2Kind:
		if !EscrowCloseV2ActiveForIndex(blockIndex) {
			return false, "unknown_kind", fmt.Errorf("chain: unknown economy tx kind %q", bt.Kind)
		}
		return s.applyFuzzEscrowSettleV2Committed(ctx, tx, blockIndex, blockTime, bt)
	case escrowCloseV2Kind:
		if !EscrowCloseV2ActiveForIndex(blockIndex) {
			return false, "unknown_kind", fmt.Errorf("chain: unknown economy tx kind %q", bt.Kind)
		}
		return s.applyFuzzEscrowCloseV2Committed(ctx, tx, blockIndex, blockTime, bt)
	case escrowReopenV2Kind:
		if !EscrowCloseV2ActiveForIndex(blockIndex) {
			return false, "unknown_kind", fmt.Errorf("chain: unknown economy tx kind %q", bt.Kind)
		}
		return s.applyFuzzEscrowReopenV2Committed(ctx, tx, blockIndex, blockTime, bt)
	default:
		return false, "unknown_kind", fmt.Errorf("chain: unknown economy tx kind %q", bt.Kind)
	}
}

// applyOrderCreateV1 books a priced order_create body deterministically by block timestamp/height.
// It re-checks balance (rejecting if the order no longer fits) and then reproduces the create
// booking: debit payer by total, apply the fee leg (v2 real burn+platform, or v1 dev fee +
// counter-only burn), raise the escrow counter, and insert the open task dated at blockTime.
func (s *Service) applyOrderCreateV1(ctx context.Context, tx *sql.Tx, blockIndex uint64, blockTime int64, b OrderCreateBody) (bool, string, error) {
	// Validate the amount contract BEFORE any mutation. The committed body decoded and matched the
	// tx_set_root, but the root does not establish that the debit funds the escrow and the fee: an
	// imported body could carry a large PrepaidUnits with a tiny TotalDebitUnits and book escrow the
	// payer never funded. Re-derive the relationship priceOrderCreateV1 guarantees
	// (TotalDebitUnits == PrepaidUnits + OrderFeeUnits, OrderFeeUnits == FeeV2.HMCUnits() in v2) with
	// checked arithmetic. A legitimately priced order always passes; an inconsistent body is a soft
	// reject (deterministic on every node — never a hard block error that would stall the chain).
	if b.PrepaidUnits == 0 {
		return false, "invalid_amount", nil
	}
	if b.FeeV2 != nil {
		if b.FeeV2.Asset != FeeAssetHMC && b.FeeV2.Asset != FeeAssetSUP {
			return false, "invalid_fee_asset", nil
		}
		if b.OrderFeeUnits != b.FeeV2.HMCUnits() {
			return false, "amount_mismatch", nil
		}
	}
	if b.OrderFeeUnits > ^uint64(0)-b.PrepaidUnits || b.PrepaidUnits+b.OrderFeeUnits != b.TotalDebitUnits {
		return false, "amount_mismatch", nil
	}
	// Escrow is refunded as reward × remaining solves. Prepaid must be that product
	// or a later expiry either hard-fails the block (escrow short) or leaves units
	// stranded in the order-escrow counter.
	rewardUnits := HMCToUnits(b.RewardHMC)
	if b.TargetSolves < 1 || rewardUnits == 0 {
		return false, "invalid_amount", nil
	}
	if uint64(b.TargetSolves) > (^uint64(0))/rewardUnits || rewardUnits*uint64(b.TargetSolves) != b.PrepaidUnits {
		return false, "amount_mismatch", nil
	}
	payer := strings.TrimSpace(b.PayerAddress)
	var walletAddr string
	var walletBal uint64
	walletErr := tx.QueryRowContext(ctx, `SELECT address, balance_units FROM wallet WHERE id = 1`).Scan(&walletAddr, &walletBal)
	if walletErr != nil && !errors.Is(walletErr, sql.ErrNoRows) {
		return false, "", walletErr
	}
	if payer == "" {
		if EconomyInBlockActiveForIndex(blockIndex) {
			return false, "missing_payer", nil
		}
		if walletErr != nil {
			return false, "no_wallet", nil
		}
		payer = strings.TrimSpace(walletAddr)
	}
	walletAddr = strings.TrimSpace(walletAddr)
	touchWallet := walletErr == nil && walletAddr == payer
	var accountUnits uint64
	if err := tx.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address = ?`, payer).Scan(&accountUnits); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, "insufficient_balance", nil
		}
		return false, "", err
	}
	// v2 escrow booking updates canonical accounts only. The primary wallet row is
	// a local mirror, so a stale wallet must not reject an order the accounts can
	// fund, and a high wallet must not hide an underfunded account. Witness wallets
	// are a different address and stay untouched.
	if touchWallet && walletBal != accountUnits {
		if _, err := tx.ExecContext(ctx, `UPDATE wallet SET balance_units = ?, balance_hmc = ? WHERE id = 1`, accountUnits, UnitsToHMC(accountUnits)); err != nil {
			return false, "", err
		}
		walletBal = accountUnits
	}
	if accountUnits < b.TotalDebitUnits || (touchWallet && walletBal < b.TotalDebitUnits) {
		return false, "insufficient_balance", nil
	}
	// Reject a duplicate id up front so the UNIQUE insert below never aborts the block.
	var dup int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM tasks WHERE id = ?`, b.ID).Scan(&dup); err == nil {
		return false, "duplicate_id", nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return false, "", err
	}

	// Pre-check SUP fee bookability BEFORE any debit. A v2 SUP-fee order burns FeeV2.SUPUnits from the
	// payer via applyOrderFeeV2Tx below; if the payer is short, burnSUPForFeeTx returns a hard error
	// AFTER the HMC debit has run, which would roll back (and fail) the whole block rather than reject
	// just this order. Mirror burnSUPForFeeTx's check here and soft-reject instead, before mutating.
	if b.FeeV2 != nil && b.FeeV2.Asset == FeeAssetSUP && b.FeeV2.SUPUnits > 0 {
		var supBal uint64
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(balance_sup_units,0) FROM accounts WHERE address = ?`, payer).Scan(&supBal)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && supBal < b.FeeV2.SUPUnits) {
			return false, "insufficient_sup_fee", nil
		} else if err != nil {
			return false, "", err
		}
	}

	if touchWallet {
		if _, err := tx.ExecContext(ctx, `UPDATE wallet SET balance_units = balance_units - ?, balance_hmc = (balance_units - ?) / ? WHERE id = 1`, b.TotalDebitUnits, b.TotalDebitUnits, float64(UnitsPerHMC)); err != nil {
			return false, "", err
		}
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE accounts SET balance_units = balance_units - ?, updated_at = ? WHERE address = ?`,
		b.TotalDebitUnits, blockTime, payer); err != nil {
		return false, "", err
	}
	if b.FeeV2 != nil {
		if _, err := s.applyOrderFeeV2Tx(ctx, tx, payer, *b.FeeV2, "order:"+b.ID); err != nil {
			return false, "", err
		}
	} else if b.OrderFeeUnits > 0 {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO accounts (address, balance_units, next_nonce, updated_at) VALUES (?, ?, 0, ?)
			 ON CONFLICT(address) DO UPDATE SET balance_units=accounts.balance_units + excluded.balance_units, updated_at=excluded.updated_at`,
			DevFeeAddress, b.OrderFeeUnits, blockTime); err != nil {
			return false, "", err
		}
		if DevFeeAddress == walletAddr {
			if _, err := tx.ExecContext(ctx, `UPDATE wallet SET balance_units = balance_units + ?, balance_hmc = (balance_units + ?) / ? WHERE id = 1`, b.OrderFeeUnits, b.OrderFeeUnits, float64(UnitsPerHMC)); err != nil {
				return false, "", err
			}
		}
	}
	if b.FeeV2 == nil && b.BurnUnitsV1 > 0 {
		// v1 counter-only burn: no units leave any balance, the burned counter moves.
		mintedUnits, burnedUnits, err := s.econTotalsUnits(ctx, tx)
		if err != nil {
			return false, "", err
		}
		if err := s.upsertMetaUint(ctx, tx, metaTotalBurnedUnits, burnedUnits+b.BurnUnitsV1); err != nil {
			return false, "", err
		}
		if err := s.upsertMetaFloat(ctx, tx, metaTotalBurnedHMC, UnitsToHMC(burnedUnits+b.BurnUnitsV1)); err != nil {
			return false, "", err
		}
		if err := s.upsertMetaFloat(ctx, tx, metaTotalMintedHMC, UnitsToHMC(mintedUnits)); err != nil {
			return false, "", err
		}
	}
	curEscrowUnits, err := s.metaUint(ctx, tx, metaOrderEscrowUnits, 0)
	if err != nil {
		return false, "", err
	}
	if ^uint64(0)-curEscrowUnits < b.PrepaidUnits {
		return false, "", errors.New("chain: order escrow counter overflow")
	}
	if err := s.upsertMetaUint(ctx, tx, metaOrderEscrowUnits, curEscrowUnits+b.PrepaidUnits); err != nil {
		return false, "", err
	}

	var feeRecord OrderFeeV2
	if b.FeeV2 != nil {
		feeRecord = *b.FeeV2
	}
	// payer_ref is hub-local (#181): not in the committed body. On the originating node it was stored
	// at submit (order_payer_ref); other nodes have no row and book an empty label. Non-consensus, so
	// this per-node difference never affects the committed set or any hash.
	var payerRef string
	_ = tx.QueryRowContext(ctx, `SELECT payer_ref FROM order_payer_ref WHERE order_id=?`, b.ID).Scan(&payerRef)
	expiresAt := blockTime + b.TTLSeconds
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO tasks (id, artifact_hash, reward, status, created_at, manifest_json, kind, target_solves, progress_count, payer_ref, prepaid_hmc, expires_at,
		  fee_asset, fee_burn_units, fee_platform_units, fee_sup_units, payer_address)
		 VALUES (?,?,?,?,?,?,?,?,0,?,?,?,?,?,?,?,?)`,
		b.ID, b.Artifact, b.RewardHMC, TaskStatusOpen, blockTime, b.ManifestJSON, b.Kind, b.TargetSolves, payerRef, b.PrepaidHMC, expiresAt,
		feeRecord.Asset, feeRecord.BurnUnits, feeRecord.PlatformUnits, feeRecord.SUPUnits, payer,
	); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return false, "duplicate_id", nil
		}
		return false, "", err
	}
	return true, "", nil
}
