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
	MaxSupplySUP               = 21_000_000
	metaSUPMaxSupplyUnits      = "sup_max_supply_units"
	metaSUPTotalMintedUnits    = "sup_total_minted_units"
	metaSUPGenesisUnix         = "sup_genesis_unix"
	metaSUPMintEnabled         = "sup_mint_enabled"
	DefaultSUPTransferMinFee   = uint64(1000)
	DefaultSUPTransferMaxBatch = 128
)

// ErrGenesisAlreadyInitialized means the HMS or SUP genesis marker is already set.
// A later call must not re-pin treasury, supply cap, or minted supply.
var ErrGenesisAlreadyInitialized = errors.New("chain: genesis already initialized")

// SupTransferTx moves SUP on the parallel ledger (same address format as HMC).
type SupTransferTx struct {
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

type SupAddressState struct {
	Address         string  `json:"address"`
	BalanceSUPUnits uint64  `json:"balance_sup_units"`
	BalanceSUP      float64 `json:"balance_sup"`
	SUPNextNonce    uint64  `json:"sup_next_nonce"`
}

type SUPEconomics struct {
	MaxSupplySUP      float64 `json:"max_supply_sup"`
	TotalMintedSUP    float64 `json:"total_minted_sup"`
	RemainingSUP      float64 `json:"remaining_sup"`
	GenesisUnix       int64   `json:"genesis_unix,omitempty"`
	MintEnabled       bool    `json:"mint_enabled"`
	OnChainSettleLive bool    `json:"on_chain_settle_live"`
	// Economics v2: SUP is emitted only by blocks (0.002/block to the settlement wallet);
	// admin mint is retired and settlement pays SUP by transfer from that wallet.
	AdminMintRetired  bool    `json:"admin_mint_retired"`
	TotalBurnedSUP    float64 `json:"total_burned_sup"`
	RewardPerBlockSUP float64 `json:"reward_per_block_sup"`
}

// ErrSUPMintRetired: admin/settlement mint after Economics v2 activation (single SUP emission path).
var ErrSUPMintRetired = errors.New("chain: SUP admin mint retired after Economics v2 activation — settle by transfer")

// supAdminMintRetiredQ reports whether the next block is under Economics v2 (no admin SUP mint).
func (s *Service) supAdminMintRetiredQ(ctx context.Context, q queryRowContext) (bool, uint64, error) {
	var maxIdx sql.NullInt64
	if err := q.QueryRowContext(ctx, `SELECT MAX(block_index) FROM blocks`).Scan(&maxIdx); err != nil {
		return false, 0, err
	}
	tip := uint64(0)
	if maxIdx.Valid && maxIdx.Int64 > 0 {
		tip = uint64(maxIdx.Int64)
	}
	return EconomicsV2ActiveForIndex(tip + 1), tip, nil
}

func SUPToUnits(v float64) uint64 { return HMCToUnits(v) }
func UnitsToSUP(v uint64) float64 { return UnitsToHMC(v) }

func supMintEnabledFromEnv() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_SUP_MINT_ENABLED")))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

func (tx SupTransferTx) canonicalBytes() ([]byte, error) {
	return tx.CanonicalBytes()
}

func (tx SupTransferTx) CanonicalBytes() ([]byte, error) {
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

func (tx SupTransferTx) HashHex() (string, error) {
	b, err := tx.canonicalBytes()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func ValidateSupTransferShape(tx SupTransferTx) (code, msg string) {
	if tx.TxType != "transfer_sup_v1" {
		return "invalid_tx_type", "tx_type must be transfer_sup_v1"
	}
	from := strings.TrimSpace(tx.From)
	to := strings.TrimSpace(tx.To)
	// Parity with HMS ValidateHmsTransferShape / HMC IsValidAddress: prefix-only
	// checks accepted malformed HMC- strings (15-hex, uppercase, trailing junk).
	// Consensus still rejected them in checkAddressRulesForIndex; tighten the
	// exported shape gate so UI/API prechecks cannot inherit a looser contract.
	// Self-sends stay rejected (report #30 mint via pre-debit UPSERT).
	if from == "" || to == "" || from == to || !IsValidAddress(from) || !IsValidAddress(to) {
		return "invalid_address", "from/to must be HMC- + 16 or 64 lowercase hex"
	}
	// Parity with HMS (#28): signing payload trims From/To, but settlement credits
	// the raw strings — reject surrounding whitespace so funds cannot strand.
	if tx.From != from || tx.To != to {
		return "invalid_address", "from/to must not contain surrounding whitespace"
	}
	if tx.AmountUnits == 0 {
		return "invalid_amount", "amount_units must be > 0"
	}
	if tx.FeeUnits < DefaultSUPTransferMinFee {
		return "fee_too_low", fmt.Sprintf("fee_units must be >= %d", DefaultSUPTransferMinFee)
	}
	if !FitsSQLiteBindUint64(tx.Nonce) || !FitsSQLiteBindUint64(tx.AmountUnits) || !FitsSQLiteBindUint64(tx.FeeUnits) {
		return "invalid_amount", "nonce/amount/fee out of supported range"
	}
	// HMC caps memo at 256. An uncapped SUP memo can expand under JSON escaping
	// past the committed-set budget and stall every later tier.
	if len(tx.Memo) > maxTransferMemoBytes {
		return "memo_too_long", "memo must be <= 256 bytes"
	}
	return "", ""
}

func (s *Service) supMaxSupplyUnits(ctx context.Context, q queryRowExecContext) (uint64, error) {
	return s.metaUint(ctx, q, metaSUPMaxSupplyUnits, SUPToUnits(MaxSupplySUP))
}

func (s *Service) supTotalMintedUnits(ctx context.Context, q queryRowExecContext) (uint64, error) {
	return s.metaUint(ctx, q, metaSUPTotalMintedUnits, 0)
}

func (s *Service) SUPEconomics(ctx context.Context) (SUPEconomics, error) {
	maxU, err := s.supMaxSupplyUnits(ctx, s.db)
	if err != nil {
		return SUPEconomics{}, err
	}
	mintedU, err := s.supTotalMintedUnits(ctx, s.db)
	if err != nil {
		return SUPEconomics{}, err
	}
	var genesis int64
	var genesisStr string
	if err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, metaSUPGenesisUnix).Scan(&genesisStr); err == nil {
		genesis, _ = strconv.ParseInt(strings.TrimSpace(genesisStr), 10, 64)
	}
	mintMeta := ""
	_ = s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, metaSUPMintEnabled).Scan(&mintMeta)
	mintOn := strings.TrimSpace(mintMeta) == "1" || supMintEnabledFromEnv()
	retired, tip, err := s.supAdminMintRetiredQ(ctx, s.db)
	if err != nil {
		return SUPEconomics{}, err
	}
	burnedU, err := s.metaUint(ctx, s.db, metaSUPTotalBurnedUnits, 0)
	if err != nil {
		return SUPEconomics{}, err
	}
	if EconomicsV2ActivationHeight() >= 1 {
		if v2Cap := SUPToUnits(V2SUPMaxSupply); v2Cap < maxU {
			maxU = v2Cap
		}
	}
	remain := uint64(0)
	if mintedU < maxU {
		remain = maxU - mintedU
	}
	return SUPEconomics{
		MaxSupplySUP:      UnitsToSUP(maxU),
		TotalMintedSUP:    UnitsToSUP(mintedU),
		RemainingSUP:      UnitsToSUP(remain),
		GenesisUnix:       genesis,
		MintEnabled:       mintOn && !retired,
		OnChainSettleLive: mintOn || retired,
		AdminMintRetired:  retired,
		TotalBurnedSUP:    UnitsToSUP(burnedU),
		RewardPerBlockSUP: SUPRewardForBlockIndex(tip + 1),
	}, nil
}

// InitSUPGenesis pins max supply and enables settlement mint.
// One-shot: once sup_genesis_unix is set, a later call is refused so it cannot
// re-pin the cap or raise total_minted from SUM(balances).
// On the true first call only, a pre-existing balance sum above minted (legacy
// ledger with no marker) raises the minted floor so the cap stays honest.
func (s *Service) InitSUPGenesis(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	maxU := SUPToUnits(MaxSupplySUP)
	now := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var genesisStr string
	genesisErr := tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, metaSUPGenesisUnix).Scan(&genesisStr)
	if genesisErr != nil && !errors.Is(genesisErr, sql.ErrNoRows) {
		return genesisErr
	}
	if genesisErr == nil && strings.TrimSpace(genesisStr) != "" {
		return ErrGenesisAlreadyInitialized
	}

	if err := s.upsertMetaUint(ctx, tx, metaSUPMaxSupplyUnits, maxU); err != nil {
		return err
	}
	if err := s.upsertMeta(ctx, tx, metaSUPGenesisUnix, strconv.FormatInt(now, 10)); err != nil {
		return err
	}

	mintedU, err := s.supTotalMintedUnits(ctx, tx)
	if err != nil {
		return err
	}
	var balSum uint64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(balance_sup_units), 0) FROM accounts`).Scan(&balSum); err != nil {
		return err
	}
	// True genesis only. A later InitSUPGenesis must not upward-heal minted
	// from live balances (that would mint cap room an admin can re-grant).
	if balSum > mintedU {
		if err := s.upsertMetaUint(ctx, tx, metaSUPTotalMintedUnits, balSum); err != nil {
			return err
		}
	} else if mintedU == 0 && balSum == 0 {
		var exists string
		err := tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, metaSUPTotalMintedUnits).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			if err := s.upsertMetaUint(ctx, tx, metaSUPTotalMintedUnits, 0); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
	}

	if err := s.upsertMeta(ctx, tx, metaSUPMintEnabled, "1"); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) upsertMeta(ctx context.Context, q queryRowExecContext, key, val string) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
		key, val)
	return err
}

func (s *Service) SupAddressState(ctx context.Context, address string) (SupAddressState, error) {
	addr := strings.TrimSpace(address)
	var bal, nonce uint64
	err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(balance_sup_units,0), COALESCE(sup_next_nonce,0) FROM accounts WHERE address=?`, addr).
		Scan(&bal, &nonce)
	if errors.Is(err, sql.ErrNoRows) {
		return SupAddressState{Address: addr}, nil
	}
	if err != nil {
		return SupAddressState{}, err
	}
	return SupAddressState{
		Address:         addr,
		BalanceSUPUnits: bal,
		BalanceSUP:      UnitsToSUP(bal),
		SUPNextNonce:    nonce,
	}, nil
}

const metaSUPMintIdemPrefix = "mint_idem:sup:"

// MintSUP credits SUP from emission cap (admin settlement / genesis migration).
// Memo is required: retries with the same (to, amount, memo) are no-ops.
func (s *Service) MintSUP(ctx context.Context, to string, amountUnits uint64, memo string) (string, error) {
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
	if !strings.HasPrefix(to, "HMC-") {
		return "invalid_address", errors.New("invalid address")
	}
	// At/above the economy activation height the admin path only enqueues a candidate; the producer's
	// committed set + applySupMintV1 do the issuance deterministically (cap + retirement + body
	// idempotency checked there). Below the height, mint synchronously.
	if EconomyInBlockActiveForIndex(s.FeeEraTipHeight(ctx) + 1) {
		if _, err := s.SubmitSupMintV1(ctx, to, amountUnits, memo); err != nil {
			if errors.Is(err, ErrSUPMintRetired) {
				return "sup_mint_retired_v2", err
			}
			return "sup_mint_enqueue_failed", err
		}
		return "", nil
	}
	s.mu.Lock()
	// Recheck under the lock (see MintHMS): the tip cannot advance while we hold s.mu, so this closes
	// the boundary race where a block activates the economy between the pre-lock check and here.
	if EconomyInBlockActiveForIndex(s.FeeEraTipHeight(ctx) + 1) {
		s.mu.Unlock()
		if _, err := s.SubmitSupMintV1(ctx, to, amountUnits, memo); err != nil {
			if errors.Is(err, ErrSUPMintRetired) {
				return "sup_mint_retired_v2", err
			}
			return "sup_mint_enqueue_failed", err
		}
		return "", nil
	}
	defer s.mu.Unlock()
	ec, _ := s.SUPEconomics(ctx)
	if ec.AdminMintRetired {
		return "sup_mint_retired_v2", ErrSUPMintRetired
	}
	if !ec.MintEnabled && !supMintEnabledFromEnv() {
		return "sup_mint_disabled", errors.New("SUP mint not enabled — run sup_genesis_init.sh")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "internal_error", err
	}
	defer func() { _ = tx.Rollback() }()
	idemKey := mintIdempotencyMetaKey(metaSUPMintIdemPrefix, to, amountUnits, memo)
	txHash := fmt.Sprintf("mint-%d-%s", time.Now().UnixNano(), to)
	if idemKey != "" {
		txHash = "sup-" + idemKey // UNIQUE(tx_hash) closes concurrent double-mint races
		var existing string
		err := tx.QueryRowContext(ctx, `SELECT tx_hash FROM sup_tx_history WHERE tx_hash=?`, txHash).Scan(&existing)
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
	// Re-check inside the tx: a block may have crossed the activation height since SUPEconomics.
	if retired, _, err := s.supAdminMintRetiredQ(ctx, tx); err != nil {
		return "internal_error", err
	} else if retired {
		return "sup_mint_retired_v2", ErrSUPMintRetired
	}
	maxU, err := s.supMaxSupplyUnits(ctx, tx)
	if err != nil {
		return "internal_error", err
	}
	// After Economics v2 activation, admin mint must respect the published 21k hard cap
	// (ledger default MaxSupplySUP may still be the larger pre-v2 meta value).
	if EconomicsV2ActivationHeight() >= 1 {
		v2Cap := SUPToUnits(V2SUPMaxSupply)
		if v2Cap < maxU {
			maxU = v2Cap
		}
	}
	mintedU, err := s.supTotalMintedUnits(ctx, tx)
	if err != nil {
		return "internal_error", err
	}
	if mintedU+amountUnits > maxU {
		return "sup_supply_cap", errors.New("SUP max supply exceeded")
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO accounts (address, balance_units, balance_sup_units, next_nonce, sup_next_nonce, updated_at)
		 VALUES (?, 0, ?, 0, 0, strftime('%s','now'))
		 ON CONFLICT(address) DO UPDATE SET balance_sup_units=accounts.balance_sup_units+excluded.balance_sup_units, updated_at=excluded.updated_at`,
		to, amountUnits); err != nil {
		return "internal_error", err
	}
	if err := s.upsertMetaUint(ctx, tx, metaSUPTotalMintedUnits, mintedU+amountUnits); err != nil {
		return "internal_error", err
	}
	mintRow := map[string]any{"op": "mint_sup", "to": to, "amount_units": amountUnits, "memo": memo, "ts": time.Now().Unix()}
	raw, _ := json.Marshal(mintRow)
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO sup_tx_history (tx_hash, tx_json, from_address, to_address, nonce, fee_units, amount_units, status, block_index, block_hash, applied_at, reject_code)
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

// BurnSUPForService debits SUP for in-ecosystem utility (audit discount, etc.).
// Unsigned burns are limited to the primary node wallet — client payer_wallet cannot burn others' SUP (C11).
func (s *Service) BurnSUPForService(ctx context.Context, from string, amountUnits uint64, memo string) (string, error) {
	if s.serviceBurnGatedAboveHeight(ctx) {
		return "sup_burn_in_block_required", ErrServiceBurnInBlockRequired
	}
	if amountUnits == 0 {
		return "invalid_amount", errors.New("amount_units must be > 0")
	}
	from = strings.TrimSpace(from)
	s.mu.Lock()
	defer s.mu.Unlock()
	// Recheck the gate under the lock: a block crossing the activation height between the pre-lock
	// check and here must not leave a synchronous burn on the out-of-block path.
	if s.serviceBurnGatedAboveHeight(ctx) {
		return "sup_burn_in_block_required", ErrServiceBurnInBlockRequired
	}
	var walletAddr string
	if err := s.db.QueryRowContext(ctx, `SELECT address FROM wallet WHERE id=1`).Scan(&walletAddr); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "wallet_missing", errors.New("chain: primary wallet missing")
		}
		return "internal_error", err
	}
	walletAddr = strings.TrimSpace(walletAddr)
	if from == "" {
		from = walletAddr
	}
	if !strings.HasPrefix(from, "HMC-") {
		return "invalid_address", errors.New("invalid address")
	}
	if from != walletAddr {
		return "owner_required", errors.New("chain: unsigned SUP burn only allowed for primary wallet; use BurnSUPWithOwnerProof")
	}
	return s.burnSUPTx(ctx, from, amountUnits, memo, "")
}

// BurnSUPCanonicalMessage is the ed25519 payload for BurnSUPWithOwnerProof.
func BurnSUPCanonicalMessage(from string, amountUnits uint64, memo string) []byte {
	return []byte(fmt.Sprintf("burn_sup_v1|%s|%d|%s", strings.TrimSpace(from), amountUnits, strings.TrimSpace(memo)))
}

// BurnSUPWithOwnerProof burns SUP after verifying ed25519 ownership of `from`.
func (s *Service) BurnSUPWithOwnerProof(ctx context.Context, from string, amountUnits uint64, memo, pubKeyHex, sigHex string) (string, error) {
	if s.serviceBurnGatedAboveHeight(ctx) {
		return "sup_burn_in_block_required", ErrServiceBurnInBlockRequired
	}
	if amountUnits == 0 {
		return "invalid_amount", errors.New("amount_units must be > 0")
	}
	from = strings.TrimSpace(from)
	if !strings.HasPrefix(from, "HMC-") {
		return "invalid_address", errors.New("invalid address")
	}
	pub, err := hex.DecodeString(strings.TrimSpace(pubKeyHex))
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return "invalid_signature", errors.New("invalid pubkey")
	}
	sig, err := hex.DecodeString(strings.TrimSpace(sigHex))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return "invalid_signature", errors.New("invalid signature")
	}
	if !pubKeyOwnsAddress(pubKeyHex, from) {
		return "address_pubkey_mismatch", errors.New("from does not match pubkey")
	}
	if !ed25519.Verify(ed25519.PublicKey(pub), BurnSUPCanonicalMessage(from, amountUnits, memo), sig) {
		return "invalid_signature", errors.New("signature verify failed")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Recheck the gate under the lock (see BurnSUPForService): no synchronous burn past activation.
	if s.serviceBurnGatedAboveHeight(ctx) {
		return "sup_burn_in_block_required", ErrServiceBurnInBlockRequired
	}
	// The v1 message has no nonce: key the burn by its signature so a seen signature cannot be
	// replayed to burn the owner's SUP again. New callers use BurnSUPForFee (product/ref, chain_id).
	if code, msg := s.checkSpendRulesNextQ(ctx, s.db, from, "", pubKeyHex); code != "" {
		return code, errors.New(msg)
	}
	sigSum := sha256.Sum256(sig)
	code, err := s.burnSUPTx(ctx, from, amountUnits, memo, "burn-sig-"+hex.EncodeToString(sigSum[:16]))
	if err != nil || code != "" {
		return code, err
	}
	idx, ierr := s.nextBlockIndexQ(ctx, s.db)
	if ierr != nil {
		return "", nil // burn committed; the binding is recorded on the next spend
	}
	if err := bindPubKeyQ(ctx, s.db, from, pubKeyHex, idx, PubKeyBindSourceBurn); err != nil {
		return "", nil
	}
	return "", nil
}

func (s *Service) burnSUPTx(ctx context.Context, from string, amountUnits uint64, memo, txHash string) (string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "internal_error", err
	}
	defer func() { _ = tx.Rollback() }()
	if txHash == "" {
		txHash = fmt.Sprintf("burn-%d-%s", time.Now().UnixNano(), from)
	} else {
		var seen string
		if err := tx.QueryRowContext(ctx, `SELECT tx_hash FROM sup_tx_history WHERE tx_hash=?`, txHash).Scan(&seen); err == nil {
			return "burn_replay", errors.New("chain: SUP burn signature already used")
		} else if !errors.Is(err, sql.ErrNoRows) {
			return "internal_error", err
		}
	}
	var bal uint64
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(balance_sup_units,0) FROM accounts WHERE address=?`, from).Scan(&bal)
	if errors.Is(err, sql.ErrNoRows) || bal < amountUnits {
		return "insufficient_sup_balance", errors.New("insufficient SUP balance")
	}
	if err != nil {
		return "internal_error", err
	}
	newBal := bal - amountUnits
	if _, err := tx.ExecContext(ctx,
		`UPDATE accounts SET balance_sup_units=?, updated_at=strftime('%s','now') WHERE address=?`,
		newBal, from); err != nil {
		return "internal_error", err
	}
	burnRow := map[string]any{"op": "burn_sup", "from": from, "amount_units": amountUnits, "memo": strings.TrimSpace(memo), "ts": time.Now().Unix()}
	raw, _ := json.Marshal(burnRow)
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO sup_tx_history (tx_hash, tx_json, from_address, to_address, nonce, fee_units, amount_units, status, block_index, block_hash, applied_at, reject_code)
		 VALUES (?, ?, ?, '', 0, 0, ?, 'included', 0, 'burn', ?, '')`,
		txHash, string(raw), from, amountUnits, time.Now().Unix()); err != nil {
		return "internal_error", err
	}
	burned, err := s.metaUint(ctx, tx, metaSUPTotalBurnedUnits, 0)
	if err != nil {
		return "internal_error", err
	}
	if err := s.upsertMetaUint(ctx, tx, metaSUPTotalBurnedUnits, burned+amountUnits); err != nil {
		return "internal_error", err
	}
	if err := tx.Commit(); err != nil {
		return "internal_error", err
	}
	return "", nil
}

const AuditSUPDiscountMaxFraction = 0.15

// ApplyAuditSUPDiscount computes a loyalty cash/SUP split (up to 15% of budget).
// Callers must NOT shrink miner escrow to cashHMC — that made workers fund the discount.
// Prefer full-budget escrow + SUP burn; true "pay less HMC" needs an explicit treasury top-up.
func ApplyAuditSUPDiscount(budgetHMC, payerSUPBalance float64) (cashHMC, supUsed float64) {
	if budgetHMC <= 0 || payerSUPBalance <= 0 {
		return budgetHMC, 0
	}
	cap := budgetHMC * AuditSUPDiscountMaxFraction
	supUsed = payerSUPBalance
	if supUsed > cap {
		supUsed = cap
	}
	cashHMC = budgetHMC - supUsed
	if cashHMC < 0 {
		cashHMC = 0
	}
	return cashHMC, supUsed
}

func (s *Service) validateSupTransferTx(ctx context.Context, tx SupTransferTx, q queryRowExecContext, asOf int64) (string, string) {
	if code, msg := ValidateSupTransferShape(tx); code != "" {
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
	err = q.QueryRowContext(ctx, `SELECT COALESCE(balance_sup_units,0), COALESCE(sup_next_nonce,0) FROM accounts WHERE address=?`, tx.From).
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
		return "insufficient_sup_balance", "insufficient SUP balance"
	}
	return "", ""
}

func (s *Service) SubmitSupTransferTx(ctx context.Context, tx SupTransferTx) (string, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	code, msg := s.validateSupTransferTx(ctx, tx, s.db, time.Now().Unix())
	if code == "" {
		code, msg = s.checkTxChainIDNextQ(ctx, s.db, tx.ChainID)
	}
	if code == "" {
		code, msg = s.checkSpendRulesNextQ(ctx, s.db, tx.From, tx.To, tx.PubKeyEd25519)
	}
	if code == "" {
		var bal uint64
		if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(balance_sup_units,0) FROM accounts WHERE address=?`, tx.From).Scan(&bal); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", "internal_error", err
		}
		blocked, err := s.escrowReservationBlocksSpend(ctx, "sup", tx.From, bal, tx.AmountUnits+tx.FeeUnits)
		if err != nil {
			return "", "internal_error", err
		}
		if blocked {
			return "", "insufficient_sup_balance", errors.New("insufficient SUP balance")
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
	if err := s.db.QueryRowContext(ctx, `SELECT 1 FROM sup_tx_history WHERE tx_hash=? LIMIT 1`, txHash).Scan(&seenHist); err == nil {
		return "", "duplicate_or_replay", errors.New("tx already processed")
	} else if !errors.Is(err, sql.ErrNoRows) {
		return "", "internal_error", err
	}
	var existing string
	err = s.db.QueryRowContext(ctx,
		`SELECT tx_hash FROM sup_tx_pool WHERE from_address=? AND nonce=? AND status='pending' LIMIT 1`,
		tx.From, tx.Nonce).Scan(&existing)
	if err == nil {
		if strings.TrimSpace(existing) == txHash {
			return "", "duplicate_or_replay", errors.New("duplicate tx")
		}
		return "", "pending_nonce_conflict", errors.New("pending sup tx with same nonce")
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", "internal_error", err
	}
	raw, _ := json.Marshal(tx)
	if transferEnvelopeTooLarge(BlockTxSupTransfer, raw) {
		return "", "tx_too_large", errors.New("encoded SUP transfer exceeds the block envelope cap")
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO sup_tx_pool (tx_hash, tx_json, from_address, to_address, nonce, fee_units, amount_units, received_at, status, reject_code)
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

func (s *Service) SupTransferPool(ctx context.Context, limit int) ([]TransferStatusRow, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT tx_hash, status, from_address, to_address, amount_units, fee_units, nonce, reject_code
		 FROM sup_tx_pool WHERE status = 'pending'
		 ORDER BY fee_units DESC, received_at ASC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TransferStatusRow
	for rows.Next() {
		var r TransferStatusRow
		if err := rows.Scan(&r.TxHash, &r.Status, &r.From, &r.To, &r.AmountUnits, &r.FeeUnits, &r.Nonce, &r.RejectCode); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) applyPendingSupTransfers(ctx context.Context, txq queryRowExecContext, blockIndex uint64, blockHash string, asOf int64) error {
	rows, err := txq.QueryContext(ctx,
		`SELECT tx_hash, tx_json, received_at FROM sup_tx_pool WHERE status='pending' ORDER BY fee_units DESC, received_at ASC LIMIT ?`, DefaultSUPTransferMaxBatch)
	if err != nil {
		return err
	}
	defer rows.Close()
	var pool []pendingSup
	for rows.Next() {
		var h, raw string
		var recv int64
		if err := rows.Scan(&h, &raw, &recv); err != nil {
			return err
		}
		var tx SupTransferTx
		if json.Unmarshal([]byte(raw), &tx) != nil {
			continue
		}
		pool = append(pool, pendingSup{hash: h, tx: tx})
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, item := range pool {
		if _, err := s.applySupTransferItem(ctx, txq, blockIndex, blockHash, item, asOf); err != nil {
			return err
		}
	}
	return nil
}

type pendingSup struct {
	hash string
	tx   SupTransferTx
}

// applySupTransferItem applies one SUP transfer, shared by the local-pool drain
// (applyPendingSupTransfers) and the committed-set path. Reject -> mark + history + pool delete and
// applied=false; a transient internal_error leaves it pending (false, nil); success debits the sender
// (balance_sup_units / sup_next_nonce), credits the recipient (skipping a self-send so it cannot mint)
// and the dev fee, moves the SUP burn counter, writes history, binds the pubkey, deletes the pool row,
// and returns true. Behaviour is identical to the inline loop it replaced.
func (s *Service) applySupTransferItem(ctx context.Context, txq queryRowExecContext, blockIndex uint64, blockHash string, item pendingSup, asOf int64) (bool, error) {
	devAddr := DevFeeAddress
	code, _ := s.validateSupTransferTx(ctx, item.tx, txq, asOf)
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
		_, _ = txq.ExecContext(ctx, `UPDATE sup_tx_pool SET status='rejected', reject_code=? WHERE tx_hash=?`, code, item.hash)
		_, _ = txq.ExecContext(ctx,
			`INSERT INTO sup_tx_history (tx_hash, tx_json, from_address, to_address, nonce, fee_units, amount_units, status, block_index, block_hash, applied_at, reject_code)
			 VALUES (?, ?, ?, ?, ?, ?, ?, 'rejected', -1, '', ?, ?) ON CONFLICT(tx_hash) DO NOTHING`,
			item.hash, mustJSON(item.tx), item.tx.From, item.tx.To, item.tx.Nonce, item.tx.FeeUnits, item.tx.AmountUnits, time.Now().Unix(), code)
		_, _ = txq.ExecContext(ctx, `DELETE FROM sup_tx_pool WHERE tx_hash=?`, item.hash)
		return false, nil
	}
	var fromBal, fromNonce uint64
	if err := txq.QueryRowContext(ctx, `SELECT COALESCE(balance_sup_units,0), COALESCE(sup_next_nonce,0) FROM accounts WHERE address=?`, item.tx.From).
		Scan(&fromBal, &fromNonce); err != nil {
		return false, err
	}
	total := item.tx.AmountUnits + item.tx.FeeUnits
	fromBal -= total
	fromNonce++
	burnFee := uint64(float64(item.tx.FeeUnits) * NetworkFeeBurnShare)
	devFee := item.tx.FeeUnits - burnFee
	if _, err := txq.ExecContext(ctx,
		`UPDATE accounts SET balance_sup_units=?, sup_next_nonce=?, updated_at=strftime('%s','now') WHERE address=?`,
		fromBal, fromNonce, item.tx.From); err != nil {
		return false, err
	}
	// Credit via SQL arithmetic (not a pre-debit Go read): if From==To somehow
	// slipped past validation, a precomputed UPSERT would mint SUP (report #30).
	// Skip the recipient write entirely on self-send so the debit alone remains.
	if item.tx.From != item.tx.To {
		if _, err := txq.ExecContext(ctx,
			`INSERT INTO accounts (address, balance_units, balance_sup_units, next_nonce, sup_next_nonce, updated_at)
			 VALUES (?, 0, ?, 0, 0, strftime('%s','now'))
			 ON CONFLICT(address) DO UPDATE SET balance_sup_units=accounts.balance_sup_units + excluded.balance_sup_units, updated_at=excluded.updated_at`,
			item.tx.To, item.tx.AmountUnits); err != nil {
			return false, err
		}
	}
	if devFee > 0 {
		if _, err := txq.ExecContext(ctx,
			`INSERT INTO accounts (address, balance_units, balance_sup_units, next_nonce, sup_next_nonce, updated_at)
			 VALUES (?, 0, ?, 0, 0, strftime('%s','now'))
			 ON CONFLICT(address) DO UPDATE SET balance_sup_units=accounts.balance_sup_units + excluded.balance_sup_units, updated_at=excluded.updated_at`,
			devAddr, devFee); err != nil {
			return false, err
		}
	}
	// The burn share of the fee leaves the sender and is destroyed. Book it, the way
	// the HMC lane books its own burn inside the same apply transaction: the comment
	// that used to stand here said SUP had no burned-units counter, but it has had
	// one all along — sup_fee.go and the escrow refund path both use it. Until this
	// was fixed the units left balances and nothing recorded it, so SUP's books ran
	// about 900 units short per hour of fleet settlement traffic and the gap was
	// unattributable after the fact.
	if burnFee > 0 {
		supBurned, err := s.metaUint(ctx, txq, metaSUPTotalBurnedUnits, 0)
		if err != nil {
			return false, err
		}
		if err := s.upsertMetaUint(ctx, txq, metaSUPTotalBurnedUnits, supBurned+burnFee); err != nil {
			return false, err
		}
	}
	if _, err := txq.ExecContext(ctx,
		`INSERT INTO sup_tx_history (tx_hash, tx_json, from_address, to_address, nonce, fee_units, amount_units, status, block_index, block_hash, applied_at, reject_code)
		 VALUES (?, ?, ?, ?, ?, ?, ?, 'included', ?, ?, ?, '')
		 ON CONFLICT(tx_hash) DO UPDATE SET status='included', block_index=excluded.block_index,
		   block_hash=excluded.block_hash, applied_at=excluded.applied_at, reject_code=''`,
		item.hash, mustJSON(item.tx), item.tx.From, item.tx.To, item.tx.Nonce, item.tx.FeeUnits, item.tx.AmountUnits, blockIndex, blockHash, time.Now().Unix()); err != nil {
		return false, err
	}
	if err := bindPubKeyQ(ctx, txq, item.tx.From, item.tx.PubKeyEd25519, blockIndex, PubKeyBindSourceSUP); err != nil {
		return false, err
	}
	if _, err := txq.ExecContext(ctx, `DELETE FROM sup_tx_pool WHERE tx_hash=?`, item.hash); err != nil {
		return false, err
	}
	return true, nil
}

// orderSupTransfersForBlock orders SUP pool entries deterministically for the committed set:
// fee DESC then tx_hash ASC, matching the HMC/HMS transfer tiers.
func orderSupTransfersForBlock(pool []pendingSup) []pendingSup {
	out := make([]pendingSup, len(pool))
	copy(out, pool)
	sort.Slice(out, func(i, j int) bool {
		if out[i].tx.FeeUnits != out[j].tx.FeeUnits {
			return out[i].tx.FeeUnits > out[j].tx.FeeUnits
		}
		return out[i].hash < out[j].hash
	})
	return out
}

// loadPendingSupForBlock reads pending SUP transfers (producer side) for the committed SUP tier.
func (s *Service) loadPendingSupForBlock(ctx context.Context, limit int) ([]pendingSup, error) {
	if limit <= 0 {
		limit = DefaultSUPTransferMaxBatch
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT tx_hash, tx_json FROM sup_tx_pool WHERE status='pending' ORDER BY fee_units DESC, received_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var candidates []pendingSup
	for rows.Next() {
		var h, raw string
		if err := rows.Scan(&h, &raw); err != nil {
			return nil, err
		}
		var tx SupTransferTx
		if json.Unmarshal([]byte(raw), &tx) != nil {
			continue
		}
		if len(tx.Memo) > maxTransferMemoBytes || transferEnvelopeTooLarge(BlockTxSupTransfer, []byte(raw)) {
			// A pre-cap row must not stay pending: an oversized envelope stalls the
			// committed-set prefix and every later tier.
			_, _ = s.db.ExecContext(ctx, `UPDATE sup_tx_pool SET status='rejected', reject_code='oversized' WHERE tx_hash=? AND status='pending'`, h)
			continue
		}
		candidates = append(candidates, pendingSup{hash: h, tx: tx})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]pendingSup, 0, limit)
	blockedFrom := map[string]uint64{}
	for _, item := range candidates {
		if minBlocked, ok := blockedFrom[item.tx.From]; ok && item.tx.Nonce >= minBlocked {
			continue
		}
		var bal uint64
		if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(balance_sup_units,0) FROM accounts WHERE address=?`, item.tx.From).Scan(&bal); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		blocked, err := s.escrowReservationBlocksSpend(ctx, "sup", item.tx.From, bal, item.tx.AmountUnits+item.tx.FeeUnits)
		if err != nil {
			return nil, err
		}
		if blocked {
			blockedFrom[item.tx.From] = item.tx.Nonce
			continue
		}
		out = append(out, item)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// SupTransferEvent is one inbound/outbound SUP transfer for activity feeds.
type SupTransferEvent struct {
	TxHash       string  `json:"tx_hash"`
	Direction    string  `json:"direction"`
	Counterparty string  `json:"counterparty"`
	AmountSUP    float64 `json:"amount_sup"`
	AmountUnits  uint64  `json:"amount_units"`
	FeeSUP       float64 `json:"fee_sup"`
	AppliedUnix  int64   `json:"applied_unix"`
	Memo         string  `json:"memo,omitempty"`
}

// SupActivitySummary lists recent SUP ledger transfers for an HMC-format address.
func (s *Service) SupActivitySummary(ctx context.Context, address string, windowHours, recentLimit int) (WalletActivitySummary, error) {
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

	recent := make([]WalletTransferEvent, 0, recentLimit)
	var totalRecv, totalSent uint64
	var txWindow int64

	rows, err := s.db.QueryContext(ctx,
		`SELECT tx_hash, from_address, to_address, amount_units, fee_units, applied_at, tx_json
		 FROM sup_tx_history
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
		peer := strings.TrimSpace(fromAddr)

		if strings.EqualFold(strings.TrimSpace(toAddr), addr) {
			totalRecv += amountUnits
			if len(recent) < recentLimit {
				recent = append(recent, WalletTransferEvent{
					TxHash:       txHash,
					Direction:    "in",
					Counterparty: peer,
					AmountHMC:    UnitsToSUP(amountUnits),
					AmountUnits:  amountUnits,
					FeeHMC:       UnitsToSUP(feeUnits),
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
			peer = strings.TrimSpace(toAddr)
			if len(recent) < recentLimit {
				recent = append(recent, WalletTransferEvent{
					TxHash:       txHash,
					Direction:    "out",
					Counterparty: peer,
					AmountHMC:    UnitsToSUP(amountUnits),
					AmountUnits:  amountUnits,
					FeeHMC:       UnitsToSUP(feeUnits),
					AppliedUnix:  appliedAt,
					Memo:         memoStr,
				})
			}
		}
	}
	if err := rows.Err(); err != nil {
		return WalletActivitySummary{}, err
	}

	return WalletActivitySummary{
		Address:          addr,
		WindowHours:      windowHours,
		NowUnix:          nowUnix,
		TotalReceivedHMC: UnitsToSUP(totalRecv),
		TotalSentHMC:     UnitsToSUP(totalSent),
		TotalNetHMC:      UnitsToSUP(totalRecv) - UnitsToSUP(totalSent),
		TxCountWindow:    txWindow,
		Recent:           recent,
	}, nil
}

func supMintMemoFromHistoryJSON(txJSON string) string {
	var row struct {
		Op   string `json:"op"`
		Memo string `json:"memo"`
	}
	if err := json.Unmarshal([]byte(txJSON), &row); err != nil {
		return ""
	}
	if strings.EqualFold(strings.TrimSpace(row.Op), "mint_sup") {
		return strings.TrimSpace(row.Memo)
	}
	var legacy struct {
		Memo string `json:"memo"`
	}
	_ = json.Unmarshal([]byte(txJSON), &legacy)
	return strings.TrimSpace(legacy.Memo)
}

func supPoolMintSettlementMemo(memo string) bool {
	m := strings.ToLower(strings.TrimSpace(memo))
	return strings.HasPrefix(m, "worker_sup_settlement") || strings.HasPrefix(m, "worker_settlement")
}

// SupWalletEarningsSummary buckets on-chain SUP history (transfers + mint credits).
func (s *Service) SupWalletEarningsSummary(ctx context.Context, address string, windowHours, bucketSec int) (WalletEarningsSummary, error) {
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
		 FROM sup_tx_history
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
		var fromAddr, toAddr, txJSON string
		var amountUnits, feeUnits uint64
		var appliedAt int64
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
			memo := supMintMemoFromHistoryJSON(txJSON)
			if supPoolMintSettlementMemo(memo) {
				a.SettledOutUnits += amountUnits
				settledWindow += amountUnits
				if appliedAt >= dailyStart {
					settled24 += amountUnits
				}
			}
		}
		if strings.EqualFold(strings.TrimSpace(fromAddr), addr) {
			spend := amountUnits + feeUnits
			if spend < amountUnits {
				spend = amountUnits
			}
			a.SentUnits += spend
			totalSent += spend
			if appliedAt >= dailyStart {
				sent24 += spend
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
		recv := UnitsToSUP(a.ReceivedUnits)
		sent := UnitsToSUP(a.SentUnits)
		buckets = append(buckets, WalletEarningsBucket{
			BucketUnix:    k,
			ReceivedHMC:   recv,
			SentHMC:       sent,
			NetHMC:        recv - sent,
			SettledOutHMC: UnitsToSUP(a.SettledOutUnits),
			TxCount:       a.TxCount,
		})
	}

	return WalletEarningsSummary{
		Address:             addr,
		WindowHours:         windowHours,
		BucketSec:           bucketSec,
		NowUnix:             nowUnix,
		TotalReceivedHMC:    UnitsToSUP(totalRecv),
		TotalSentHMC:        UnitsToSUP(totalSent),
		TotalNetHMC:         UnitsToSUP(totalRecv) - UnitsToSUP(totalSent),
		Received24hHMC:      UnitsToSUP(recv24),
		Sent24hHMC:          UnitsToSUP(sent24),
		Net24hHMC:           UnitsToSUP(recv24) - UnitsToSUP(sent24),
		SettledOut24hHMC:    UnitsToSUP(settled24),
		TxCount24h:          tx24,
		SettledOutWindowHMC: UnitsToSUP(settledWindow),
		TxCountWindow:       txWindow,
		Buckets:             buckets,
	}, nil
}
