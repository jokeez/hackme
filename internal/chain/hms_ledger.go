package chain

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	metaHMSMaxSupplyUnits      = "hms_max_supply_units"
	metaHMSTotalMintedUnits    = "hms_total_minted_units"
	metaHMSTotalBurnedUnits    = "hms_total_burned_units"
	metaHMSGenesisUnix         = "hms_genesis_unix"
	metaHMSMintEnabled         = "hms_mint_enabled"
	DefaultHMSTransferMinFee   = uint64(1000)
	DefaultHMSTransferMaxBatch = 128
)

// HmsTransferTx moves HMS on the parallel ledger (HMC- address format).
type HmsTransferTx struct {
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

type HmsAddressState struct {
	Address         string  `json:"address"`
	BalanceHMSUnits uint64  `json:"balance_hms_units"`
	BalanceHMS      float64 `json:"balance_hms"`
	HMSNextNonce    uint64  `json:"hms_next_nonce"`
}

type HMSEconomics struct {
	MaxSupplyHMS      float64 `json:"max_supply_hms"`
	TotalMintedHMS    float64 `json:"total_minted_hms"`
	TotalBurnedHMS    float64 `json:"total_burned_hms"`
	RemainingHMS      float64 `json:"remaining_hms"`
	CirculatingHMS    float64 `json:"circulating_hms"`
	GenesisUnix       int64   `json:"genesis_unix,omitempty"`
	MintEnabled       bool    `json:"mint_enabled"`
	OnChainSettleLive bool    `json:"on_chain_settle_live"`
	// LaneEnabled is the ops switch for a public HMS host (HACKME_HMS_LANE_ENABLED).
	// Ledger mint can be ready while the lane stays prelaunch.
	LaneEnabled        bool    `json:"lane_enabled"`
	Prelaunch          bool    `json:"prelaunch"`
	TreasuryAddress    string  `json:"treasury_address,omitempty"`
	FeeBurnShare       float64 `json:"fee_burn_share"`
	FeeTreasuryShare   float64 `json:"fee_treasury_share"`
	TreasuryGenesisPct float64 `json:"treasury_genesis_float_pct"`
}

func hmsLaneEnabledFromEnv() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_HMS_LANE_ENABLED")))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

// HMSLaneEnabled is the public ops switch for a dedicated HMS host.
func HMSLaneEnabled() bool { return hmsLaneEnabledFromEnv() }

func HMSToUnits(v float64) uint64 { return HMCToUnits(v) }
func UnitsToHMS(v uint64) float64 { return UnitsToHMC(v) }

func hmsMintEnabledFromEnv() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_HMS_MINT_ENABLED")))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

func (tx HmsTransferTx) canonicalBytes() ([]byte, error) {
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
		Memo:          strings.TrimSpace(tx.Memo),
		PubKeyEd25519: strings.TrimSpace(tx.PubKeyEd25519),
		ChainID:       strings.TrimSpace(tx.ChainID),
	}
	return json.Marshal(wire)
}

func (tx HmsTransferTx) HashHex() (string, error) {
	b, err := tx.canonicalBytes()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// CanonicalBytes is the ed25519 signing payload for HMS transfers.
func (tx HmsTransferTx) CanonicalBytes() ([]byte, error) {
	return tx.canonicalBytes()
}

func ValidateHmsTransferShape(tx HmsTransferTx) (code, msg string) {
	if tx.TxType != "transfer_hms_v1" {
		return "invalid_tx_type", "tx_type must be transfer_hms_v1"
	}
	from := strings.TrimSpace(tx.From)
	to := strings.TrimSpace(tx.To)
	if from == "" || to == "" || !IsValidAddress(from) || !IsValidAddress(to) {
		return "invalid_address", "from/to must be HMC- + 16 or 64 lowercase hex"
	}
	// The signing payload and the checks above trim addresses, but settlement
	// credits the raw tx strings: a padded recipient would settle into an account
	// row no address lookup can find, stranding the funds. Reject instead.
	if tx.From != from || tx.To != to {
		return "invalid_address", "from/to must not contain surrounding whitespace"
	}
	// Parity with the HMC lane and the report #30 SUP fix: self-sends are rejected.
	// Without this, the recipient UPSERT in applyPendingHmsTransfers would clobber
	// the sender debit and mint HMS.
	if from == to {
		return "invalid_address", "from/to must differ"
	}
	if tx.AmountUnits == 0 {
		return "invalid_amount", "amount_units must be > 0"
	}
	if tx.FeeUnits < DefaultHMSTransferMinFee {
		return "fee_too_low", fmt.Sprintf("fee_units must be >= %d", DefaultHMSTransferMinFee)
	}
	if !FitsSQLiteBindUint64(tx.Nonce) || !FitsSQLiteBindUint64(tx.AmountUnits) || !FitsSQLiteBindUint64(tx.FeeUnits) {
		return "invalid_amount", "nonce/amount/fee out of supported range"
	}
	if len(tx.Memo) > maxTransferMemoBytes {
		return "memo_too_long", "memo must be <= 256 bytes"
	}
	return "", ""
}

func (s *Service) hmsTreasuryAddress(ctx context.Context, q queryRowContext) (string, error) {
	var v string
	err := q.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, metaHMSTreasuryAddress).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) || strings.TrimSpace(v) == "" {
		return "", fmt.Errorf("HMS treasury not configured — run hms genesis with treasury_address")
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(v), nil
}

func (s *Service) hmsMaxSupplyUnits(ctx context.Context, q queryRowExecContext) (uint64, error) {
	return s.metaUint(ctx, q, metaHMSMaxSupplyUnits, HMSToUnits(MaxSupplyHMS))
}

func (s *Service) hmsTotalMintedUnits(ctx context.Context, q queryRowExecContext) (uint64, error) {
	return s.metaUint(ctx, q, metaHMSTotalMintedUnits, 0)
}

func (s *Service) hmsTotalBurnedUnits(ctx context.Context, q queryRowExecContext) (uint64, error) {
	return s.metaUint(ctx, q, metaHMSTotalBurnedUnits, 0)
}

func (s *Service) HMSEconomics(ctx context.Context) (HMSEconomics, error) {
	maxU, err := s.hmsMaxSupplyUnits(ctx, s.db)
	if err != nil {
		return HMSEconomics{}, err
	}
	mintedU, err := s.hmsTotalMintedUnits(ctx, s.db)
	if err != nil {
		return HMSEconomics{}, err
	}
	burnedU, err := s.hmsTotalBurnedUnits(ctx, s.db)
	if err != nil {
		return HMSEconomics{}, err
	}
	var genesis int64
	var genesisStr string
	if err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, metaHMSGenesisUnix).Scan(&genesisStr); err == nil {
		genesis, _ = strconv.ParseInt(strings.TrimSpace(genesisStr), 10, 64)
	}
	mintMeta := ""
	_ = s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, metaHMSMintEnabled).Scan(&mintMeta)
	mintOn := strings.TrimSpace(mintMeta) == "1" || hmsMintEnabledFromEnv()
	remain := uint64(0)
	if mintedU < maxU {
		remain = maxU - mintedU
	}
	treasury := ""
	if t, err := s.hmsTreasuryAddress(ctx, s.db); err == nil {
		treasury = t
	}
	circ := mintedU
	if burnedU < circ {
		circ -= burnedU
	} else {
		circ = 0
	}
	laneOn := hmsLaneEnabledFromEnv()
	return HMSEconomics{
		MaxSupplyHMS:       UnitsToHMS(maxU),
		TotalMintedHMS:     UnitsToHMS(mintedU),
		TotalBurnedHMS:     UnitsToHMS(burnedU),
		RemainingHMS:       UnitsToHMS(remain),
		CirculatingHMS:     UnitsToHMS(circ),
		GenesisUnix:        genesis,
		MintEnabled:        mintOn,
		OnChainSettleLive:  mintOn && treasury != "",
		LaneEnabled:        laneOn,
		Prelaunch:          !laneOn,
		TreasuryAddress:    treasury,
		FeeBurnShare:       HMSNetworkFeeBurnShare,
		FeeTreasuryShare:   HMSNetworkFeeTreasuryShare,
		TreasuryGenesisPct: HMSTreasuryGenesisFloatPct,
	}, nil
}

// InitHMSGenesis pins supply cap, treasury address, enables mint, and credits genesis float to treasury.
// One-shot: once hms_genesis_unix is set, a later call is refused. Treasury is not
// re-pinned, and the float is added to any pre-existing HMS balance (not overwritten).
func (s *Service) InitHMSGenesis(ctx context.Context, treasuryAddress string) error {
	treasuryAddress = strings.TrimSpace(treasuryAddress)
	if treasuryAddress == "" {
		treasuryAddress = strings.TrimSpace(os.Getenv("HMS_TREASURY_ADDRESS"))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var existingGenesis string
	genErr := tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, metaHMSGenesisUnix).Scan(&existingGenesis)
	if genErr != nil && !errors.Is(genErr, sql.ErrNoRows) {
		return genErr
	}
	if genErr == nil && strings.TrimSpace(existingGenesis) != "" {
		return ErrGenesisAlreadyInitialized
	}
	if err := validateHMSTreasuryAddress(treasuryAddress); err != nil {
		return err
	}

	maxU := HMSToUnits(MaxSupplyHMS)
	genesisFloatU := uint64(float64(maxU) * HMSTreasuryGenesisFloatPct)
	now := time.Now().Unix()
	if err := s.upsertMetaUint(ctx, tx, metaHMSMaxSupplyUnits, maxU); err != nil {
		return err
	}
	if err := s.upsertMeta(ctx, tx, metaHMSTreasuryAddress, treasuryAddress); err != nil {
		return err
	}
	mintedU, err := s.hmsTotalMintedUnits(ctx, tx)
	if err != nil {
		return err
	}
	if err := s.upsertMetaUint(ctx, tx, metaHMSTotalMintedUnits, mintedU+genesisFloatU); err != nil {
		return err
	}
	var burnedExists string
	burnErr := tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, metaHMSTotalBurnedUnits).Scan(&burnedExists)
	if errors.Is(burnErr, sql.ErrNoRows) || strings.TrimSpace(burnedExists) == "" {
		if err := s.upsertMetaUint(ctx, tx, metaHMSTotalBurnedUnits, 0); err != nil {
			return err
		}
	} else if burnErr != nil {
		return burnErr
	}
	if genesisFloatU > 0 {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO accounts (address, balance_units, balance_hms_units, next_nonce, hms_next_nonce, updated_at)
			 VALUES (?, 0, ?, 0, 0, strftime('%s','now'))
			 ON CONFLICT(address) DO UPDATE SET
			   balance_hms_units=COALESCE(accounts.balance_hms_units,0)+excluded.balance_hms_units,
			   updated_at=excluded.updated_at`,
			treasuryAddress, genesisFloatU); err != nil {
			return err
		}
		mintRow := map[string]any{"op": "hms_genesis_float", "to": treasuryAddress, "amount_units": genesisFloatU, "ts": now}
		raw, _ := json.Marshal(mintRow)
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO hms_tx_history (tx_hash, tx_json, from_address, to_address, nonce, fee_units, amount_units, status, block_index, block_hash, applied_at, reject_code)
			 VALUES (?, ?, '', ?, 0, 0, ?, 'included', 0, 'genesis', ?, '')`,
			fmt.Sprintf("hms-genesis-float-%d", now), string(raw), treasuryAddress, genesisFloatU, now); err != nil {
			return err
		}
	}
	if err := s.upsertMeta(ctx, tx, metaHMSGenesisUnix, strconv.FormatInt(now, 10)); err != nil {
		return err
	}
	if err := s.upsertMeta(ctx, tx, metaHMSMintEnabled, "1"); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) HmsAddressState(ctx context.Context, address string) (HmsAddressState, error) {
	addr := strings.TrimSpace(address)
	var bal, nonce uint64
	err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(balance_hms_units,0), COALESCE(hms_next_nonce,0) FROM accounts WHERE address=?`, addr).
		Scan(&bal, &nonce)
	if errors.Is(err, sql.ErrNoRows) {
		return HmsAddressState{Address: addr}, nil
	}
	if err != nil {
		return HmsAddressState{}, err
	}
	return HmsAddressState{
		Address:         addr,
		BalanceHMSUnits: bal,
		BalanceHMS:      UnitsToHMS(bal),
		HMSNextNonce:    nonce,
	}, nil
}

const metaHMSMintIdemPrefix = "mint_idem:hms:"

// MintHMS credits HMS from emission cap (coordinator settlement / admin).
// Memo is required: retries with the same (to, amount, memo) are no-ops.
func (s *Service) MintHMS(ctx context.Context, to string, amountUnits uint64, memo string) (string, error) {
	if amountUnits == 0 {
		return "invalid_amount", errors.New("amount_units must be > 0")
	}
	if !FitsSQLiteBindUint64(amountUnits) {
		return "invalid_amount", errors.New("amount_units out of supported range")
	}
	to = strings.TrimSpace(to)
	memo = strings.TrimSpace(memo)
	if memo == "" {
		return "memo_required", errors.New("memo required for mint idempotency")
	}
	if !IsValidAddress(to) {
		return "invalid_address", errors.New("to must be HMC- + 16 or 64 lowercase hex")
	}
	// At/above the economy activation height the admin path no longer mints directly: it only hands
	// a candidate to the block, and the producer's committed set + applyHmsMintV1 do the issuance
	// deterministically (cap + body idempotency checked there). Below the height, mint synchronously.
	if EconomyInBlockActiveForIndex(s.FeeEraTipHeight(ctx) + 1) {
		if _, err := s.SubmitHmsMintV1(ctx, to, amountUnits, memo); err != nil {
			return "hms_mint_enqueue_failed", err
		}
		return "", nil
	}
	s.mu.Lock()
	// Recheck under the lock: block production holds s.mu while it advances the tip, so the height
	// cannot cross between the pre-lock check and here. Without this, an admin mint racing the
	// activation block could credit synchronously (out-of-band) after the height is active.
	if EconomyInBlockActiveForIndex(s.FeeEraTipHeight(ctx) + 1) {
		s.mu.Unlock()
		if _, err := s.SubmitHmsMintV1(ctx, to, amountUnits, memo); err != nil {
			return "hms_mint_enqueue_failed", err
		}
		return "", nil
	}
	defer s.mu.Unlock()
	ec, _ := s.HMSEconomics(ctx)
	if !ec.MintEnabled && !hmsMintEnabledFromEnv() {
		return "hms_mint_disabled", errors.New("HMS mint not enabled — run hms_genesis_init.sh")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "internal_error", err
	}
	defer func() { _ = tx.Rollback() }()
	idemKey := mintIdempotencyMetaKey(metaHMSMintIdemPrefix, to, amountUnits, memo)
	txHash := fmt.Sprintf("mint-hms-%d-%s", time.Now().UnixNano(), to)
	if idemKey != "" {
		txHash = "hms-" + idemKey // UNIQUE(tx_hash) closes concurrent double-mint races
		var existing string
		err := tx.QueryRowContext(ctx, `SELECT tx_hash FROM hms_tx_history WHERE tx_hash=?`, txHash).Scan(&existing)
		if err == nil {
			return "", nil // idempotent replay
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "internal_error", err
		}
		var prev string
		err = tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, idemKey).Scan(&prev)
		if err == nil && strings.TrimSpace(prev) != "" {
			return "", nil // idempotent replay
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "internal_error", err
		}
	}
	maxU, err := s.hmsMaxSupplyUnits(ctx, tx)
	if err != nil {
		return "internal_error", err
	}
	mintedU, err := s.hmsTotalMintedUnits(ctx, tx)
	if err != nil {
		return "internal_error", err
	}
	if mintedU+amountUnits > maxU {
		return "hms_supply_cap", errors.New("HMS max supply exceeded")
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO accounts (address, balance_units, balance_hms_units, next_nonce, hms_next_nonce, updated_at)
		 VALUES (?, 0, ?, 0, 0, strftime('%s','now'))
		 ON CONFLICT(address) DO UPDATE SET balance_hms_units=accounts.balance_hms_units+excluded.balance_hms_units, updated_at=excluded.updated_at`,
		to, amountUnits); err != nil {
		return "internal_error", err
	}
	if err := s.upsertMetaUint(ctx, tx, metaHMSTotalMintedUnits, mintedU+amountUnits); err != nil {
		return "internal_error", err
	}
	mintRow := map[string]any{"op": "mint_hms", "to": to, "amount_units": amountUnits, "memo": memo, "ts": time.Now().Unix()}
	raw, _ := json.Marshal(mintRow)
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO hms_tx_history (tx_hash, tx_json, from_address, to_address, nonce, fee_units, amount_units, status, block_index, block_hash, applied_at, reject_code)
		 VALUES (?, ?, '', ?, 0, 0, ?, 'included', 0, 'mint', ?, '')`,
		txHash, string(raw), to, amountUnits, time.Now().Unix()); err != nil {
		if idemKey != "" && strings.Contains(strings.ToLower(err.Error()), "unique") {
			return "", nil // concurrent idempotent winner
		}
		return "internal_error", err
	}
	if idemKey != "" {
		if err := s.upsertMeta(ctx, tx, idemKey, string(raw)); err != nil {
			return "internal_error", err
		}
	}
	if err := tx.Commit(); err != nil {
		return "internal_error", err
	}
	return "", nil
}

// BurnHMSForService debits HMS and increments burned supply counter.
func (s *Service) BurnHMSForService(ctx context.Context, from string, amountUnits uint64, memo string) (string, error) {
	if s.serviceBurnGatedAboveHeight(ctx) {
		return "hms_burn_in_block_required", ErrServiceBurnInBlockRequired
	}
	if amountUnits == 0 {
		return "invalid_amount", errors.New("amount_units must be > 0")
	}
	from = strings.TrimSpace(from)
	if !strings.HasPrefix(from, "HMC-") {
		return "invalid_address", errors.New("invalid address")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Recheck the gate under the lock (see BurnSUPForService): no synchronous burn past activation.
	if s.serviceBurnGatedAboveHeight(ctx) {
		return "hms_burn_in_block_required", ErrServiceBurnInBlockRequired
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "internal_error", err
	}
	defer func() { _ = tx.Rollback() }()
	var bal uint64
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(balance_hms_units,0) FROM accounts WHERE address=?`, from).Scan(&bal)
	if errors.Is(err, sql.ErrNoRows) || bal < amountUnits {
		return "insufficient_hms_balance", errors.New("insufficient HMS balance")
	}
	if err != nil {
		return "internal_error", err
	}
	newBal := bal - amountUnits
	if _, err := tx.ExecContext(ctx,
		`UPDATE accounts SET balance_hms_units=?, updated_at=strftime('%s','now') WHERE address=?`,
		newBal, from); err != nil {
		return "internal_error", err
	}
	burnedU, err := s.hmsTotalBurnedUnits(ctx, tx)
	if err != nil {
		return "internal_error", err
	}
	if err := s.upsertMetaUint(ctx, tx, metaHMSTotalBurnedUnits, burnedU+amountUnits); err != nil {
		return "internal_error", err
	}
	burnRow := map[string]any{"op": "burn_hms", "from": from, "amount_units": amountUnits, "memo": strings.TrimSpace(memo), "ts": time.Now().Unix()}
	raw, _ := json.Marshal(burnRow)
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO hms_tx_history (tx_hash, tx_json, from_address, to_address, nonce, fee_units, amount_units, status, block_index, block_hash, applied_at, reject_code)
		 VALUES (?, ?, ?, '', 0, 0, ?, 'included', 0, 'burn', ?, '')`,
		fmt.Sprintf("burn-hms-%d-%s", time.Now().UnixNano(), from), string(raw), from, amountUnits, time.Now().Unix()); err != nil {
		return "internal_error", err
	}
	if err := tx.Commit(); err != nil {
		return "internal_error", err
	}
	return "", nil
}

func (s *Service) validateHmsTransferTx(ctx context.Context, tx HmsTransferTx, q queryRowExecContext, asOf int64) (string, string) {
	if code, msg := ValidateHmsTransferShape(tx); code != "" {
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
	if code, msg := transferTimestampWindow(tx.TimestampUnix, asOf); code != "" {
		return code, msg
	}
	var bal, nonce uint64
	err = q.QueryRowContext(ctx, `SELECT COALESCE(balance_hms_units,0), COALESCE(hms_next_nonce,0) FROM accounts WHERE address=?`, tx.From).
		Scan(&bal, &nonce)
	if errors.Is(err, sql.ErrNoRows) {
		return "unknown_from", "from account not found"
	}
	if err != nil {
		return "internal_error", err.Error()
	}
	if tx.Nonce != nonce {
		return "invalid_nonce", "nonce mismatch"
	}
	total := tx.AmountUnits + tx.FeeUnits
	if total < tx.AmountUnits || bal < total {
		return "insufficient_hms_balance", "insufficient HMS balance"
	}
	return "", ""
}

func (s *Service) SubmitHmsTransferTx(ctx context.Context, tx HmsTransferTx) (string, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	code, msg := s.validateHmsTransferTx(ctx, tx, s.db, time.Now().Unix())
	if code == "" {
		code, msg = s.checkTxChainIDNextQ(ctx, s.db, tx.ChainID)
	}
	if code == "" {
		code, msg = s.checkSpendRulesNextQ(ctx, s.db, tx.From, tx.To, tx.PubKeyEd25519)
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
	if err := s.db.QueryRowContext(ctx, `SELECT 1 FROM hms_tx_history WHERE tx_hash=? LIMIT 1`, txHash).Scan(&seenHist); err == nil {
		return "", "duplicate_or_replay", errors.New("tx already processed")
	} else if !errors.Is(err, sql.ErrNoRows) {
		return "", "internal_error", err
	}
	var existing string
	err = s.db.QueryRowContext(ctx,
		`SELECT tx_hash FROM hms_tx_pool WHERE from_address=? AND nonce=? AND status='pending' LIMIT 1`,
		tx.From, tx.Nonce).Scan(&existing)
	if err == nil {
		if strings.TrimSpace(existing) == txHash {
			return "", "duplicate_or_replay", errors.New("duplicate tx")
		}
		return "", "pending_nonce_conflict", errors.New("pending hms tx with same nonce")
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", "internal_error", err
	}
	raw, _ := json.Marshal(tx)
	if transferEnvelopeTooLarge(BlockTxHmsTransfer, raw) {
		return "", "tx_too_large", errors.New("encoded HMS transfer exceeds the block envelope cap")
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO hms_tx_pool (tx_hash, tx_json, from_address, to_address, nonce, fee_units, amount_units, received_at, status, reject_code)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'pending', '')`,
		txHash, string(raw), tx.From, tx.To, tx.Nonce, tx.FeeUnits, tx.AmountUnits, time.Now().Unix())
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return "", "duplicate_or_replay", errors.New("duplicate tx")
		}
		return "", "internal_error", err
	}
	return txHash, "pending", nil
}

func (s *Service) applyPendingHmsTransfers(ctx context.Context, txq queryRowExecContext, blockIndex uint64, blockHash string, asOf int64) error {
	treasury, err := s.hmsTreasuryAddress(ctx, txq)
	if err != nil {
		return nil
	}
	limit := DefaultHMSTransferMaxBatch
	rows, err := txq.QueryContext(ctx,
		`SELECT tx_hash, tx_json, received_at FROM hms_tx_pool WHERE status='pending' ORDER BY fee_units DESC, received_at ASC LIMIT ?`, limit)
	if err != nil {
		return err
	}
	defer rows.Close()
	var pool []pendingHms
	for rows.Next() {
		var h, raw string
		var recv int64
		if err := rows.Scan(&h, &raw, &recv); err != nil {
			return err
		}
		var tx HmsTransferTx
		if json.Unmarshal([]byte(raw), &tx) != nil {
			continue
		}
		pool = append(pool, pendingHms{hash: h, tx: tx})
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, it := range pool {
		if _, err := s.applyHmsTransferItem(ctx, txq, blockIndex, blockHash, it, treasury, asOf); err != nil {
			return err
		}
	}
	return nil
}

// pendingHms is one HMS transfer awaiting application — a local pool row or a committed-set entry.
type pendingHms struct {
	hash string
	tx   HmsTransferTx
}

// applyHmsTransferItem applies one HMS transfer, shared by the local-pool drain
// (applyPendingHmsTransfers) and the committed-set path. On a verdict it rejects the tx (mark +
// history + pool delete) and returns applied=false; a transient internal_error leaves it pending
// (false, nil); otherwise it debits the sender (balance_hms_units / hms_next_nonce), credits the
// recipient (skipping a self-send so it cannot mint) and the treasury fee, moves the burn counter,
// writes history, binds the pubkey, deletes the pool row, and returns true. Behaviour is identical
// to the inline loop it replaced.
func (s *Service) applyHmsTransferItem(ctx context.Context, txq queryRowExecContext, blockIndex uint64, blockHash string, item pendingHms, treasury string, asOf int64) (bool, error) {
	code, _ := s.validateHmsTransferTx(ctx, item.tx, txq, asOf)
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
		_, _ = txq.ExecContext(ctx, `UPDATE hms_tx_pool SET status='rejected', reject_code=? WHERE tx_hash=?`, code, item.hash)
		_, _ = txq.ExecContext(ctx,
			`INSERT INTO hms_tx_history (tx_hash, tx_json, from_address, to_address, nonce, fee_units, amount_units, status, block_index, block_hash, applied_at, reject_code)
			 VALUES (?, ?, ?, ?, ?, ?, ?, 'rejected', -1, '', ?, ?) ON CONFLICT(tx_hash) DO NOTHING`,
			item.hash, mustJSON(item.tx), item.tx.From, item.tx.To, item.tx.Nonce, item.tx.FeeUnits, item.tx.AmountUnits, time.Now().Unix(), code)
		_, _ = txq.ExecContext(ctx, `DELETE FROM hms_tx_pool WHERE tx_hash=?`, item.hash)
		return false, nil
	}
	var fromBal, fromNonce uint64
	if err := txq.QueryRowContext(ctx, `SELECT COALESCE(balance_hms_units,0), COALESCE(hms_next_nonce,0) FROM accounts WHERE address=?`, item.tx.From).
		Scan(&fromBal, &fromNonce); err != nil {
		return false, err
	}
	total := item.tx.AmountUnits + item.tx.FeeUnits
	fromBal -= total
	fromNonce++
	burnFee := uint64(float64(item.tx.FeeUnits) * HMSNetworkFeeBurnShare)
	treasuryFee := item.tx.FeeUnits - burnFee
	if _, err := txq.ExecContext(ctx,
		`UPDATE accounts SET balance_hms_units=?, hms_next_nonce=?, updated_at=strftime('%s','now') WHERE address=?`,
		fromBal, fromNonce, item.tx.From); err != nil {
		return false, err
	}
	// Credit via SQL arithmetic (not a pre-debit Go read): if From==To somehow
	// slipped past validation, a precomputed UPSERT would mint HMS. Skip the
	// recipient write entirely on self-send so the debit alone remains
	// (same hardening as the SUP applier after report #30).
	if item.tx.From != item.tx.To {
		if _, err := txq.ExecContext(ctx,
			`INSERT INTO accounts (address, balance_units, balance_hms_units, next_nonce, hms_next_nonce, updated_at)
			 VALUES (?, 0, ?, 0, 0, strftime('%s','now'))
			 ON CONFLICT(address) DO UPDATE SET balance_hms_units=accounts.balance_hms_units + excluded.balance_hms_units, updated_at=excluded.updated_at`,
			item.tx.To, item.tx.AmountUnits); err != nil {
			return false, err
		}
	}
	if treasuryFee > 0 {
		if _, err := txq.ExecContext(ctx,
			`INSERT INTO accounts (address, balance_units, balance_hms_units, next_nonce, hms_next_nonce, updated_at)
			 VALUES (?, 0, ?, 0, 0, strftime('%s','now'))
			 ON CONFLICT(address) DO UPDATE SET balance_hms_units=accounts.balance_hms_units + excluded.balance_hms_units, updated_at=excluded.updated_at`,
			treasury, treasuryFee); err != nil {
			return false, err
		}
	}
	if burnFee > 0 {
		// Both errors are checked, unlike the version this replaces, and every
		// other statement in this function already returns on error.
		//
		// A discarded read was the worse half: hmsTotalBurnedUnits returning an
		// error left burnedU at zero, so the counter was rewritten as burnFee
		// alone and the whole accumulated total vanished. A discarded write
		// simply lost this burn. Either way the transaction went on to commit,
		// leaving held HMS and minted-burned disagreeing - the invariant timer
		// would alarm, but only after the books were already wrong and with no
		// record of which transfer did it. Failing here rolls the transfer back
		// instead.
		burnedU, err := s.hmsTotalBurnedUnits(ctx, txq)
		if err != nil {
			return false, err
		}
		if err := s.upsertMetaUint(ctx, txq, metaHMSTotalBurnedUnits, burnedU+burnFee); err != nil {
			return false, err
		}
	}
	if _, err := txq.ExecContext(ctx,
		`INSERT INTO hms_tx_history (tx_hash, tx_json, from_address, to_address, nonce, fee_units, amount_units, status, block_index, block_hash, applied_at, reject_code)
		 VALUES (?, ?, ?, ?, ?, ?, ?, 'included', ?, ?, ?, '')
		 ON CONFLICT(tx_hash) DO UPDATE SET status='included', block_index=excluded.block_index,
		   block_hash=excluded.block_hash, applied_at=excluded.applied_at, reject_code=''`,
		item.hash, mustJSON(item.tx), item.tx.From, item.tx.To, item.tx.Nonce, item.tx.FeeUnits, item.tx.AmountUnits, blockIndex, blockHash, time.Now().Unix()); err != nil {
		return false, err
	}
	if err := bindPubKeyQ(ctx, txq, item.tx.From, item.tx.PubKeyEd25519, blockIndex, PubKeyBindSourceHMS); err != nil {
		return false, err
	}
	if _, err := txq.ExecContext(ctx, `DELETE FROM hms_tx_pool WHERE tx_hash=?`, item.hash); err != nil {
		return false, err
	}
	return true, nil
}

// orderHmsTransfersForBlock orders HMS pool entries deterministically for the committed set:
// fee DESC then tx_hash ASC (received_at-independent), matching the HMC transfer tier's shape.
func orderHmsTransfersForBlock(pool []pendingHms) []pendingHms {
	out := make([]pendingHms, len(pool))
	copy(out, pool)
	sort.Slice(out, func(i, j int) bool {
		if out[i].tx.FeeUnits != out[j].tx.FeeUnits {
			return out[i].tx.FeeUnits > out[j].tx.FeeUnits
		}
		return out[i].hash < out[j].hash
	})
	return out
}

// loadPendingHmsForBlock reads pending HMS transfers (producer side) for the committed HMS tier.
func (s *Service) loadPendingHmsForBlock(ctx context.Context, limit int) ([]pendingHms, error) {
	if limit <= 0 {
		limit = DefaultHMSTransferMaxBatch
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT tx_hash, tx_json FROM hms_tx_pool WHERE status='pending' ORDER BY fee_units DESC, received_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pendingHms
	for rows.Next() {
		var h, raw string
		if err := rows.Scan(&h, &raw); err != nil {
			return nil, err
		}
		var tx HmsTransferTx
		if json.Unmarshal([]byte(raw), &tx) != nil {
			continue
		}
		if len(tx.Memo) > maxTransferMemoBytes || transferEnvelopeTooLarge(BlockTxHmsTransfer, []byte(raw)) {
			_, _ = s.db.ExecContext(ctx, `UPDATE hms_tx_pool SET status='rejected', reject_code='oversized' WHERE tx_hash=? AND status='pending'`, h)
			continue
		}
		out = append(out, pendingHms{hash: h, tx: tx})
		if len(out) >= limit {
			break
		}
	}
	return out, rows.Err()
}
