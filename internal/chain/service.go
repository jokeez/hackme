package chain

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hackme/internal/block"
	"hackme/internal/nodecrypto"
)

var ErrGenesisExists = errors.New("genesis already initialized")
var ErrEconomicInvariant = errors.New("economic invariant violation")

// Service coordinates chain state and SQLite persistence.
type Service struct {
	mu           sync.Mutex
	db           *sql.DB
	artifactRoot string // wasm_artifact_path resolves under here (see DefaultArtifactRoot)
	signer       *nodecrypto.Signer
	// networkTip is the last known canonical / display tip (followers often have local tip 0).
	// Used for Economics v2 fee eras when opening Dig/Hunt/order escrow so tipHeight=0 does not skip v2 fees.
	networkTip atomic.Uint64
}

// SetNetworkTipHeight records the canonical tip for fee-era selection on pool followers / desktop.
// Safe to call from status/wallet overlay paths; never regresses a higher tip.
func (s *Service) SetNetworkTipHeight(h uint64) {
	if s == nil || h == 0 {
		return
	}
	for {
		cur := s.networkTip.Load()
		if h <= cur {
			return
		}
		if s.networkTip.CompareAndSwap(cur, h) {
			return
		}
	}
}

// localTipHeight reads MAX(block_index) from SQLite (0 when empty / follower without blocks).
func (s *Service) localTipHeight(ctx context.Context) uint64 {
	if s == nil || s.db == nil {
		return 0
	}
	var maxIdx sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(block_index) FROM blocks`).Scan(&maxIdx); err != nil || !maxIdx.Valid || maxIdx.Int64 < 0 {
		return 0
	}
	return uint64(maxIdx.Int64)
}

// FeeEraTipHeight is the tip used for Economics v2 burn/platform fee selection.
// Prefers the higher of local ledger tip and SetNetworkTipHeight (canonical) so desktop
// followers with tip_height=0 still apply post-activation Dig/Hunt fees.
func (s *Service) FeeEraTipHeight(ctx context.Context) uint64 {
	if s == nil {
		return 0
	}
	local := s.localTipHeight(ctx)
	net := s.networkTip.Load()
	if local >= net {
		return local
	}
	return net
}

const (
	metaTotalMintedHMC   = "econ_total_minted_hmc"
	metaTotalBurnedHMC   = "econ_total_burned_hmc"
	metaTotalMintedUnits = "econ_total_minted_units"
	metaTotalBurnedUnits = "econ_total_burned_units"
	metaOrderEscrowUnits = "econ_order_escrow_units"
)

func New(db *sql.DB) *Service {
	if err := validateLockedPolicy(); err != nil {
		panic(err)
	}
	return &Service{
		db:           db,
		artifactRoot: DefaultArtifactRoot(),
	}
}

func NewWithSigner(db *sql.DB, signer *nodecrypto.Signer) *Service {
	s := New(db)
	s.signer = signer
	return s
}

// walletRebindDisabled is true on a follower witness. A witness that opens a
// copy of the hub ledger has its own signing key; moving the hub wallet balance
// onto that key splits account state from the committed blocks.
func walletRebindDisabled() bool {
	if envFlag("HACKME_SKIP_WALLET_REBIND") {
		return true
	}
	return envFlag("HACKME_P2P_SYNC_STATE_REPLAY_ENABLED")
}

func envFlag(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// RebindWalletToSigner aligns primary wallet ownership with the active signer.
// It migrates wallet units from old wallet account to signer account atomically.
func (s *Service) RebindWalletToSigner(ctx context.Context) error {
	if walletRebindDisabled() {
		return nil
	}
	if s.signer == nil {
		return nil
	}
	signerAddr := strings.TrimSpace(s.signer.Address())
	if signerAddr == "" {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var walletAddr string
	var walletUnits uint64
	if err := tx.QueryRowContext(ctx, `SELECT address, balance_units FROM wallet WHERE id = 1`).Scan(&walletAddr, &walletUnits); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	walletAddr = strings.TrimSpace(walletAddr)
	if walletAddr == "" || walletAddr == signerAddr {
		return nil
	}

	var oldBal uint64
	if err := tx.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address = ?`, walletAddr).Scan(&oldBal); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("wallet address account missing for rebind: %s", walletAddr)
		}
		return err
	}
	sourceUnits := oldBal
	if sourceUnits > walletUnits {
		sourceUnits = walletUnits
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE accounts SET balance_units = balance_units - ?, updated_at = strftime('%s','now') WHERE address = ?`,
		sourceUnits, walletAddr); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO accounts (address, balance_units, next_nonce, updated_at) VALUES (?, ?, 0, strftime('%s','now'))
		 ON CONFLICT(address) DO UPDATE SET balance_units=accounts.balance_units + excluded.balance_units, updated_at=excluded.updated_at`,
		signerAddr, sourceUnits); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE wallet SET address = ?, balance_units = ?, balance_hmc = ? WHERE id = 1`,
		signerAddr, sourceUnits, UnitsToHMC(sourceUnits)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return nil
}

// WasmCheckFromManifestJSON resolves wasm_check_hex or wasm_artifact_path + artifact_hash.
func (s *Service) WasmCheckFromManifestJSON(manifestJSON []byte) ([]byte, error) {
	return ResolveWasmCheckFromManifest(manifestJSON, s.artifactRoot)
}

// SchemaVersion returns SQLite PRAGMA user_version (set by store migrations).
func (s *Service) SchemaVersion(ctx context.Context) (int, error) {
	var v int
	err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v)
	return v, err
}

// Economics returns emission/burn counters from meta.
func (s *Service) Economics(ctx context.Context) (EconomicsSnapshot, error) {
	mintedUnits, burnedUnits, err := s.econTotalsUnits(ctx, s.db)
	if err != nil {
		return EconomicsSnapshot{}, err
	}
	minted := UnitsToHMC(mintedUnits)
	burned := UnitsToHMC(burnedUnits)
	// Circulating is what accounts actually hold plus the HMC this chain holds in
	// order escrow — deliberately not minted-burned.
	//
	// The pre-Economics-v2 order path books a "counter-only" burn (order_tasks.go:
	// "v1: counter-only burn (no units leave any balance)"): it raises the burn
	// counter without debiting anybody. So minted-burned reports less coin than
	// exists, by exactly the sum of those bookings — 61.48985163 HMC at height
	// 600,356, unchanged since Economics v2 took over the order path, and every
	// unit of it is sitting in somebody's balance. Publishing minted-burned told
	// readers the supply was smaller than it is.
	//
	// Escrow is in the sum because the chain is holding that coin on someone's
	// behalf: it left an account but it has not been burned, and it comes back as
	// payouts or refunds. Both escrow pools count — the order counter and open
	// campaign escrow. Campaign escrow was missing here until 2026-12-04, which
	// made funding a campaign read as coin disappearing.
	//
	// Both figures stay in the payload: total_minted_hmc and total_burned_hmc are
	// still the raw counters, and supply_counter_delta_hmc below is the difference,
	// so anyone who recomputes minted-burned can see why it disagrees instead of
	// concluding the books are being massaged. The 61.48985163 HMC piece of that
	// difference is removed once, inside the block at
	// HACKME_PHANTOM_BURN_REVERSAL_HEIGHT, on every node that applies it.
	circUnits, err := s.circulatingUnits(ctx, s.db)
	if err != nil {
		return EconomicsSnapshot{}, err
	}
	circ := UnitsToHMC(circUnits)
	counterDelta := circ - (minted - burned)
	remain := MaxSupplyHMC - minted
	if remain < 0 {
		remain = 0
	}
	tipH := s.FeeEraTipHeight(ctx)
	maxSupply := MaxSupplyHMC
	mintRemain := remain
	// Economics v2: no hard-cap fiction in the live snapshot (RFC §3.1).
	if EconomicsV2ActiveForIndex(tipH + 1) {
		maxSupply = 0
		mintRemain = 0
	}
	return EconomicsSnapshot{
		MaxSupplyHMC:  maxSupply,
		TotalMinted:   minted,
		TotalBurned:   burned,
		Circulating:   circ,
		CounterDelta:  counterDelta,
		MintRemaining: mintRemain,
		BurnRateOrder: OrderBurnRateAt(tipH),
		OrderFeeRate:  OrderPlatformFeeRateAt(tipH),
		NetFeeBurn:    NetworkFeeBurnShare,
		NetFeeDev:     NetworkFeeDevShare,
		DevFeeAddress: DevFeeAddress,
		PolicyHash:    lockedPolicyHash(),
	}, nil
}

// circulatingUnits returns every HMC unit that exists and is owed to somebody:
// the sum of account balances plus every escrow pool the chain holds against paid
// orders, campaigns and HMS market storage. This is the quantity
// scripts/check_invariants.sh reconciles against
// the mint and burn counters, so the published figure and the hourly invariant
// now agree on what "circulating" means.
func (s *Service) circulatingUnits(ctx context.Context, q queryRowContext) (uint64, error) {
	// COALESCE makes the sum non-NULL on an empty table, so a plain int64 is enough.
	var balance int64
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(SUM(balance_units), 0) FROM accounts`).Scan(&balance); err != nil {
		return 0, err
	}
	if balance < 0 {
		return 0, fmt.Errorf("chain: negative account balance total %d", balance)
	}
	escrowUnits, err := s.metaUint(ctx, q, metaOrderEscrowUnits, 0)
	if err != nil {
		return 0, err
	}
	campaignUnits, err := s.openCampaignEscrowUnits(ctx, q)
	if err != nil {
		return 0, err
	}
	// The HMS market escrow pool holds HMC paid for pending market storage. Like the
	// order and campaign pools it is coin that exists and is owed, so it belongs in
	// circulating; omitting it would read as supply drift the moment that path is used.
	hmsEscrowUnits, err := s.metaUint(ctx, q, metaHMSMarketEscrowUnits, 0)
	if err != nil {
		return 0, err
	}
	return uint64(balance) + escrowUnits + campaignUnits + hmsEscrowUnits, nil
}

// openCampaignEscrowUnits is the HMC this chain holds for campaigns that have
// not closed.
//
// Funding a campaign debits accounts (fuzz_escrow.go: "Dual-ledger: wallet +
// accounts must both debit (same invariant as order escrow)") and parks the
// units in fuzz_campaign_escrow. Unlike the order path it never touches
// metaOrderEscrowUnits, so leaving this term out made every open campaign look
// like coin that had vanished: on 2026-12-03 funding one 18 HMC Hunt campaign
// moved the ledger invariant by exactly -18.00000000 HMC and the hourly watch
// failed for eleven hours on money that was never missing.
//
// Only 'closed' is terminal. finalizeFuzzEscrow refunds the unused run pool and
// the unused bounty to the wallet and then sets 'closed', without adding the
// refund to runs_paid_units — so for a closed row budget-minus-paid is already
// back in an account and counting it here would double it. 'bounty_paid' still
// holds the rest of the run pool, so it stays in.
func (s *Service) openCampaignEscrowUnits(ctx context.Context, q queryRowContext) (uint64, error) {
	var open int64
	err := q.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(
			budget_units - runs_paid_units - bounty_paid_units
				- crash_bonus_paid_units - refunded_bounty_units
		), 0)
		FROM fuzz_campaign_escrow
		WHERE status <> 'closed'`).Scan(&open)
	if err != nil {
		// Deliberately not tolerated: store.Open creates fuzz_campaign_escrow
		// unconditionally, so a failure here is a real fault, and defaulting to
		// zero would publish escrowed coin as missing - the bug this fixes.
		return 0, err
	}
	if open < 0 {
		return 0, fmt.Errorf("chain: negative open campaign escrow total %d", open)
	}
	return uint64(open), nil
}

// PolicyHash returns the consensus-locked economics policy fingerprint.
func (s *Service) PolicyHash() string {
	return lockedPolicyHash()
}

func (s *Service) HasGenesis(ctx context.Context) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM blocks WHERE block_index = 0`).Scan(&n)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// InitGenesis creates block #0 with minerAddress in the block header (node signer display).
// When GenesisRewardHMC > 0, that amount is minted to DevFeeAddress (treasury); the primary wallet row
// stays minerAddress with zero balance until PoH/order credits (unless miner == DevFeeAddress).
func (s *Service) InitGenesis(ctx context.Context, minerAddress string) (*block.Block, float64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var exists int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM blocks WHERE block_index = 0`).Scan(&exists); err != nil {
		return nil, 0, err
	}
	if exists > 0 {
		return nil, 0, ErrGenesisExists
	}

	miner := strings.TrimSpace(minerAddress)
	if miner == "" {
		return nil, 0, fmt.Errorf("genesis: empty miner address")
	}
	treasury := strings.TrimSpace(DevFeeAddress)
	reward := block.GenesisRewardHMC
	rewardUnits := HMCToUnits(reward)
	if rewardUnits > 0 && treasury == "" {
		return nil, 0, fmt.Errorf("genesis: empty DevFeeAddress for treasury mint")
	}

	b := block.NewGenesisBlock(miner)
	if err := s.attachBlockSignature(b); err != nil {
		return nil, 0, err
	}
	if err := verifyBlockIntegrityAndSignature(b); err != nil {
		return nil, 0, err
	}
	raw, err := json.Marshal(b)
	if err != nil {
		return nil, 0, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO blocks (block_index, hash, prev_hash, json) VALUES (?,?,?,?)`,
		b.Index, b.Hash, b.PrevHash, string(raw)); err != nil {
		return nil, 0, err
	}
	walletBal := 0.0
	walletUnits := uint64(0)
	minerAcctUnits := uint64(0)
	treasuryAcctUnits := uint64(0)
	if rewardUnits > 0 {
		if treasury == miner {
			walletBal = reward
			walletUnits = rewardUnits
			minerAcctUnits = rewardUnits
		} else {
			treasuryAcctUnits = rewardUnits
		}
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO wallet (id, address, balance_hmc, balance_units) VALUES (1, ?, ?, ?)`,
		miner, walletBal, walletUnits); err != nil {
		return nil, 0, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO accounts (address, balance_units, next_nonce, updated_at) VALUES (?, ?, 0, strftime('%s','now'))
		 ON CONFLICT(address) DO UPDATE SET balance_units=excluded.balance_units, updated_at=excluded.updated_at`,
		miner, minerAcctUnits); err != nil {
		return nil, 0, err
	}
	if treasuryAcctUnits > 0 {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO accounts (address, balance_units, next_nonce, updated_at) VALUES (?, ?, 0, strftime('%s','now'))
			 ON CONFLICT(address) DO UPDATE SET balance_units=excluded.balance_units, updated_at=excluded.updated_at`,
			treasury, treasuryAcctUnits); err != nil {
			return nil, 0, err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES ('tip_hash', ?)`, b.Hash); err != nil {
		return nil, 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES ('chain_id', ?)`, block.ChainID); err != nil {
		return nil, 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES ('poh_target_mod', ?)`, strconv.FormatUint(DefaultPoHTargetMod, 10)); err != nil {
		return nil, 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES (?, ?)`, metaTotalMintedHMC, strconv.FormatFloat(block.GenesisRewardHMC, 'f', -1, 64)); err != nil {
		return nil, 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES (?, ?)`, metaTotalBurnedHMC, "0"); err != nil {
		return nil, 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES (?, ?)`, metaTotalMintedUnits, strconv.FormatUint(HMCToUnits(block.GenesisRewardHMC), 10)); err != nil {
		return nil, 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES (?, ?)`, metaTotalBurnedUnits, "0"); err != nil {
		return nil, 0, err
	}
	if err := s.checkEconomicInvariants(ctx, tx); err != nil {
		return nil, 0, err
	}
	if err := tx.Commit(); err != nil {
		return nil, 0, err
	}
	return b, block.GenesisRewardHMC, nil
}

// Wallet returns primary wallet row.
func (s *Service) Wallet(ctx context.Context) (address string, balance float64, err error) {
	var units uint64
	err = s.db.QueryRowContext(ctx, `SELECT address, balance_units FROM wallet WHERE id = 1`).Scan(&address, &units)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, nil
	}
	if err != nil {
		return "", 0, err
	}
	var accountUnits uint64
	if qerr := s.db.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address = ?`, strings.TrimSpace(address)).Scan(&accountUnits); qerr == nil {
		units = accountUnits
	} else if !errors.Is(qerr, sql.ErrNoRows) {
		return "", 0, qerr
	}
	return address, UnitsToHMC(units), err
}

// MirrorWalletRowFromAccounts copies accounts.balance_units into wallet id=1 so direct SQL / legacy readers match Transfer ledger.
func (s *Service) MirrorWalletRowFromAccounts(ctx context.Context) error {
	var addr string
	if err := s.db.QueryRowContext(ctx, `SELECT address FROM wallet WHERE id = 1`).Scan(&addr); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	addr = strings.TrimSpace(addr)
	var au uint64
	if err := s.db.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address = ?`, addr).Scan(&au); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	hmc := UnitsToHMC(au)
	_, err := s.db.ExecContext(ctx, `UPDATE wallet SET balance_units = ?, balance_hmc = ? WHERE id = 1`, au, hmc)
	return err
}

// Tip returns max block index and tip hash (0, "" if chain empty).
func (s *Service) Tip(ctx context.Context) (height uint64, hash string, err error) {
	var maxIdx sql.NullInt64
	var tip sql.NullString
	err = s.db.QueryRowContext(ctx, `SELECT MAX(block_index), (SELECT hash FROM blocks ORDER BY block_index DESC LIMIT 1) FROM blocks`).Scan(&maxIdx, &tip)
	if err != nil {
		return 0, "", err
	}
	if maxIdx.Valid {
		height = uint64(maxIdx.Int64)
	}
	if tip.Valid {
		hash = tip.String
	}
	return height, hash, nil
}

// TipFast reads tip via meta tip_hash (point lookup). Prefer for hot /api/status under mining write load.
func (s *Service) TipFast(ctx context.Context) (height uint64, hash string, err error) {
	var tipHash string
	err = s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'tip_hash'`).Scan(&tipHash)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, "", nil
		}
		return 0, "", err
	}
	tipHash = strings.TrimSpace(tipHash)
	if tipHash == "" {
		return 0, "", nil
	}
	var idx sql.NullInt64
	err = s.db.QueryRowContext(ctx, `SELECT block_index FROM blocks WHERE hash = ?`, tipHash).Scan(&idx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, tipHash, nil
		}
		return 0, "", err
	}
	if idx.Valid {
		height = uint64(idx.Int64)
	}
	return height, tipHash, nil
}

// ListBlocks returns last `limit` blocks oldest-first.
func (s *Service) ListBlocks(ctx context.Context, limit int) ([]json.RawMessage, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 500 {
		limit = 500
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT json FROM blocks ORDER BY block_index DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out [][]byte
	for rows.Next() {
		var js string
		if err := rows.Scan(&js); err != nil {
			return nil, err
		}
		out = append(out, []byte(js))
	}
	// reverse to oldest-first
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	raw := make([]json.RawMessage, len(out))
	for i := range out {
		raw[i] = json.RawMessage(out[i])
	}
	return raw, rows.Err()
}

// ListBlocksFromHeight returns up to `limit` blocks with block_index >= minHeight, oldest-first.
// Used by P2P sync to anchor an empty follower with genesis (block 0) before tail replay.
func (s *Service) ListBlocksFromHeight(ctx context.Context, minHeight uint64, limit int) ([]json.RawMessage, error) {
	if err := CheckSQLiteBlockHeight(minHeight); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 500 {
		limit = 500
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT json FROM blocks WHERE block_index >= ? ORDER BY block_index ASC LIMIT ?`,
		minHeight, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][]byte
	for rows.Next() {
		var js string
		if err := rows.Scan(&js); err != nil {
			return nil, err
		}
		out = append(out, []byte(js))
	}
	raw := make([]json.RawMessage, len(out))
	for i := range out {
		raw[i] = json.RawMessage(out[i])
	}
	return raw, rows.Err()
}

// BlockHeader is a lightweight projection of a block for sync preview: the
// fields needed to chain-validate a tail (index/hash/prev_hash) plus the
// tx_set_root and timestamp, without the full TxSet body. The whole point is
// that a syncing peer can plan a pull from these alone, so the transfer never
// carries committed-set bytes and cannot be truncated by a read cap the way a
// full-block preview could once economy-in-block makes blocks large.
type BlockHeader struct {
	Index     uint64 `json:"index"`
	Hash      string `json:"hash"`
	PrevHash  string `json:"prev_hash"`
	TxSetRoot string `json:"tx_set_root,omitempty"`
	Timestamp int64  `json:"timestamp_unix"`
}

// ListBlockHeadersFromHeight returns header-only projections (no TxSet) for
// blocks at or above minHeight, ascending. It projects via json_extract so the
// server never materializes the committed-set bytes into Go memory for a
// preview request.
func (s *Service) ListBlockHeadersFromHeight(ctx context.Context, minHeight uint64, limit int) ([]BlockHeader, error) {
	if err := CheckSQLiteBlockHeight(minHeight); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 512 {
		limit = 512
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT block_index,
		        json_extract(json, '$.hash'),
		        json_extract(json, '$.prev_hash'),
		        json_extract(json, '$.tx_set_root'),
		        CAST(json_extract(json, '$.timestamp_unix') AS INTEGER)
		   FROM blocks WHERE block_index >= ? ORDER BY block_index ASC LIMIT ?`,
		minHeight, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	// No capacity hint from the (user-derived) limit — the SQL LIMIT already bounds the row
	// count, and feeding the request value into make() is an uncontrolled-allocation footgun.
	var out []BlockHeader
	for rows.Next() {
		var (
			h       BlockHeader
			hash    sql.NullString
			prev    sql.NullString
			root    sql.NullString
			tsValue sql.NullInt64
		)
		if err := rows.Scan(&h.Index, &hash, &prev, &root, &tsValue); err != nil {
			return nil, err
		}
		h.Hash = strings.TrimSpace(hash.String)
		h.PrevHash = strings.TrimSpace(prev.String)
		h.TxSetRoot = strings.TrimSpace(root.String)
		h.Timestamp = tsValue.Int64
		out = append(out, h)
	}
	return out, rows.Err()
}

// ChainID reads stored chain id meta.
func (s *Service) ChainID(ctx context.Context) string {
	var v string
	_ = s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'chain_id'`).Scan(&v)
	if v == "" {
		return block.ChainID
	}
	return v
}

// GenesisBlock returns block 0 JSON for mining status.
func (s *Service) GenesisBlock(ctx context.Context) (*block.Block, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT json FROM blocks WHERE block_index = 0`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var b block.Block
	if err := json.Unmarshal([]byte(raw), &b); err != nil {
		return nil, err
	}
	return &b, nil
}

// AppendMiningReward adds HMC to the primary wallet (MVP PoH payout).
func (s *Service) AppendMiningReward(ctx context.Context, delta float64) error {
	du := HMCToUnits(delta)
	_, err := s.db.ExecContext(ctx, `UPDATE wallet SET balance_units = balance_units + ?, balance_hmc = (balance_units + ?) / ? WHERE id = 1`, du, du, float64(UnitsPerHMC))
	return err
}

// PoHTargetMod returns the active PoH modulus from meta (default if row missing).
func (s *Service) PoHTargetMod(ctx context.Context) (uint64, error) {
	// Emergency anti-stall path: if no PoH block is appended for a while, gradually
	// ease target_mod so the network can recover without waiting for a lucky hit.
	// This keeps the 30s target practical after abrupt hashrate drops.
	s.mu.Lock()
	defer s.mu.Unlock()
	var tipIdx sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(block_index) FROM blocks`).Scan(&tipIdx); err == nil && tipIdx.Valid {
		if next := uint64(tipIdx.Int64) + 1; ASERTActiveForIndex(next) {
			// ASERT: no wall-clock stall easing (it lived in meta, outside blocks, and could
			// not be reproduced by followers); the schedule itself eases a slow chain.
			return asertModForIndexQ(ctx, s.db, next)
		}
	}
	mod, err := s.poHTargetModFromDB(ctx, s.db)
	if err != nil {
		return 0, err
	}
	const minStallSec = PoHRetargetTargetSec * 2
	now := time.Now().Unix()
	var tipRaw string
	if err := s.db.QueryRowContext(ctx, `SELECT json FROM blocks ORDER BY block_index DESC LIMIT 1`).Scan(&tipRaw); err != nil {
		return mod, nil
	}
	var tip block.Block
	if err := json.Unmarshal([]byte(tipRaw), &tip); err != nil {
		return mod, nil
	}
	stallSec := now - tip.Timestamp
	if stallSec < minStallSec {
		return mod, nil
	}
	var lastAdjRaw string
	lastAdj := int64(0)
	if err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'poh_target_emergency_last_unix'`).Scan(&lastAdjRaw); err == nil {
		if v, e := strconv.ParseInt(strings.TrimSpace(lastAdjRaw), 10, 64); e == nil && v > 0 {
			lastAdj = v
		}
	}
	// Avoid adjusting on every hot poll path call.
	if now-lastAdj < 10 {
		return mod, nil
	}
	next := ClampPoHTargetMod(RetargetMicroStep(mod, stallSec, PoHRetargetTargetSec))
	if next >= mod {
		// Only ease during stall; do not harden here.
		_, _ = s.db.ExecContext(ctx,
			`INSERT INTO meta (key, value) VALUES ('poh_target_emergency_last_unix', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
			strconv.FormatInt(now, 10))
		return mod, nil
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO meta (key, value) VALUES ('poh_target_mod', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		strconv.FormatUint(next, 10)); err != nil {
		return mod, nil
	}
	_, _ = s.db.ExecContext(ctx,
		`INSERT INTO meta (key, value) VALUES ('poh_target_emergency_last_unix', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		strconv.FormatInt(now, 10))
	return next, nil
}

// AppendPoHBlock inserts the next block after a valid PoH solution, updates tip meta,
// credits reward, and sets meta poh_target_mod for the next round via retargeting.
// orderTaskID, when non-empty, must match an open row in tasks; progress is bumped in the same DB transaction.
func (s *Service) AppendPoHBlock(ctx context.Context, minerAddress string, nonce, eval uint64, rewardHMC float64, targetMod uint64, orderTaskID string) (*block.Block, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if rewardHMC < 0 {
		return nil, errors.New("chain: negative reward is not allowed")
	}
	var tipHash string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'tip_hash'`).Scan(&tipHash)
	if err != nil {
		return nil, err
	}

	var prevJSON string
	if err := s.db.QueryRowContext(ctx, `SELECT json FROM blocks WHERE hash = ?`, tipHash).Scan(&prevJSON); err != nil {
		return nil, err
	}
	var prev block.Block
	if err := json.Unmarshal([]byte(prevJSON), &prev); err != nil {
		return nil, err
	}

	var maxIdx sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(block_index) FROM blocks`).Scan(&maxIdx); err != nil {
		return nil, err
	}
	if !maxIdx.Valid {
		return nil, errors.New("chain: empty (genesis required)")
	}
	nextIdx := uint64(maxIdx.Int64) + 1
	if err := CheckSQLiteBindUint64(nextIdx); err != nil {
		return nil, fmt.Errorf("chain: next block index out of supported range")
	}
	if err := CheckSQLiteBindUint64(nonce); err != nil {
		return nil, fmt.Errorf("chain: found_nonce out of supported range")
	}

	orderTaskID = strings.TrimSpace(orderTaskID)
	asertActive := ASERTActiveForIndex(nextIdx)
	if asertActive {
		// ASERT: M is a pure function of headers — orders and plain blocks alike must match it.
		want, err := asertModForIndexQ(ctx, s.db, nextIdx)
		if err != nil {
			return nil, err
		}
		if targetMod != want {
			return nil, fmt.Errorf("chain: poh target mod mismatch (asert %d, submitted %d)", want, targetMod)
		}
	} else {
		metaMod, err := s.poHTargetModFromDB(ctx, s.db)
		if err != nil {
			return nil, err
		}
		if orderTaskID == "" {
			if targetMod != metaMod {
				return nil, fmt.Errorf("chain: poh target mod mismatch (chain %d, submitted %d)", metaMod, targetMod)
			}
		} else {
			// Pool order solve: SubmitOrderPoHSolve already forced canonical chain Mod;
			// targetMod here is that canonical value (lease M from the pool is not trusted).
			targetMod = ClampPoHTargetMod(targetMod)
		}
	}
	if err := validatePoHSubmission(nextIdx, nonce, eval, targetMod, tipHash, minerAddress); err != nil {
		return nil, err
	}

	now := time.Now().Unix()
	var nextMod uint64
	w := uint64(PoHRetargetWindowBlocks)
	if nextIdx >= w && nextIdx%w == 0 {
		anchorIdx := nextIdx - w
		var anchorRaw string
		if err := s.db.QueryRowContext(ctx, `SELECT json FROM blocks WHERE block_index = ?`, anchorIdx).Scan(&anchorRaw); err != nil {
			return nil, err
		}
		var anchorB block.Block
		if err := json.Unmarshal([]byte(anchorRaw), &anchorB); err != nil {
			return nil, err
		}
		actualSec := now - anchorB.Timestamp
		if actualSec < 1 {
			actualSec = 1
		}
		idealSec := PoHRetargetWindowBlocks * PoHRetargetTargetSec
		nextMod = RetargetWindow(targetMod, actualSec, idealSec)
		nextMod = ClampPoHTargetMod(nextMod)
	} else {
		// Faster bounded adaptation between full retarget windows.
		lastDeltaSec := now - prev.Timestamp
		if lastDeltaSec < 1 {
			lastDeltaSec = 1
		}
		nextMod = RetargetMicroStep(targetMod, lastDeltaSec, PoHRetargetTargetSec)
		nextMod = ClampPoHTargetMod(nextMod)
	}

	b := block.NewPoHBlock(
		nextIdx,
		tipHash,
		minerAddress,
		nonce,
		eval,
		targetMod,
		orderTaskID,
		PoHFormulaLabelForIndex(nextIdx),
	)
	if asertActive && b.Timestamp < prev.Timestamp {
		// ASERT reads the schedule from header timestamps: never let them run backwards
		// (clock step on the node); validators reject a decreasing timestamp.
		b.Timestamp = prev.Timestamp
		b.SetHash()
	}
	if EconomicsV2ActiveForIndex(nextIdx) {
		// v2 header: network id + subsidy recipient are signed with the block.
		if s.signer == nil {
			return nil, fmt.Errorf("%w: node signer required to produce v2 blocks", ErrV2Header)
		}
		b.ChainID = ResolvedV2ChainID()
		if orderTaskID == "" {
			if err := s.db.QueryRowContext(ctx, `SELECT address FROM wallet WHERE id = 1`).Scan(&b.RewardTo); err != nil {
				return nil, err
			}
			b.RewardTo = strings.TrimSpace(b.RewardTo)
		}
		b.SetHash()
	}
	if ASERTActiveForIndex(nextIdx + 1) {
		nm, err := asertModAfterQ(ctx, s.db, nextIdx, b.Timestamp)
		if err != nil {
			return nil, err
		}
		nextMod = nm
	}
	if TxSetActiveForIndex(nextIdx) {
		// At/above the tx-set activation height the block commits its transfer set: order the
		// mempool candidates deterministically, carry the bodies in the block and fold the merkle
		// root into the header hash (before signing). Below activation this is skipped and the
		// fields stay empty, so hashes are unchanged.
		pend, err := s.loadPendingTransfersForProducer(ctx, DefaultTransferMaxBatch)
		if err != nil {
			return nil, err
		}
		// Tier 1: HMC transfers in step-2 order. HMS/SUP transfer tiers come later; the set is a
		// typed BlockTx list under one root.
		tier, err := committedTransferTier(orderTransfersForBlock(pend))
		if err != nil {
			return nil, err
		}
		// Tier 2: HMS transfers (own fee DESC, tx_hash ASC). Carried at/above the tx-set activation
		// height so HMS stops being block-triggered-only like HMC transfers did in step 2.
		hmsTier, err := s.hmsTransferTier(ctx)
		if err != nil {
			return nil, err
		}
		tier = append(tier, hmsTier...)
		// Tier 3: SUP transfers (own fee DESC, tx_hash ASC).
		supTier, err := s.supTransferTier(ctx)
		if err != nil {
			return nil, err
		}
		tier = append(tier, supTier...)
		// At/above the economy activation height, append the economy tier (order_create, …) drained
		// from the economy pool, ordered by tx_hash. Below it the economy tier is empty.
		var v2 []BlockTx
		if EconomyInBlockActiveForIndex(nextIdx) {
			econ, err := s.economyTier(ctx)
			if err != nil {
				return nil, err
			}
			v2, err = s.escrowOpenV2ProducerTier(ctx, nextIdx, tier, econ)
			if err != nil {
				return nil, err
			}
			if len(v2) > 0 {
				econ = orderBlockTxs(append(econ, v2...))
			}
			tier = append(tier, econ...)
		}
		// Bound the block's encoded committed set so it stays fetchable under the 8 MiB p2p limit;
		// entries beyond the budget remain pending for a later block. Producer-only selection — the
		// root is computed over exactly what ships, so this does not affect follower verification.
		tier, err = truncateCommittedSetToBudget(tier)
		if err != nil {
			return nil, err
		}
		for _, bt := range v2 {
			if !committedSetContains(tier, bt) {
				return nil, fmt.Errorf("chain: selected escrow v2 dropped by block budget")
			}
		}
		set, err := encodeCommittedSet(tier)
		if err != nil {
			return nil, err
		}
		root, err := committedSetRoot(tier)
		if err != nil {
			return nil, err
		}
		b.TxSet = set
		b.TxSetRoot = root
		b.SetHash()
	}
	if err := s.attachBlockSignature(b); err != nil {
		return nil, err
	}
	if err := verifyBlockIntegrityAndSignature(b); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(b)
	if err != nil {
		return nil, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.checkV2ActivationGuardTx(ctx, tx, nextIdx); err != nil {
		return nil, err
	}
	if err := s.lockEconomicsV2ActivationTx(ctx, tx); err != nil {
		return nil, err
	}
	// The producer (hub) may pin its own key when no HACKME_CHAIN_AUTHORITY_PUBKEY is set.
	if err := s.lockAuthorityPubKeyTx(ctx, tx, true); err != nil {
		return nil, err
	}
	if err := s.validateV2HeaderQ(ctx, tx, b, orderTaskID); err != nil {
		return nil, err
	}
	// Determinism: expire order tasks (which refund escrow and credit balances) against
	// the committed block timestamp, exactly as ImportPoHBlock / genesis resync does.
	// Keying this off the producer's wall clock let the producer refund a different set
	// of overdue orders than every follower for the same block -> divergent escrow and
	// balances, and a resync that could not reproduce the live ledger.
	blockTime := b.Timestamp
	if blockTime <= 0 {
		blockTime = now
	}
	if _, err := s.expireOpenOrderTasksTx(ctx, tx, blockTime); err != nil {
		return nil, err
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO blocks (block_index, hash, prev_hash, json) VALUES (?,?,?,?)`,
		b.Index, b.Hash, b.PrevHash, string(raw)); err != nil {
		return nil, err
	}
	if orderTaskID != "" {
		var orderReward float64
		if err := tx.QueryRowContext(ctx, `SELECT reward FROM tasks WHERE id = ? AND status = ? AND (expires_at = 0 OR expires_at > ?)`, orderTaskID, TaskStatusOpen, blockTime).Scan(&orderReward); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, fmt.Errorf("chain: order task %q not open or missing (refuse PoH block)", orderTaskID)
			}
			return nil, err
		}
		if HMCToUnits(orderReward) != HMCToUnits(rewardHMC) {
			return nil, fmt.Errorf("chain: order reward mismatch for %q (task %.8f HMC, block %.8f HMC)", orderTaskID, orderReward, rewardHMC)
		}
		// V2-H1: one PoH nonce credits an order at most once (multi-solve re-drain guard).
		res, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO order_found_nonces (order_task_id, found_nonce, block_hash, recorded_at) VALUES (?, ?, ?, ?)`,
			orderTaskID, nonce, b.Hash, now)
		if err != nil {
			return nil, err
		}
		if aff, _ := res.RowsAffected(); aff == 0 {
			return nil, fmt.Errorf("chain: duplicate order found_nonce for %q", orderTaskID)
		}
	}
	if err := s.bumpOrderTaskProgress(ctx, tx, orderTaskID); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE meta SET value = ? WHERE key = 'tip_hash'`, b.Hash); err != nil {
		return nil, err
	}
	if rewardHMC > 0 {
		mintedUnits, burnedUnits, err := s.econTotalsUnits(ctx, tx)
		if err != nil {
			return nil, err
		}
		creditUnits := HMCToUnits(rewardHMC)
		if orderTaskID != "" {
			// Paid order: escrow pays the solver recorded in the block header (pool worker or chain leader).
			minerAddress = strings.TrimSpace(minerAddress)
			// Prefix alone is not an address. This credit is paid out of customer order
			// escrow and the escrow counter drops either way, so a miner that puts
			// "HMC-" + 15 hex in its own block header moves escrowed HMC to an account
			// string no key can ever spend. 60 HMC was stranded exactly that way through
			// the transfer path on 2026-11-07 (closed by e91b9031); this path still had
			// the hole.
			//
			// Gated on the Economics v2 height like every other address rule: pre-v2
			// blocks are already on the chain and must keep replaying byte for byte, so
			// the rule may only tighten for blocks produced from here on.
			if minerAddress == "" || !strings.HasPrefix(minerAddress, "HMC-") {
				return nil, errors.New("chain: valid miner_address required for order reward credit")
			}
			if LongAddressesActiveForIndex(b.Index) && !IsValidAddress(minerAddress) {
				return nil, fmt.Errorf("chain: order reward miner_address %q is not HMC- + 16 or 64 lowercase hex", minerAddress)
			}
			escrowUnits, err := s.metaUint(ctx, tx, metaOrderEscrowUnits, 0)
			if err != nil {
				return nil, err
			}
			if creditUnits > escrowUnits {
				return nil, fmt.Errorf("chain: order escrow depleted (%d < %d)", escrowUnits, creditUnits)
			}
			// Dual-ledger: creditUnits updates accounts and primary wallet when miner is the node wallet.
			if err := s.creditUnits(ctx, tx, minerAddress, creditUnits); err != nil {
				return nil, err
			}
			if err := s.upsertMetaUint(ctx, tx, metaOrderEscrowUnits, escrowUnits-creditUnits); err != nil {
				return nil, err
			}
			// Keep float/meta compatibility in sync with unit-backed economics.
			if err := s.upsertMetaFloat(ctx, tx, metaTotalMintedHMC, UnitsToHMC(mintedUnits)); err != nil {
				return nil, err
			}
			if err := s.upsertMetaFloat(ctx, tx, metaTotalBurnedHMC, UnitsToHMC(burnedUnits)); err != nil {
				return nil, err
			}
		} else {
			// Empty mining: credit primary wallet row (see TestAppendPoHCreditsPrimaryWalletNotMinerArg).
			var rewardCreditAddr string
			if err := tx.QueryRowContext(ctx, `SELECT address FROM wallet WHERE id = 1`).Scan(&rewardCreditAddr); err != nil {
				return nil, err
			}
			rewardCreditAddr = strings.TrimSpace(rewardCreditAddr)
			if rewardCreditAddr == "" {
				return nil, errors.New("chain: primary wallet address missing (cannot credit PoH reward)")
			}
			// Economics v2: no hard max-supply clamp on empty-block mint (RFC §3.1).
			var allowedUnits uint64
			if EconomicsV2ActiveForIndex(nextIdx) {
				allowedUnits = creditUnits
			} else {
				maxSupplyUnits := HMCToUnits(MaxSupplyHMC)
				if mintedUnits >= maxSupplyUnits {
					allowedUnits = 0
				} else {
					remainingUnits := maxSupplyUnits - mintedUnits
					if creditUnits > remainingUnits {
						allowedUnits = remainingUnits
					} else {
						allowedUnits = creditUnits
					}
				}
			}
			if allowedUnits > 0 {
				if _, err := tx.ExecContext(ctx, `UPDATE wallet SET balance_units = balance_units + ?, balance_hmc = (balance_units + ?) / ? WHERE id = 1`, allowedUnits, allowedUnits, float64(UnitsPerHMC)); err != nil {
					return nil, err
				}
				if _, err := tx.ExecContext(ctx,
					`INSERT INTO accounts (address, balance_units, next_nonce, updated_at) VALUES (?, ?, 0, strftime('%s','now'))
					 ON CONFLICT(address) DO UPDATE SET balance_units=accounts.balance_units + excluded.balance_units, updated_at=excluded.updated_at`,
					rewardCreditAddr, allowedUnits); err != nil {
					return nil, err
				}
				if err := s.upsertMetaUint(ctx, tx, metaTotalMintedUnits, mintedUnits+allowedUnits); err != nil {
					return nil, err
				}
				if err := s.upsertMetaFloat(ctx, tx, metaTotalMintedHMC, UnitsToHMC(mintedUnits+allowedUnits)); err != nil {
					return nil, err
				}
				if err := s.upsertMetaUint(ctx, tx, metaTotalBurnedUnits, burnedUnits); err != nil {
					return nil, err
				}
			}
		}
	}
	if orderTaskID == "" {
		var supCreditAddr string
		if err := tx.QueryRowContext(ctx, `SELECT address FROM wallet WHERE id = 1`).Scan(&supCreditAddr); err != nil {
			return nil, err
		}
		if err := s.mintEmptyBlockSUPTx(ctx, tx, nextIdx, orderTaskID, supCreditAddr); err != nil {
			return nil, err
		}
	}
	if TxSetActiveForIndex(nextIdx) {
		// Apply exactly the typed set committed in the block (verifies tx_set_root), not the local pool.
		if err := s.applyCommittedBlockTxs(ctx, tx, b); err != nil {
			return nil, err
		}
	} else if err := s.applyPendingTransfers(ctx, tx, nextIdx, b.Hash, b.Timestamp); err != nil {
		return nil, err
	}
	// HMS and SUP transfers are carried in the committed set at/above the tx-set activation height;
	// drain their local pools only below it.
	if !TxSetActiveForIndex(nextIdx) {
		if err := s.applyPendingSupTransfers(ctx, tx, nextIdx, b.Hash, b.Timestamp); err != nil {
			return nil, err
		}
		if err := s.applyPendingHmsTransfers(ctx, tx, nextIdx, b.Hash, b.Timestamp); err != nil {
			return nil, err
		}
	}
	if err := s.reverseV1PhantomBurnTx(ctx, tx, nextIdx); err != nil {
		return nil, err
	}
	nextModStr := strconv.FormatUint(nextMod, 10)
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO meta (key, value) VALUES ('poh_target_mod', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		nextModStr); err != nil {
		return nil, err
	}
	if err := s.checkEconomicInvariants(ctx, tx); err != nil {
		return nil, err
	}
	if err := s.stampStateRootShadow(ctx, tx, b, true); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if err := s.afterEscrowOpenV2Commit(ctx, b); err != nil {
		return b, err
	}
	return b, nil
}

type queryRowExecContext interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func (s *Service) metaFloat(ctx context.Context, q queryRowContext, key string, fallback float64) (float64, error) {
	var val sql.NullString
	err := q.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) || !val.Valid || val.String == "" {
		return fallback, nil
	}
	if err != nil {
		return 0, err
	}
	x, err := strconv.ParseFloat(val.String, 64)
	if err != nil {
		return fallback, nil
	}
	return x, nil
}

func (s *Service) upsertMetaFloat(ctx context.Context, q queryRowExecContext, key string, v float64) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		key, strconv.FormatFloat(v, 'f', -1, 64),
	)
	return err
}

func (s *Service) metaUint(ctx context.Context, q queryRowContext, key string, fallback uint64) (uint64, error) {
	var val sql.NullString
	err := q.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) || !val.Valid || val.String == "" {
		return fallback, nil
	}
	if err != nil {
		return 0, err
	}
	x, err := strconv.ParseUint(val.String, 10, 64)
	if err != nil {
		return fallback, nil
	}
	return x, nil
}

func (s *Service) upsertMetaUint(ctx context.Context, q queryRowExecContext, key string, v uint64) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		key, strconv.FormatUint(v, 10),
	)
	return err
}

func (s *Service) econTotalsUnits(ctx context.Context, q queryRowContext) (mintedUnits uint64, burnedUnits uint64, err error) {
	mintedUnits, err = s.metaUint(ctx, q, metaTotalMintedUnits, HMCToUnits(block.GenesisRewardHMC))
	if err != nil {
		return 0, 0, err
	}
	burnedUnits, err = s.metaUint(ctx, q, metaTotalBurnedUnits, 0)
	if err != nil {
		return 0, 0, err
	}
	// Backward compatibility: legacy float-only meta keys.
	if mintedUnits == 0 {
		if legacy, e := s.metaFloat(ctx, q, metaTotalMintedHMC, block.GenesisRewardHMC); e == nil {
			mintedUnits = HMCToUnits(legacy)
		}
	}
	if burnedUnits == 0 {
		if legacy, e := s.metaFloat(ctx, q, metaTotalBurnedHMC, 0); e == nil {
			burnedUnits = HMCToUnits(legacy)
		}
	}
	return mintedUnits, burnedUnits, nil
}

func (s *Service) checkEconomicInvariants(ctx context.Context, q queryRowContext) error {
	if err := validateLockedPolicy(); err != nil {
		return fmt.Errorf("%w: %v", ErrEconomicInvariant, err)
	}
	mintedUnits, burnedUnits, err := s.econTotalsUnits(ctx, q)
	if err != nil {
		return err
	}
	minted := UnitsToHMC(mintedUnits)
	burned := UnitsToHMC(burnedUnits)
	if minted < -1e-12 {
		return fmt.Errorf("%w: minted < 0 (%f)", ErrEconomicInvariant, minted)
	}
	if burned < -1e-12 {
		return fmt.Errorf("%w: burned < 0 (%f)", ErrEconomicInvariant, burned)
	}
	// Economics v2: no hard max-supply fiction (RFC §3.1) — skip 100M clamp when active.
	// Prefer locked chain meta over env (followers must share the same activation).
	tipH := uint64(0)
	var maxIdx sql.NullInt64
	if err := q.QueryRowContext(ctx, `SELECT MAX(block_index) FROM blocks`).Scan(&maxIdx); err == nil && maxIdx.Valid && maxIdx.Int64 >= 0 {
		tipH = uint64(maxIdx.Int64)
	}
	v2, err := s.economicsV2ActivationHeightQ(ctx, q)
	if err != nil {
		return err
	}
	v2Active := v2 >= 1 && tipH+1 >= v2
	if !v2Active && minted > MaxSupplyHMC+1e-9 {
		return fmt.Errorf("%w: minted > max supply (%f > %f)", ErrEconomicInvariant, minted, MaxSupplyHMC)
	}
	if burnedUnits > mintedUnits {
		return fmt.Errorf("%w: burned > minted (%f > %f)", ErrEconomicInvariant, burned, minted)
	}
	escrowUnits, err := s.metaUint(ctx, q, metaOrderEscrowUnits, 0)
	if err != nil {
		return err
	}
	neededUnits, err := s.openOrderLiabilityUnits(ctx, q)
	if err != nil {
		return err
	}
	if escrowUnits < neededUnits {
		return fmt.Errorf("%w: order escrow underflow (%d < %d)", ErrEconomicInvariant, escrowUnits, neededUnits)
	}
	// Optional strict dual-ledger: primary wallet row must match accounts[wallet].
	// Off by default so historically drifted nodes are not bricked mid-flight.
	// Skip when primary == DevFee: tenant prepaid open/cancel keeps wallet stable while
	// accounts track custody (intentional drift under Economics v2 — R20-03).
	if strictDualLedgerFromEnv() {
		var walletAddr string
		var walletUnits, accountUnits uint64
		err := q.QueryRowContext(ctx, `SELECT address, balance_units FROM wallet WHERE id = 1`).Scan(&walletAddr, &walletUnits)
		if err == nil && OrdersPrepaidNormalizeAddr(walletAddr) != OrdersPrepaidNormalizeAddr(DevFeeAddress) {
			err2 := q.QueryRowContext(ctx, `SELECT balance_units FROM accounts WHERE address = ?`, walletAddr).Scan(&accountUnits)
			if err2 == nil && walletUnits != accountUnits {
				return fmt.Errorf("%w: primary wallet/accounts drift (%d != %d)", ErrEconomicInvariant, walletUnits, accountUnits)
			}
		}
	}
	return nil
}

func strictDualLedgerFromEnv() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_ECON_STRICT_DUAL_LEDGER")))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

func (s *Service) openOrderLiabilityUnits(ctx context.Context, q queryRowContext) (uint64, error) {
	rows, err := q.QueryContext(ctx, `SELECT reward, target_solves, progress_count FROM tasks WHERE status = ?`, TaskStatusOpen)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var total uint64
	for rows.Next() {
		var reward float64
		var target, progress int
		if err := rows.Scan(&reward, &target, &progress); err != nil {
			return 0, err
		}
		if target < 0 {
			target = 0
		}
		if progress < 0 {
			progress = 0
		}
		remaining := target - progress
		if remaining < 0 {
			remaining = 0
		}
		if remaining == 0 || reward <= 0 {
			continue
		}
		need := HMCToUnits(reward)
		if remaining > 1 {
			if need > (^uint64(0))/uint64(remaining) {
				return 0, fmt.Errorf("chain: open order liability overflow")
			}
			need *= uint64(remaining)
		}
		if ^uint64(0)-total < need {
			return 0, fmt.Errorf("chain: open order liability overflow")
		}
		total += need
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	return total, nil
}

func (s *Service) poHTargetModFromDB(ctx context.Context, db queryRowContext) (uint64, error) {
	var val sql.NullString
	err := db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'poh_target_mod'`).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) || !val.Valid || val.String == "" {
		return DefaultPoHTargetMod, nil
	}
	if err != nil {
		return 0, err
	}
	p, err := strconv.ParseUint(val.String, 10, 64)
	if err != nil {
		return DefaultPoHTargetMod, nil
	}
	return ClampPoHTargetMod(p), nil
}

type queryRowContext interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// PoHBlockCountSince counts PoH blocks with timestamp_unix >= sinceUnix (excludes genesis).
func (s *Service) PoHBlockCountSince(ctx context.Context, sinceUnix int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM blocks WHERE block_index > 0
		 AND CAST(json_extract(json, '$.timestamp_unix') AS INTEGER) >= ?
		 AND json_extract(json, '$.task.kind') = ?`,
		sinceUnix, block.PoHBlockKind,
	).Scan(&n)
	return n, err
}

// RecentPoHAvgBlockSec returns average seconds per recent PoH block transition.
// Returns -1 when there are not enough PoH blocks in the sample.
func (s *Service) RecentPoHAvgBlockSec(ctx context.Context, window int) (float64, error) {
	if window < 2 {
		window = 2
	}
	if window > 200 {
		window = 200
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT CAST(json_extract(json, '$.timestamp_unix') AS INTEGER) AS ts
		   FROM blocks
		  WHERE block_index > 0
		    AND json_extract(json, '$.task.kind') = ?
		  ORDER BY block_index DESC
		  LIMIT ?`,
		block.PoHBlockKind, window+1)
	if err != nil {
		return -1, err
	}
	defer rows.Close()

	ts := make([]int64, 0, window+1)
	for rows.Next() {
		var x int64
		if err := rows.Scan(&x); err != nil {
			return -1, err
		}
		ts = append(ts, x)
	}
	if err := rows.Err(); err != nil {
		return -1, err
	}
	if len(ts) < 2 {
		return -1, nil
	}
	newest := ts[0]
	oldest := ts[len(ts)-1]
	steps := float64(len(ts) - 1)
	delta := float64(newest - oldest)
	if delta <= 0 || steps <= 0 {
		return -1, nil
	}
	return delta / steps, nil
}

// BlockSummary is a compact row for reports / dashboards (newest-first lists).
type BlockSummary struct {
	Index         uint64 `json:"index"`
	TimestampUnix int64  `json:"timestamp_unix"`
	TaskKind      string `json:"task_kind"`
	TaskID        string `json:"task_id"`
	Hash          string `json:"hash"`        // full block hash (copy/search)
	HashPrefix    string `json:"hash_prefix"` // short display form
	MinerAddress  string `json:"miner_address,omitempty"`
	PoHFormula    string `json:"poh_formula,omitempty"`
}

// ListRecentBlockSummaries returns up to `limit` blocks, newest first.
func (s *Service) ListRecentBlockSummaries(ctx context.Context, limit int) ([]BlockSummary, error) {
	return s.ListBlockSummariesBefore(ctx, 0, limit)
}

// ListBlockSummariesBefore returns up to `limit` blocks with index < before,
// newest first (explorer pagination back to genesis). before == 0 means tip.
func (s *Service) ListBlockSummariesBefore(ctx context.Context, before uint64, limit int) ([]BlockSummary, error) {
	if before > 0 {
		if err := CheckSQLiteBlockHeight(before); err != nil {
			return nil, err
		}
	}
	if limit <= 0 {
		limit = 30
	}
	if limit > 500 {
		limit = 500
	}
	var (
		rows *sql.Rows
		err  error
	)
	if before > 0 {
		rows, err = s.db.QueryContext(ctx,
			`SELECT block_index, json FROM blocks WHERE block_index < ? ORDER BY block_index DESC LIMIT ?`, before, limit)
	} else {
		rows, err = s.db.QueryContext(ctx,
			`SELECT block_index, json FROM blocks ORDER BY block_index DESC LIMIT ?`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []BlockSummary
	for rows.Next() {
		var idx uint64
		var raw string
		if err := rows.Scan(&idx, &raw); err != nil {
			return nil, err
		}
		var b block.Block
		if err := json.Unmarshal([]byte(raw), &b); err != nil {
			continue
		}
		full := strings.TrimSpace(b.Hash)
		hp := full
		if len(hp) > 16 {
			hp = hp[:16] + "…"
		}
		out = append(out, BlockSummary{
			Index:         idx,
			TimestampUnix: b.Timestamp,
			TaskKind:      b.Task.Kind,
			TaskID:        b.Task.ID,
			Hash:          full,
			HashPrefix:    hp,
			MinerAddress:  strings.TrimSpace(b.EffectiveMinerAddress()),
			PoHFormula:    pohFormulaFromBlock(&b),
		})
	}
	return out, rows.Err()
}

// GetBlockSummaryByIndex returns one block summary row (explorer / deep links).
func (s *Service) GetBlockSummaryByIndex(ctx context.Context, index uint64) (BlockSummary, bool, error) {
	if err := CheckSQLiteBlockHeight(index); err != nil {
		return BlockSummary{}, false, err
	}
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT json FROM blocks WHERE block_index = ?`, index).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return BlockSummary{}, false, nil
	}
	if err != nil {
		return BlockSummary{}, false, err
	}
	var b block.Block
	if err := json.Unmarshal([]byte(raw), &b); err != nil {
		return BlockSummary{}, false, err
	}
	full := strings.TrimSpace(b.Hash)
	hp := full
	if len(hp) > 16 {
		hp = hp[:16] + "…"
	}
	return BlockSummary{
		Index:         index,
		TimestampUnix: b.Timestamp,
		TaskKind:      b.Task.Kind,
		TaskID:        b.Task.ID,
		Hash:          full,
		HashPrefix:    hp,
		MinerAddress:  strings.TrimSpace(b.EffectiveMinerAddress()),
		PoHFormula:    pohFormulaFromBlock(&b),
	}, true, nil
}

// blockHashPrefixMin keeps prefix lookups unambiguous enough for explorer search.
const blockHashPrefixMin = 8

// FindBlockSummary resolves an explorer query across the whole chain using indexes only:
// decimal block index, full block hash, hash prefix (>= 8 hex), or PoH task id ("task-…").
func (s *Service) FindBlockSummary(ctx context.Context, query string) (BlockSummary, bool, error) {
	q := strings.TrimSpace(query)
	if q == "" || len(q) > 128 {
		return BlockSummary{}, false, nil
	}
	if strings.HasPrefix(q, "task-") {
		var idx uint64
		err := s.db.QueryRowContext(ctx,
			`SELECT block_index FROM blocks WHERE json_extract(json, '$.task.id') = ? LIMIT 1`, q).Scan(&idx)
		if errors.Is(err, sql.ErrNoRows) {
			return BlockSummary{}, false, nil
		}
		if err != nil {
			return BlockSummary{}, false, err
		}
		return s.GetBlockSummaryByIndex(ctx, idx)
	}
	if isDecimal(q) {
		if idx, err := strconv.ParseUint(q, 10, 64); err == nil {
			row, ok, err := s.GetBlockSummaryByIndex(ctx, idx)
			if err != nil || ok {
				return row, ok, err
			}
		}
		// All-digit strings can also be hash prefixes; fall through.
	}
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSuffix(q, "…"), "..."))
	if !isLowerHex(h) || len(h) < blockHashPrefixMin || len(h) > 64 {
		return BlockSummary{}, false, nil
	}
	var idx uint64
	var err error
	if len(h) == 64 {
		err = s.db.QueryRowContext(ctx, `SELECT block_index FROM blocks WHERE hash = ?`, h).Scan(&idx)
	} else {
		// Range on the UNIQUE(hash) index: every hex string with prefix h sorts in [h, h+"g").
		err = s.db.QueryRowContext(ctx,
			`SELECT block_index FROM blocks WHERE hash >= ? AND hash < ? ORDER BY hash LIMIT 1`, h, h+"g").Scan(&idx)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return BlockSummary{}, false, nil
	}
	if err != nil {
		return BlockSummary{}, false, err
	}
	return s.GetBlockSummaryByIndex(ctx, idx)
}

func isDecimal(s string) bool {
	if s == "" || len(s) > 20 {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func isLowerHex(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func pohFormulaFromBlock(b *block.Block) string {
	if b == nil {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal(b.Task.Payload, &m); err != nil {
		return PoHFormulaLabelForIndex(b.Index)
	}
	if f, ok := m["formula"].(string); ok && strings.TrimSpace(f) != "" {
		return strings.TrimSpace(f)
	}
	return PoHFormulaLabelForIndex(b.Index)
}

func validatePoHSubmission(index, nonce, eval, targetMod uint64, prevHash, minerAddress string) error {
	if targetMod < pohRetargetMinMod || targetMod > pohRetargetMaxMod {
		return fmt.Errorf("chain: target mod out of bounds: %d", targetMod)
	}
	kind := ActivePoHTaskKindForIndex(index)
	if kind == TaskKindSyntheticPoHV3 {
		if strings.TrimSpace(prevHash) == "" {
			return errors.New("chain: prev_hash required for blake3 PoH v3")
		}
		if strings.TrimSpace(minerAddress) == "" {
			return errors.New("chain: miner_address required for blake3 PoH v3")
		}
	}
	exp := PohWorkForIndex(index, nonce, prevHash, minerAddress)
	if exp != eval {
		return errors.New("chain: eval does not match active PoH work(index, nonce)")
	}
	if eval%targetMod != 0 {
		return errors.New("chain: eval not divisible by target mod")
	}
	return nil
}

func (s *Service) attachBlockSignature(b *block.Block) error {
	if s == nil || s.signer == nil || b == nil {
		return nil
	}
	b.MinerSigAlg = TransferSigAlgEd25519
	b.MinerPubKey = s.signer.PublicKeyHex()
	b.MinerSig = s.signer.SignHex([]byte(b.Hash))
	return nil
}

func verifyBlockIntegrityAndSignature(b *block.Block) error {
	if b == nil {
		return errors.New("chain: nil block")
	}
	if b.HeaderHashHex() != b.Hash {
		return errors.New("chain: block hash mismatch")
	}
	if b.MinerPubKey == "" && b.MinerSig == "" {
		return nil
	}
	alg := strings.TrimSpace(strings.ToLower(b.MinerSigAlg))
	if alg == "" {
		alg = TransferSigAlgEd25519
	}
	if alg != TransferSigAlgEd25519 {
		return errors.New("chain: unsupported miner_sig_alg")
	}
	if b.MinerPubKey == "" || b.MinerSig == "" {
		return errors.New("chain: incomplete block signature fields")
	}
	pub, err := hex.DecodeString(b.MinerPubKey)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return errors.New("chain: invalid miner_pubkey_ed25519")
	}
	sig, err := hex.DecodeString(b.MinerSig)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return errors.New("chain: invalid miner_sig_ed25519")
	}
	if !ed25519.Verify(ed25519.PublicKey(pub), []byte(b.Hash), sig) {
		return errors.New("chain: block signature verify failed")
	}
	return nil
}
