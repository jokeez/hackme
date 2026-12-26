package chain

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"
)

const (
	UnitsPerHMC             = uint64(100_000_000)
	DefaultTransferMinFee   = uint64(1000)
	DefaultTransferMaxBatch = 256
	TransferSigAlgEd25519   = "ed25519"
	// maxTransferMemoBytes is the HMC/SUP/HMS memo cap. JSON escaping can expand
	// a longer memo past the committed-set envelope budget.
	maxTransferMemoBytes = 256
)

type TransferTx struct {
	TxType        string `json:"tx_type"`
	SigAlg        string `json:"sig_alg,omitempty"`
	From          string `json:"from"`
	To            string `json:"to"`
	AmountUnits   uint64 `json:"amount_units"`
	FeeUnits      uint64 `json:"fee_units"`
	Nonce         uint64 `json:"nonce"`
	TimestampUnix int64  `json:"timestamp_unix"`
	Memo          string `json:"memo,omitempty"`
	PubKeyEd25519 string `json:"pubkey_ed25519"`
	SigEd25519    string `json:"sig_ed25519"`
	// ChainID binds the signature to one network (required from Economics v2, see checkTxChainID).
	ChainID string `json:"chain_id,omitempty"`
}

type TransferAddressState struct {
	Address      string `json:"address"`
	BalanceUnits uint64 `json:"balance_units"`
	NextNonce    uint64 `json:"next_nonce"`
}

type WalletEarningsBucket struct {
	BucketUnix    int64   `json:"bucket_unix"`
	ReceivedHMC   float64 `json:"received_hmc"`
	SentHMC       float64 `json:"sent_hmc"`
	NetHMC        float64 `json:"net_hmc"`
	SettledOutHMC float64 `json:"settled_out_hmc"`
	TxCount       int64   `json:"tx_count"`
}

type WalletEarningsSummary struct {
	Address          string  `json:"address"`
	WindowHours      int     `json:"window_hours"`
	BucketSec        int     `json:"bucket_sec"`
	NowUnix          int64   `json:"now_unix"`
	TotalReceivedHMC float64 `json:"total_received_hmc"`
	TotalSentHMC     float64 `json:"total_sent_hmc"`
	TotalNetHMC      float64 `json:"total_net_hmc"`
	Received24hHMC   float64 `json:"received_24h_hmc"`
	Sent24hHMC       float64 `json:"sent_24h_hmc"`
	Net24hHMC        float64 `json:"net_24h_hmc"`
	SettledOut24hHMC float64 `json:"settled_out_24h_hmc"`
	TxCount24h       int64   `json:"tx_count_24h"`
	// Window totals match window_hours + bucket_sec query (not rolling 24h).
	SettledOutWindowHMC float64                `json:"settled_out_window_hmc"`
	TxCountWindow       int64                  `json:"tx_count_window"`
	Buckets             []WalletEarningsBucket `json:"buckets"`
}

type TransferStatusRow struct {
	TxHash      string `json:"tx_hash"`
	Status      string `json:"status"`
	BlockIndex  int64  `json:"block_index,omitempty"`
	BlockHash   string `json:"block_hash,omitempty"`
	RejectCode  string `json:"reject_code,omitempty"`
	From        string `json:"from"`
	To          string `json:"to"`
	AmountUnits uint64 `json:"amount_units"`
	FeeUnits    uint64 `json:"fee_units"`
	Nonce       uint64 `json:"nonce"`
	Memo        string `json:"memo,omitempty"`
}

func memoFromTransferTxJSON(txJSON string) string {
	txJSON = strings.TrimSpace(txJSON)
	if txJSON == "" {
		return ""
	}
	var memo struct {
		Memo string `json:"memo"`
	}
	if err := json.Unmarshal([]byte(txJSON), &memo); err != nil {
		return ""
	}
	return strings.TrimSpace(memo.Memo)
}

func HMCToUnits(v float64) uint64 {
	if v <= 0 {
		return 0
	}
	return uint64(v*float64(UnitsPerHMC) + 0.5)
}

func UnitsToHMC(v uint64) float64 {
	return float64(v) / float64(UnitsPerHMC)
}

func addressFromPubKeyHex(pubHex string) (string, error) {
	raw, err := hex.DecodeString(strings.TrimSpace(pubHex))
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return "", errors.New("invalid pubkey")
	}
	sum := sha256.Sum256(raw)
	return "HMC-" + hex.EncodeToString(sum[:])[:16], nil
}

func (tx TransferTx) canonicalBytes() ([]byte, error) {
	wire := struct {
		TxType        string `json:"tx_type"`
		SigAlg        string `json:"sig_alg,omitempty"`
		From          string `json:"from"`
		To            string `json:"to"`
		AmountUnits   uint64 `json:"amount_units"`
		FeeUnits      uint64 `json:"fee_units"`
		Nonce         uint64 `json:"nonce"`
		TimestampUnix int64  `json:"timestamp_unix"`
		Memo          string `json:"memo,omitempty"`
		PubKeyEd25519 string `json:"pubkey_ed25519"`
		ChainID       string `json:"chain_id,omitempty"` // omitted when empty: legacy signatures unchanged
	}{
		TxType:        tx.TxType,
		SigAlg:        strings.TrimSpace(strings.ToLower(tx.SigAlg)),
		From:          strings.TrimSpace(tx.From),
		To:            strings.TrimSpace(tx.To),
		AmountUnits:   tx.AmountUnits,
		FeeUnits:      tx.FeeUnits,
		Nonce:         tx.Nonce,
		TimestampUnix: tx.TimestampUnix,
		Memo:          tx.Memo,
		PubKeyEd25519: strings.TrimSpace(tx.PubKeyEd25519),
		ChainID:       strings.TrimSpace(tx.ChainID),
	}
	return json.Marshal(wire)
}

// CanonicalBytes returns the canonical JSON payload used for signature checks.
func (tx TransferTx) CanonicalBytes() ([]byte, error) {
	return tx.canonicalBytes()
}

func (tx TransferTx) HashHex() (string, error) {
	b, err := tx.canonicalBytes()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// ValidateTransferShape checks structural fields without DB access (fast API reject).
func ValidateTransferShape(tx TransferTx) (code, msg string) {
	if tx.TxType != "transfer_v1" {
		return "invalid_tx_type", "tx_type must be transfer_v1"
	}
	from := strings.TrimSpace(tx.From)
	to := strings.TrimSpace(tx.To)
	if from == "" || to == "" || from == to {
		return "invalid_address", "from/to invalid"
	}
	// Parity with HMS (#28): signing payload trims From/To, but settlement credits
	// the raw strings — reject surrounding whitespace so funds cannot strand.
	if tx.From != from || tx.To != to {
		return "invalid_address", "from/to must not contain surrounding whitespace"
	}
	if tx.AmountUnits == 0 {
		return "invalid_amount", "amount_units must be > 0"
	}
	if tx.FeeUnits < DefaultTransferMinFee {
		return "invalid_fee", "fee below minimum"
	}
	// database/sql cannot bind uint64 with the high bit set into SQLite INTEGER.
	if !FitsSQLiteBindUint64(tx.Nonce) || !FitsSQLiteBindUint64(tx.AmountUnits) || !FitsSQLiteBindUint64(tx.FeeUnits) {
		return "invalid_amount", "nonce/amount/fee out of supported range"
	}
	if len(tx.Memo) > maxTransferMemoBytes {
		return "invalid_memo", "memo too long"
	}
	return transferTimestampWindow(tx.TimestampUnix, time.Now().Unix())
}

// transferTimestampWindow is the admission window for a transfer timestamp.
// Submit checks it against the wall clock. Apply checks it against the block
// timestamp: a witness replaying a committed transfer days later must reach the
// same include/reject the producer did, or the state root diverges.
func transferTimestampWindow(txTs, asOf int64) (string, string) {
	if txTs <= 0 {
		return "invalid_timestamp", "timestamp required"
	}
	if asOf <= 0 {
		asOf = time.Now().Unix()
	}
	if txTs < asOf-86400 {
		return "tx_too_old", "tx too old"
	}
	if txTs > asOf+3600 {
		return "tx_too_far_in_future", "tx too far in future"
	}
	return "", ""
}

func (s *Service) validateTransferTx(ctx context.Context, tx TransferTx, q queryRowContext, asOf int64) (string, string) {
	if tx.TxType != "transfer_v1" {
		return "invalid_tx_type", "tx_type must be transfer_v1"
	}
	from := strings.TrimSpace(tx.From)
	to := strings.TrimSpace(tx.To)
	if from == "" || to == "" || from == to {
		return "invalid_address", "from/to invalid"
	}
	// Same whitespace guard as ValidateTransferShape / HMS (#28).
	if tx.From != from || tx.To != to {
		return "invalid_address", "from/to must not contain surrounding whitespace"
	}
	if tx.AmountUnits == 0 {
		return "invalid_amount", "amount_units must be > 0"
	}
	if tx.FeeUnits < DefaultTransferMinFee {
		return "invalid_fee", "fee below minimum"
	}
	if !FitsSQLiteBindUint64(tx.Nonce) || !FitsSQLiteBindUint64(tx.AmountUnits) || !FitsSQLiteBindUint64(tx.FeeUnits) {
		return "invalid_amount", "nonce/amount/fee out of supported range"
	}
	if len(tx.Memo) > maxTransferMemoBytes {
		return "invalid_memo", "memo too long"
	}
	if code, msg := transferTimestampWindow(tx.TimestampUnix, asOf); code != "" {
		return code, msg
	}
	alg := strings.TrimSpace(strings.ToLower(tx.SigAlg))
	if alg == "" {
		alg = TransferSigAlgEd25519
	}
	if alg != TransferSigAlgEd25519 {
		return "unsupported_sig_alg", "unsupported signature algorithm"
	}
	pub, err := hex.DecodeString(strings.TrimSpace(tx.PubKeyEd25519))
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return "invalid_signature", "invalid pubkey"
	}
	sig, err := hex.DecodeString(strings.TrimSpace(tx.SigEd25519))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return "invalid_signature", "invalid signature"
	}
	b, err := tx.canonicalBytes()
	if err != nil {
		return "invalid_tx_encoding", err.Error()
	}
	if !ed25519.Verify(ed25519.PublicKey(pub), b, sig) {
		return "invalid_signature", "signature verify failed"
	}
	if !pubKeyOwnsAddress(tx.PubKeyEd25519, tx.From) {
		return "address_pubkey_mismatch", "from does not match pubkey"
	}
	var bal, nonce uint64
	err = q.QueryRowContext(ctx, `SELECT balance_units, next_nonce FROM accounts WHERE address = ?`, tx.From).Scan(&bal, &nonce)
	if errors.Is(err, sql.ErrNoRows) {
		return "insufficient_balance", "sender not funded"
	}
	if err != nil {
		return "internal_error", err.Error()
	}
	if nonce != tx.Nonce {
		return "invalid_nonce", "nonce mismatch"
	}
	total := tx.AmountUnits + tx.FeeUnits
	if total < tx.AmountUnits || bal < total {
		return "insufficient_balance", "insufficient balance"
	}
	return "", ""
}

func (s *Service) SubmitTransferTx(ctx context.Context, tx TransferTx) (string, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	code, msg := s.validateTransferTx(ctx, tx, s.db, time.Now().Unix())
	if code == "" {
		code, msg = s.checkTxChainIDNextQ(ctx, s.db, tx.ChainID)
	}
	if code == "" {
		code, msg = s.checkSpendRulesNextQ(ctx, s.db, tx.From, tx.To, tx.PubKeyEd25519)
	}
	if code == "" {
		var bal uint64
		if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(balance_units,0) FROM accounts WHERE address=?`, tx.From).Scan(&bal); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", "internal_error", err
		}
		blocked, err := s.escrowReservationBlocksSpend(ctx, "hmc", tx.From, bal, tx.AmountUnits+tx.FeeUnits)
		if err != nil {
			return "", "internal_error", err
		}
		if blocked {
			return "", "insufficient_balance", errors.New("insufficient balance")
		}
	}
	if code != "" {
		return "", code, errors.New(msg)
	}
	txHash, err := tx.HashHex()
	if err != nil {
		return "", "invalid_tx_encoding", err
	}
	// A hash already in history (included or rejected) must not re-enter the pool: re-applying it
	// failed the history insert on UNIQUE(tx_hash) and aborted every later block (chain halt).
	var seenHist int
	if err := s.db.QueryRowContext(ctx, `SELECT 1 FROM tx_history WHERE tx_hash=? LIMIT 1`, txHash).Scan(&seenHist); err == nil {
		return "", "duplicate_or_replay", errors.New("tx already processed")
	} else if !errors.Is(err, sql.ErrNoRows) {
		return "", "internal_error", err
	}
	var existingHash string
	err = s.db.QueryRowContext(ctx,
		`SELECT tx_hash FROM tx_pool WHERE from_address = ? AND nonce = ? AND status = 'pending' LIMIT 1`,
		tx.From, tx.Nonce).Scan(&existingHash)
	if err == nil {
		if strings.TrimSpace(existingHash) == txHash {
			return "", "duplicate_or_replay", errors.New("duplicate tx")
		}
		var oldFee uint64
		if ferr := s.db.QueryRowContext(ctx, `SELECT COALESCE(fee_units,0) FROM tx_pool WHERE tx_hash=? AND status='pending'`, existingHash).Scan(&oldFee); ferr != nil {
			return "", "internal_error", ferr
		}
		// Same sender and nonce may replace a pending transfer only with a strictly higher fee.
		if tx.FeeUnits <= oldFee {
			return "", "pending_nonce_conflict", errors.New("pending tx with same nonce already exists")
		}
		if _, uerr := s.db.ExecContext(ctx, `UPDATE tx_pool SET status='replaced' WHERE tx_hash=? AND status='pending'`, existingHash); uerr != nil {
			return "", "internal_error", uerr
		}
	}
	restoreReplaced := func() {
		if strings.TrimSpace(existingHash) == "" {
			return
		}
		_, _ = s.db.ExecContext(ctx, `UPDATE tx_pool SET status='pending' WHERE tx_hash=? AND status='replaced'`, existingHash)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", "internal_error", err
	}
	raw, _ := json.Marshal(tx)
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO tx_pool (tx_hash, tx_json, from_address, to_address, nonce, fee_units, amount_units, received_at, status, reject_code)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'pending', '')`,
		txHash, string(raw), tx.From, tx.To, tx.Nonce, tx.FeeUnits, tx.AmountUnits, time.Now().Unix(),
	)
	if err != nil {
		restoreReplaced()
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return "", "duplicate_or_replay", errors.New("duplicate tx")
		}
		return "", "internal_error", err
	}
	return txHash, "pending", nil
}

func (s *Service) TransferAddressState(ctx context.Context, address string) (TransferAddressState, error) {
	var st TransferAddressState
	err := s.db.QueryRowContext(ctx, `SELECT address, balance_units, next_nonce FROM accounts WHERE address = ?`, strings.TrimSpace(address)).
		Scan(&st.Address, &st.BalanceUnits, &st.NextNonce)
	if errors.Is(err, sql.ErrNoRows) {
		return TransferAddressState{Address: strings.TrimSpace(address)}, nil
	}
	return st, err
}

func (s *Service) WalletEarningsSummary(ctx context.Context, address string, windowHours, bucketSec int) (WalletEarningsSummary, error) {
	addr := strings.TrimSpace(address)
	if windowHours <= 0 {
		windowHours = 24
	}
	if windowHours > 24*90 {
		windowHours = 24 * 90
	}
	if bucketSec <= 0 {
		bucketSec = 3600
	}
	if bucketSec < 300 {
		bucketSec = 300
	}
	if bucketSec > 86400 {
		bucketSec = 86400
	}
	nowUnix := time.Now().Unix()
	windowStart := nowUnix - int64(windowHours*3600)
	dailyStart := nowUnix - 86400
	type agg struct {
		ReceivedUnits   uint64
		SentUnits       uint64
		SettledOutUnits uint64
		TxCount         int64
	}
	rollup := map[int64]*agg{}
	var totalRecv, totalSent, recv24, sent24, settled24, settledWindow uint64
	var tx24, txWindow int64

	rows, err := s.db.QueryContext(ctx,
		`SELECT from_address, to_address, amount_units, fee_units, applied_at, tx_json
		 FROM tx_history
		 WHERE status='included'
		   AND (from_address = ? OR to_address = ?)
		   AND applied_at >= ?
		 ORDER BY applied_at ASC`,
		addr, addr, windowStart,
	)
	if err != nil {
		return WalletEarningsSummary{}, err
	}
	defer rows.Close()

	for rows.Next() {
		var fromAddr, toAddr string
		var amountUnits, feeUnits uint64
		var appliedAt int64
		var txJSON string
		if err := rows.Scan(&fromAddr, &toAddr, &amountUnits, &feeUnits, &appliedAt, &txJSON); err != nil {
			return WalletEarningsSummary{}, err
		}
		txWindow++
		key := (appliedAt / int64(bucketSec)) * int64(bucketSec)
		a := rollup[key]
		if a == nil {
			a = &agg{}
			rollup[key] = a
		}
		a.TxCount++
		if strings.EqualFold(strings.TrimSpace(toAddr), addr) {
			a.ReceivedUnits += amountUnits
			totalRecv += amountUnits
			if appliedAt >= dailyStart {
				recv24 += amountUnits
				tx24++
			}
		}
		if strings.EqualFold(strings.TrimSpace(fromAddr), addr) {
			// Sent includes fee as full wallet debit.
			spend := amountUnits + feeUnits
			if spend < amountUnits {
				spend = amountUnits
			}
			a.SentUnits += spend
			totalSent += spend
			if appliedAt >= dailyStart {
				sent24 += spend
			}
			var memo struct {
				Memo string `json:"memo"`
			}
			if err := json.Unmarshal([]byte(txJSON), &memo); err == nil && strings.EqualFold(strings.TrimSpace(memo.Memo), "worker_settlement") {
				a.SettledOutUnits += amountUnits
				settledWindow += amountUnits
				if appliedAt >= dailyStart {
					settled24 += amountUnits
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return WalletEarningsSummary{}, err
	}

	keys := make([]int64, 0, len(rollup))
	for k := range rollup {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	buckets := make([]WalletEarningsBucket, 0, len(keys))
	for _, k := range keys {
		a := rollup[k]
		recv := UnitsToHMC(a.ReceivedUnits)
		sent := UnitsToHMC(a.SentUnits)
		buckets = append(buckets, WalletEarningsBucket{
			BucketUnix:    k,
			ReceivedHMC:   recv,
			SentHMC:       sent,
			NetHMC:        recv - sent,
			SettledOutHMC: UnitsToHMC(a.SettledOutUnits),
			TxCount:       a.TxCount,
		})
	}

	return WalletEarningsSummary{
		Address:             addr,
		WindowHours:         windowHours,
		BucketSec:           bucketSec,
		NowUnix:             nowUnix,
		TotalReceivedHMC:    UnitsToHMC(totalRecv),
		TotalSentHMC:        UnitsToHMC(totalSent),
		TotalNetHMC:         UnitsToHMC(totalRecv) - UnitsToHMC(totalSent),
		Received24hHMC:      UnitsToHMC(recv24),
		Sent24hHMC:          UnitsToHMC(sent24),
		Net24hHMC:           UnitsToHMC(recv24) - UnitsToHMC(sent24),
		SettledOut24hHMC:    UnitsToHMC(settled24),
		TxCount24h:          tx24,
		SettledOutWindowHMC: UnitsToHMC(settledWindow),
		TxCountWindow:       txWindow,
		Buckets:             buckets,
	}, nil
}

type WalletCounterpartyRow struct {
	Peer        string  `json:"peer"`
	ReceivedHMC float64 `json:"received_hmc"`
	SentHMC     float64 `json:"sent_hmc"`
	NetHMC      float64 `json:"net_hmc"`
	TxCount     int64   `json:"tx_count"`
	LastUnix    int64   `json:"last_unix"`
}

type WalletTransferEvent struct {
	TxHash       string  `json:"tx_hash"`
	Direction    string  `json:"direction"`
	Counterparty string  `json:"counterparty"`
	AmountHMC    float64 `json:"amount_hmc"`
	AmountUnits  uint64  `json:"amount_units"`
	FeeHMC       float64 `json:"fee_hmc"`
	AppliedUnix  int64   `json:"applied_unix"`
	Memo         string  `json:"memo,omitempty"`
}

type WalletActivitySummary struct {
	Address          string                  `json:"address"`
	WindowHours      int                     `json:"window_hours"`
	NowUnix          int64                   `json:"now_unix"`
	TotalReceivedHMC float64                 `json:"total_received_hmc"`
	TotalSentHMC     float64                 `json:"total_sent_hmc"`
	TotalNetHMC      float64                 `json:"total_net_hmc"`
	TxCountWindow    int64                   `json:"tx_count_window"`
	Counterparties   []WalletCounterpartyRow `json:"counterparties"`
	Recent           []WalletTransferEvent   `json:"recent"`
}

func (s *Service) WalletActivitySummary(ctx context.Context, address string, windowHours, recentLimit int) (WalletActivitySummary, error) {
	addr := strings.TrimSpace(address)
	if windowHours <= 0 {
		windowHours = 24
	}
	if windowHours > 24*90 {
		windowHours = 24 * 90
	}
	if recentLimit <= 0 {
		recentLimit = 40
	}
	if recentLimit > 200 {
		recentLimit = 200
	}
	nowUnix := time.Now().Unix()
	windowStart := nowUnix - int64(windowHours*3600)

	type peerAgg struct {
		recvUnits uint64
		sentUnits uint64
		txCount   int64
		lastUnix  int64
	}
	peers := map[string]*peerAgg{}
	var totalRecv, totalSent uint64
	var txWindow int64
	recent := make([]WalletTransferEvent, 0, recentLimit)

	rows, err := s.db.QueryContext(ctx,
		`SELECT tx_hash, from_address, to_address, amount_units, fee_units, applied_at, tx_json
		 FROM tx_history
		 WHERE status='included'
		   AND (from_address = ? OR to_address = ?)
		   AND applied_at >= ?
		 ORDER BY applied_at DESC`,
		addr, addr, windowStart,
	)
	if err != nil {
		return WalletActivitySummary{}, err
	}
	defer rows.Close()

	for rows.Next() {
		var txHash, fromAddr, toAddr, txJSON string
		var amountUnits, feeUnits uint64
		var appliedAt int64
		if err := rows.Scan(&txHash, &fromAddr, &toAddr, &amountUnits, &feeUnits, &appliedAt, &txJSON); err != nil {
			return WalletActivitySummary{}, err
		}
		txWindow++
		var memo struct {
			Memo string `json:"memo"`
		}
		_ = json.Unmarshal([]byte(txJSON), &memo)
		memoStr := strings.TrimSpace(memo.Memo)

		if strings.EqualFold(strings.TrimSpace(toAddr), addr) {
			totalRecv += amountUnits
			peer := strings.TrimSpace(fromAddr)
			pa := peers[peer]
			if pa == nil {
				pa = &peerAgg{}
				peers[peer] = pa
			}
			pa.recvUnits += amountUnits
			pa.txCount++
			if appliedAt > pa.lastUnix {
				pa.lastUnix = appliedAt
			}
			if len(recent) < recentLimit {
				recent = append(recent, WalletTransferEvent{
					TxHash:       txHash,
					Direction:    "in",
					Counterparty: peer,
					AmountHMC:    UnitsToHMC(amountUnits),
					AmountUnits:  amountUnits,
					FeeHMC:       UnitsToHMC(feeUnits),
					AppliedUnix:  appliedAt,
					Memo:         memoStr,
				})
			}
		}
		if strings.EqualFold(strings.TrimSpace(fromAddr), addr) {
			spend := amountUnits + feeUnits
			if spend < amountUnits {
				spend = amountUnits
			}
			totalSent += spend
			peer := strings.TrimSpace(toAddr)
			pa := peers[peer]
			if pa == nil {
				pa = &peerAgg{}
				peers[peer] = pa
			}
			pa.sentUnits += spend
			pa.txCount++
			if appliedAt > pa.lastUnix {
				pa.lastUnix = appliedAt
			}
			if len(recent) < recentLimit {
				recent = append(recent, WalletTransferEvent{
					TxHash:       txHash,
					Direction:    "out",
					Counterparty: peer,
					AmountHMC:    UnitsToHMC(amountUnits),
					AmountUnits:  amountUnits,
					FeeHMC:       UnitsToHMC(feeUnits),
					AppliedUnix:  appliedAt,
					Memo:         memoStr,
				})
			}
		}
	}
	if err := rows.Err(); err != nil {
		return WalletActivitySummary{}, err
	}

	counterparties := make([]WalletCounterpartyRow, 0, len(peers))
	for peer, pa := range peers {
		recv := UnitsToHMC(pa.recvUnits)
		sent := UnitsToHMC(pa.sentUnits)
		counterparties = append(counterparties, WalletCounterpartyRow{
			Peer:        peer,
			ReceivedHMC: recv,
			SentHMC:     sent,
			NetHMC:      recv - sent,
			TxCount:     pa.txCount,
			LastUnix:    pa.lastUnix,
		})
	}
	sort.Slice(counterparties, func(i, j int) bool {
		ai := counterparties[i].ReceivedHMC + counterparties[i].SentHMC
		aj := counterparties[j].ReceivedHMC + counterparties[j].SentHMC
		if ai != aj {
			return ai > aj
		}
		return counterparties[i].LastUnix > counterparties[j].LastUnix
	})

	return WalletActivitySummary{
		Address:          addr,
		WindowHours:      windowHours,
		NowUnix:          nowUnix,
		TotalReceivedHMC: UnitsToHMC(totalRecv),
		TotalSentHMC:     UnitsToHMC(totalSent),
		TotalNetHMC:      UnitsToHMC(totalRecv) - UnitsToHMC(totalSent),
		TxCountWindow:    txWindow,
		Counterparties:   counterparties,
		Recent:           recent,
	}, nil
}

// RejectStaleLocalPending marks pending transfers from addr whose nonce does not match the
// authoritative next_nonce (desktop followers must not show local-fork ghost txs).
func (s *Service) RejectStaleLocalPending(ctx context.Context, from string, authoritativeNonce uint64) (int64, error) {
	if err := CheckSQLiteBindUint64(authoritativeNonce); err != nil {
		return 0, err
	}
	from = strings.TrimSpace(from)
	if from == "" {
		return 0, nil
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE tx_pool SET status='rejected', reject_code='stale_local_fork'
		 WHERE from_address=? AND status='pending' AND nonce != ?`,
		from, authoritativeNonce,
	)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *Service) TransferPool(ctx context.Context, limit int) ([]TransferStatusRow, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT tx_hash, status, from_address, to_address, amount_units, fee_units, nonce, reject_code, tx_json
		 FROM tx_pool WHERE status = 'pending'
		 ORDER BY fee_units DESC, received_at ASC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TransferStatusRow
	for rows.Next() {
		var r TransferStatusRow
		var txJSON string
		if err := rows.Scan(&r.TxHash, &r.Status, &r.From, &r.To, &r.AmountUnits, &r.FeeUnits, &r.Nonce, &r.RejectCode, &txJSON); err != nil {
			return nil, err
		}
		r.Memo = memoFromTransferTxJSON(txJSON)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) TransferTxByHash(ctx context.Context, txHash string) (TransferStatusRow, bool, error) {
	var r TransferStatusRow
	var txJSON string
	err := s.db.QueryRowContext(ctx,
		`SELECT tx_hash, status, block_index, block_hash, reject_code, from_address, to_address, amount_units, fee_units, nonce, tx_json
		 FROM tx_history WHERE tx_hash = ?`, strings.TrimSpace(txHash)).
		Scan(&r.TxHash, &r.Status, &r.BlockIndex, &r.BlockHash, &r.RejectCode, &r.From, &r.To, &r.AmountUnits, &r.FeeUnits, &r.Nonce, &txJSON)
	if err == nil {
		r.Memo = memoFromTransferTxJSON(txJSON)
		return r, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return TransferStatusRow{}, false, err
	}
	err = s.db.QueryRowContext(ctx,
		`SELECT tx_hash, status, from_address, to_address, amount_units, fee_units, nonce, reject_code, tx_json
		 FROM tx_pool WHERE tx_hash = ?`, strings.TrimSpace(txHash)).
		Scan(&r.TxHash, &r.Status, &r.From, &r.To, &r.AmountUnits, &r.FeeUnits, &r.Nonce, &r.RejectCode, &txJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return TransferStatusRow{}, false, nil
	}
	if err != nil {
		return TransferStatusRow{}, false, err
	}
	r.Memo = memoFromTransferTxJSON(txJSON)
	return r, true, nil
}

// TransfersByFromNonce returns every transfer that used (from, nonce): history rows (included or
// rejected) and pending pool rows. The worker settler uses it to resolve a payout intent stranded
// without a tx_hash: the payer nonce tells which slot the send could have taken.
func (s *Service) TransfersByFromNonce(ctx context.Context, from string, nonce uint64) ([]TransferStatusRow, error) {
	from = strings.TrimSpace(from)
	if err := CheckSQLiteBindUint64(nonce); err != nil {
		return nil, err
	}
	var out []TransferStatusRow
	rows, err := s.db.QueryContext(ctx,
		`SELECT tx_hash, status, block_index, block_hash, reject_code, from_address, to_address, amount_units, fee_units, nonce, tx_json
		 FROM tx_history WHERE from_address = ? AND nonce = ? LIMIT 16`, from, nonce)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var r TransferStatusRow
		var txJSON string
		if err := rows.Scan(&r.TxHash, &r.Status, &r.BlockIndex, &r.BlockHash, &r.RejectCode, &r.From, &r.To, &r.AmountUnits, &r.FeeUnits, &r.Nonce, &txJSON); err != nil {
			_ = rows.Close()
			return nil, err
		}
		r.Memo = memoFromTransferTxJSON(txJSON)
		out = append(out, r)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	rows, err = s.db.QueryContext(ctx,
		`SELECT tx_hash, status, from_address, to_address, amount_units, fee_units, nonce, reject_code, tx_json
		 FROM tx_pool WHERE from_address = ? AND nonce = ? AND status = 'pending' LIMIT 16`, from, nonce)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r TransferStatusRow
		var txJSON string
		if err := rows.Scan(&r.TxHash, &r.Status, &r.From, &r.To, &r.AmountUnits, &r.FeeUnits, &r.Nonce, &r.RejectCode, &txJSON); err != nil {
			return nil, err
		}
		r.Memo = memoFromTransferTxJSON(txJSON)
		out = append(out, r)
	}
	return out, rows.Err()
}

type pendingTransfer struct {
	hash       string
	tx         TransferTx
	receivedAt int64
}

func (s *Service) loadPendingTransfers(ctx context.Context, limit int) ([]pendingTransfer, error) {
	if limit <= 0 {
		limit = DefaultTransferMaxBatch
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT tx_hash, tx_json, received_at FROM tx_pool WHERE status='pending' ORDER BY fee_units DESC, received_at ASC LIMIT ?`,
		limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]pendingTransfer, 0, limit)
	for rows.Next() {
		var h, raw string
		var recv int64
		if err := rows.Scan(&h, &raw, &recv); err != nil {
			return nil, err
		}
		var tx TransferTx
		if err := json.Unmarshal([]byte(raw), &tx); err != nil {
			continue
		}
		out = append(out, pendingTransfer{hash: h, tx: tx, receivedAt: recv})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].tx.From == out[j].tx.From && out[i].tx.Nonce != out[j].tx.Nonce {
			return out[i].tx.Nonce < out[j].tx.Nonce
		}
		if out[i].tx.FeeUnits != out[j].tx.FeeUnits {
			return out[i].tx.FeeUnits > out[j].tx.FeeUnits
		}
		return out[i].receivedAt < out[j].receivedAt
	})
	return out, nil
}

// loadPendingTransfersForProducer drops local-reservation spends before packing a
// committed set. Apply paths keep using the unfiltered pool so every node reaches
// the same include/reject result from canonical balances.
func (s *Service) loadPendingTransfersForProducer(ctx context.Context, limit int) ([]pendingTransfer, error) {
	if limit <= 0 {
		limit = DefaultTransferMaxBatch
	}
	pool, err := s.loadPendingTransfers(ctx, 1<<20)
	if err != nil {
		return nil, err
	}
	filtered := make([]pendingTransfer, 0, len(pool))
	blockedFrom := map[string]uint64{}
	for _, item := range pool {
		if minBlocked, ok := blockedFrom[item.tx.From]; ok && item.tx.Nonce >= minBlocked {
			continue
		}
		var bal uint64
		if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(balance_units,0) FROM accounts WHERE address=?`, item.tx.From).Scan(&bal); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		blocked, err := s.escrowReservationBlocksSpend(ctx, "hmc", item.tx.From, bal, item.tx.AmountUnits+item.tx.FeeUnits)
		if err != nil {
			return nil, err
		}
		if blocked {
			blockedFrom[item.tx.From] = item.tx.Nonce
			continue
		}
		filtered = append(filtered, item)
		if len(filtered) >= limit {
			break
		}
	}
	return filtered, nil
}

// hmcApplyBypassValidate is a test seam. Production leaves it false so
// validateTransferTx still rejects From==To. Tests set it to prove the
// applier itself does not mint when a self-send reaches the balance write.
var hmcApplyBypassValidate bool

func (s *Service) applyPendingTransfers(ctx context.Context, txq queryRowExecContext, blockIndex uint64, blockHash string, asOf int64) error {
	pool, err := s.loadPendingTransfers(ctx, DefaultTransferMaxBatch)
	if err != nil {
		return err
	}
	var walletAddr string
	if err := txq.QueryRowContext(ctx, `SELECT address FROM wallet WHERE id = 1`).Scan(&walletAddr); err != nil {
		return err
	}
	devAddr := DevFeeAddress
	shadow := TxSetShadowEnabled()
	var shadowApplied []pendingTransfer
	for _, item := range pool {
		applied, err := s.applyTransferItem(ctx, txq, blockIndex, blockHash, item, walletAddr, devAddr, asOf)
		if err != nil {
			return err
		}
		if applied && shadow {
			shadowApplied = append(shadowApplied, item)
		}
	}
	if shadow {
		// Observation only: a shadow-table write must never roll back a real block.
		_ = s.recordTxSetShadow(ctx, txq, blockIndex, blockHash, shadowApplied)
	}
	return nil
}

// applyTransferItem validates and applies one transfer inside a block's DB transaction. It returns
// applied=true if the transfer was included; applied=false if it was rejected (recorded rejected
// and removed from the pool) or left pending for a later block (transient internal error). It is
// shared by the local-mempool path (applyPendingTransfers, below the tx-set activation height) and
// the committed-set path (applyCommittedBlockTxs, at/above it), so both apply byte-identical
// per-tx effects. The verdict is a deterministic function of prior state + the tx, so every node
// reaches the same include/reject result.
func (s *Service) applyTransferItem(ctx context.Context, txq queryRowExecContext, blockIndex uint64, blockHash string, item pendingTransfer, walletAddr, devAddr string, asOf int64) (bool, error) {
	code := ""
	if !hmcApplyBypassValidate {
		code, _ = s.validateTransferTx(ctx, item.tx, txq, asOf)
	}
	if code == "" {
		code, _ = checkTxChainID(blockIndex, item.tx.ChainID)
	}
	if code == "" {
		code, _ = checkSpendRulesQ(ctx, txq, blockIndex, item.tx.From, item.tx.To, item.tx.PubKeyEd25519)
	}
	if code == "internal_error" {
		// A transient DB error is not a verdict on the tx: leave it pending for the next block.
		return false, nil
	}
	if code != "" {
		if _, err := txq.ExecContext(ctx, `UPDATE tx_pool SET status='rejected', reject_code=? WHERE tx_hash=?`, code, item.hash); err != nil {
			return false, err
		}
		if _, err := txq.ExecContext(ctx,
			`INSERT INTO tx_history (tx_hash, tx_json, from_address, to_address, nonce, fee_units, amount_units, status, block_index, block_hash, applied_at, reject_code)
			 VALUES (?, ?, ?, ?, ?, ?, ?, 'rejected', -1, '', ?, ?)
			 ON CONFLICT(tx_hash) DO NOTHING`,
			item.hash, mustJSON(item.tx), item.tx.From, item.tx.To, item.tx.Nonce, item.tx.FeeUnits, item.tx.AmountUnits, time.Now().Unix(), code); err != nil {
			return false, err
		}
		if _, err := txq.ExecContext(ctx, `DELETE FROM tx_pool WHERE tx_hash=?`, item.hash); err != nil {
			return false, err
		}
		return false, nil
	}
	var fromBal, fromNonce uint64
	if err := txq.QueryRowContext(ctx, `SELECT balance_units, next_nonce FROM accounts WHERE address=?`, item.tx.From).Scan(&fromBal, &fromNonce); err != nil {
		return false, err
	}
	total := item.tx.AmountUnits + item.tx.FeeUnits
	fromBal -= total
	fromNonce++
	burnFeeUnits := uint64(float64(item.tx.FeeUnits) * NetworkFeeBurnShare)
	devFeeUnits := item.tx.FeeUnits - burnFeeUnits
	if _, err := txq.ExecContext(ctx, `UPDATE accounts SET balance_units=?, next_nonce=?, updated_at=strftime('%s','now') WHERE address=?`, fromBal, fromNonce, item.tx.From); err != nil {
		return false, err
	}
	// Credit via SQL arithmetic (not a pre-debit Go read): if From==To somehow
	// slipped past validation, a precomputed UPSERT would mint HMC. Skip the
	// recipient write entirely on self-send so the debit alone remains
	// (same hardening as the SUP/HMS appliers).
	if item.tx.From != item.tx.To {
		if _, err := txq.ExecContext(ctx,
			`INSERT INTO accounts (address, balance_units, next_nonce, updated_at)
			 VALUES (?, ?, 0, strftime('%s','now'))
			 ON CONFLICT(address) DO UPDATE SET balance_units=accounts.balance_units + excluded.balance_units, updated_at=excluded.updated_at`,
			item.tx.To, item.tx.AmountUnits); err != nil {
			return false, err
		}
	}
	if devFeeUnits > 0 {
		if _, err := txq.ExecContext(ctx,
			`INSERT INTO accounts (address, balance_units, next_nonce, updated_at) VALUES (?, ?, 0, strftime('%s','now'))
			 ON CONFLICT(address) DO UPDATE SET balance_units=accounts.balance_units + excluded.balance_units, updated_at=excluded.updated_at`,
			devAddr, devFeeUnits); err != nil {
			return false, err
		}
		if devAddr == walletAddr {
			if _, err := txq.ExecContext(ctx, `UPDATE wallet SET balance_units = balance_units + ?, balance_hmc = (balance_units + ?) / ? WHERE id = 1`, devFeeUnits, devFeeUnits, float64(UnitsPerHMC)); err != nil {
				return false, err
			}
		}
	}
	if burnFeeUnits > 0 {
		mintedUnits, burnedUnits, err := s.econTotalsUnits(ctx, txq)
		if err != nil {
			return false, err
		}
		if err := s.upsertMetaUint(ctx, txq, metaTotalBurnedUnits, burnedUnits+burnFeeUnits); err != nil {
			return false, err
		}
		if err := s.upsertMetaFloat(ctx, txq, metaTotalBurnedHMC, UnitsToHMC(burnedUnits+burnFeeUnits)); err != nil {
			return false, err
		}
		if err := s.upsertMetaFloat(ctx, txq, metaTotalMintedHMC, UnitsToHMC(mintedUnits)); err != nil {
			return false, err
		}
	}
	// V2-H2: keep primary wallet row live with accounts for order escrow gates.
	if item.tx.From == walletAddr || item.tx.To == walletAddr || (devFeeUnits > 0 && devAddr == walletAddr) {
		var au uint64
		if err := txq.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address=?`, walletAddr).Scan(&au); err != nil {
			return false, err
		}
		if _, err := txq.ExecContext(ctx,
			`UPDATE wallet SET balance_units=?, balance_hmc=? WHERE id=1`,
			au, UnitsToHMC(au)); err != nil {
			return false, err
		}
	}
	if _, err := txq.ExecContext(ctx,
		`INSERT INTO tx_history (tx_hash, tx_json, from_address, to_address, nonce, fee_units, amount_units, status, block_index, block_hash, applied_at, reject_code)
		 VALUES (?, ?, ?, ?, ?, ?, ?, 'included', ?, ?, ?, '')
		 ON CONFLICT(tx_hash) DO UPDATE SET status='included', block_index=excluded.block_index,
		   block_hash=excluded.block_hash, applied_at=excluded.applied_at, reject_code=''`,
		item.hash, mustJSON(item.tx), item.tx.From, item.tx.To, item.tx.Nonce, item.tx.FeeUnits, item.tx.AmountUnits, blockIndex, blockHash, time.Now().Unix()); err != nil {
		return false, err
	}
	if err := bindPubKeyQ(ctx, txq, item.tx.From, item.tx.PubKeyEd25519, blockIndex, PubKeyBindSourceHMC); err != nil {
		return false, err
	}
	if _, err := txq.ExecContext(ctx, `DELETE FROM tx_pool WHERE tx_hash=?`, item.hash); err != nil {
		return false, err
	}
	return true, nil
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
