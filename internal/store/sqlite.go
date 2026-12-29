package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// CurrentSchemaVersion is the value written to PRAGMA user_version after migrate() completes.
// Bump when adding a new migration step (and document in README / MASTER_PLAN).
const CurrentSchemaVersion = 30

// sqliteDSN builds a shared coordinator/node DSN tuned for pool claim/submit under load.
// Defaults: cache_size ≈ 64MiB, mmap_size 64MiB (was 128/256 — RSS looked huge under cgroup accounting).
// Override: HACKME_SQLITE_CACHE_KIB (negative PRAGMA units, e.g. 65536), HACKME_SQLITE_MMAP_BYTES.
func sqliteDSN(dbPath string) string {
	return sqliteDSNWithWALCheckpoint(dbPath, 500)
}

// SQLiteDSN is the shared WAL DSN for satellite ledgers (worker settlement, etc.).
func SQLiteDSN(dbPath string) string {
	return sqliteDSN(dbPath)
}

func sqliteCacheKib() int {
	// PRAGMA cache_size negative ⇒ kibibytes. Default 64MiB (was 128).
	v := strings.TrimSpace(os.Getenv("HACKME_SQLITE_CACHE_KIB"))
	if v == "" {
		return 65536
	}
	var n int
	if _, err := fmt.Sscanf(v, "%d", &n); err != nil || n < 4096 {
		return 65536
	}
	if n > 524288 { // cap 512MiB
		return 524288
	}
	return n
}

func sqliteMmapBytes() int64 {
	v := strings.TrimSpace(os.Getenv("HACKME_SQLITE_MMAP_BYTES"))
	if v == "" {
		return 64 << 20 // 64MiB (was 256)
	}
	var n int64
	if _, err := fmt.Sscanf(v, "%d", &n); err != nil || n < 0 {
		return 64 << 20
	}
	if n > 1<<30 { // 1GiB cap
		return 1 << 30
	}
	return n
}

// sqliteDSNWithWALCheckpoint is the shared DSN; pages≈2MiB per 500 with 4KiB pages.
// Fuzz DB uses a lower autocheckpoint to shrink -wal under claim/submit stampede
// (SQLITE_IOERR_WRITE / extended 522 observed when WAL + freelist balloon).
func sqliteDSNWithWALCheckpoint(dbPath string, walAutocheckpointPages int) string {
	if walAutocheckpointPages < 100 {
		walAutocheckpointPages = 100
	}
	return fmt.Sprintf(
		"file:%s?_pragma=busy_timeout(60000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=wal_autocheckpoint(%d)&_pragma=cache_size(-%d)&_pragma=temp_store(MEMORY)&_pragma=mmap_size(%d)",
		filepath.ToSlash(dbPath),
		walAutocheckpointPages,
		sqliteCacheKib(),
		sqliteMmapBytes(),
	)
}

// TuneSQLitePool caps Go connection fan-out so WAL writers do not stampede into SQLITE_BUSY.
// role "fuzz" stays tighter (claim/submit/replay share one DB); "main" allows a few readers.
func TuneSQLitePool(db *sql.DB, role string) {
	if db == nil {
		return
	}
	maxOpen, maxIdle := 12, 8
	if strings.EqualFold(strings.TrimSpace(role), "fuzz") {
		// Enough headroom for claim/submit + Tick + Hunt replay without
		// parking HTTP handlers behind SetMaxOpenConns wait (was 2 → claim timeouts).
		maxOpen, maxIdle = 8, 6
	}
	db.SetMaxOpenConns(maxOpen)
	db.SetMaxIdleConns(maxIdle)
	db.SetConnMaxLifetime(5 * time.Minute)
}

// Open opens SQLite at path (directories created as needed).
func Open(dbPath string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil && filepath.Dir(dbPath) != "." {
		return nil, err
	}
	// 60s busy_timeout: coordinator settle outbox ACK under fuzz load previously hit SQLITE_BUSY at 5s.
	// wal_autocheckpoint(500) ≈ ~2MiB: keeps -wal from ballooning under pool claim/submit writers
	// (must be in DSN so every pooled connection inherits it).
	db, err := sql.Open("sqlite", sqliteDSN(dbPath))
	if err != nil {
		return nil, err
	}
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, err
	}
	TuneSQLitePool(db, "main")
	if err := migrate(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// OpenFuzz opens a fuzz-only SQLite database (campaigns, escrow, settle outbox).
// Same DSN family as Open, but wal_autocheckpoint(250) ≈ 1MiB and fuzz-tuned pool.
func OpenFuzz(dbPath string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil && filepath.Dir(dbPath) != "." {
		return nil, err
	}
	db, err := sql.Open("sqlite", sqliteDSNWithWALCheckpoint(dbPath, 250))
	if err != nil {
		return nil, err
	}
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, err
	}
	TuneSQLitePool(db, "fuzz")
	if err := migrateFuzzOnly(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func migrateFuzzOnly(db *sql.DB) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS meta (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL
	)`); err != nil {
		return err
	}
	if err := migrateFuzzCampaigns(db); err != nil {
		return err
	}
	if err := migrateFuzzEscrow(db); err != nil {
		return err
	}
	if err := migrateFuzzNativeQueue(db); err != nil {
		return err
	}
	if err := migrateFuzzSettleOutbox(db); err != nil {
		return err
	}
	if err := migrateFuzzSettleApplied(db); err != nil {
		return err
	}
	if err := migrateFuzzPoolCorpus(db); err != nil {
		return err
	}
	if err := migrateFuzzCorpusNamespace(db); err != nil {
		return err
	}
	if err := migrateHuntHarnessArtifacts(db); err != nil {
		return err
	}
	if err := migrateFuzzHuntReplayQueue(db); err != nil {
		return err
	}
	if err := migrateFuzzWorkCanary(db); err != nil {
		return err
	}
	if err := migrateFuzzWorkHuntProven(db); err != nil {
		return err
	}
	if err := migrateFuzzWorkLeaseChurnRequeues(db); err != nil {
		return err
	}
	if err := migrateLocalFuzzEscrowReservations(db); err != nil {
		return err
	}
	if err := migrateScrubHuntCoordinatorRepoPaths(db); err != nil {
		return err
	}
	return bumpUserVersion(db)
}

func migrate(db *sql.DB) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS meta (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS blocks (
			block_index INTEGER NOT NULL UNIQUE,
			hash TEXT NOT NULL UNIQUE,
			prev_hash TEXT NOT NULL,
			json TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS wallet (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			address TEXT NOT NULL,
			balance_hmc REAL NOT NULL,
			balance_units INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS tasks (
			id TEXT PRIMARY KEY,
			artifact_hash TEXT NOT NULL,
			reward REAL NOT NULL,
			status TEXT NOT NULL DEFAULT 'open',
			created_at INTEGER NOT NULL,
			manifest_json TEXT NOT NULL,
			kind TEXT NOT NULL DEFAULT 'synthetic_poh_v1',
			target_solves INTEGER NOT NULL DEFAULT 1,
			progress_count INTEGER NOT NULL DEFAULT 0
		)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			return err
		}
	}
	if err := migrateTasksEscrowColumns(db); err != nil {
		return err
	}
	if err := migrateOrderFeeColumns(db, "tasks"); err != nil {
		return err
	}
	if err := migrateLANPeerRigs(db); err != nil {
		return err
	}
	if err := migrateTransferLedger(db); err != nil {
		return err
	}
	if err := migrateSUPLedger(db); err != nil {
		return err
	}
	if err := migrateHMSLedger(db); err != nil {
		return err
	}
	if err := migrateAddressPubKeys(db); err != nil {
		return err
	}
	if err := migrateWalletUnits(db); err != nil {
		return err
	}
	if err := migrateUnitsScaleToSatoshi(db); err != nil {
		return err
	}
	if err := migrateEconomicsMetaUnits(db); err != nil {
		return err
	}
	if err := migrateP2PSyncStage(db); err != nil {
		return err
	}
	if err := migrateFuzzCampaigns(db); err != nil {
		return err
	}
	if err := migrateFuzzEscrow(db); err != nil {
		return err
	}
	if err := migrateFuzzNativeQueue(db); err != nil {
		return err
	}
	if err := migrateFuzzSettleOutbox(db); err != nil {
		return err
	}
	if err := migrateFuzzSettleApplied(db); err != nil {
		return err
	}
	if err := migrateFuzzPoolCorpus(db); err != nil {
		return err
	}
	if err := migrateFuzzCorpusNamespace(db); err != nil {
		return err
	}
	if err := migrateHuntHarnessArtifacts(db); err != nil {
		return err
	}
	if err := migrateFuzzHuntReplayQueue(db); err != nil {
		return err
	}
	if err := migrateFuzzWorkCanary(db); err != nil {
		return err
	}
	if err := migrateOrderFoundNonces(db); err != nil {
		return err
	}
	if err := migrateFuzzWorkHuntProven(db); err != nil {
		return err
	}
	if err := migrateFuzzWorkLeaseChurnRequeues(db); err != nil {
		return err
	}
	if err := migrateLocalFuzzEscrowReservations(db); err != nil {
		return err
	}
	if err := migrateFuzzEscrowOpenReceipts(db); err != nil {
		return err
	}
	if err := migrateFuzzEscrowCloseReceipts(db); err != nil {
		return err
	}
	if err := migrateEscrowPendingOwners(db); err != nil {
		return err
	}
	if err := migrateEscrowPendingDelivery(db); err != nil {
		return err
	}
	if err := migrateEscrowReconciliation(db); err != nil {
		return err
	}
	if err := migrateEscrowReconciliationOmitted(db); err != nil {
		return err
	}
	if err := migrateEscrowPendingConfigs(db); err != nil {
		return err
	}
	if err := migrateEscrowProjections(db); err != nil {
		return err
	}
	if err := migrateEscrowDispatchOutbox(db); err != nil {
		return err
	}
	if err := migrateEscrowSUPHolds(db); err != nil {
		return err
	}
	if err := migrateScrubHuntCoordinatorRepoPaths(db); err != nil {
		return err
	}
	return bumpUserVersion(db)
}

func bumpUserVersion(db *sql.DB) error {
	v, err := readUserVersion(db)
	if err != nil {
		return err
	}
	if v >= CurrentSchemaVersion {
		return nil
	}
	_, err = db.Exec(fmt.Sprintf("PRAGMA user_version = %d", CurrentSchemaVersion))
	return err
}

// readUserVersion returns SQLite PRAGMA user_version (0 on fresh DB before first bump).
func readUserVersion(db *sql.DB) (int, error) {
	var v int
	err := db.QueryRow("PRAGMA user_version").Scan(&v)
	return v, err
}

func migrateTasksEscrowColumns(db *sql.DB) error {
	for _, q := range []string{
		`ALTER TABLE tasks ADD COLUMN payer_ref TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE tasks ADD COLUMN prepaid_hmc REAL NOT NULL DEFAULT 0`,
		`ALTER TABLE tasks ADD COLUMN expires_at INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE tasks ADD COLUMN cancelled_at INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE tasks ADD COLUMN cancel_reason TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE tasks ADD COLUMN refunded_hmc REAL NOT NULL DEFAULT 0`,
		`ALTER TABLE tasks ADD COLUMN payer_address TEXT NOT NULL DEFAULT ''`,
	} {
		if _, err := db.Exec(q); err != nil {
			// SQLite: duplicate column when migration already applied
			if strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				continue
			}
			return err
		}
	}
	return nil
}

func migrateTransferLedger(db *sql.DB) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS accounts (
			address TEXT PRIMARY KEY,
			balance_units INTEGER NOT NULL DEFAULT 0,
			next_nonce INTEGER NOT NULL DEFAULT 0,
			updated_at INTEGER NOT NULL DEFAULT (strftime('%s','now'))
		)`,
		`CREATE TABLE IF NOT EXISTS tx_pool (
			tx_hash TEXT PRIMARY KEY,
			tx_json TEXT NOT NULL,
			from_address TEXT NOT NULL,
			to_address TEXT NOT NULL,
			nonce INTEGER NOT NULL,
			fee_units INTEGER NOT NULL,
			amount_units INTEGER NOT NULL,
			received_at INTEGER NOT NULL,
			status TEXT NOT NULL DEFAULT 'pending',
			reject_code TEXT NOT NULL DEFAULT ''
		)`,
		// Shadow observation for the tx-in-block migration (issue #2, phase 1): per block, the
		// deterministic committed order + merkle root vs the order actually applied from the local
		// mempool. Written only when HACKME_TXSET_SHADOW=1; changes no consensus state.
		`CREATE TABLE IF NOT EXISTS txset_shadow (
			block_index INTEGER PRIMARY KEY,
			block_hash TEXT NOT NULL,
			det_root TEXT NOT NULL,
			det_hashes TEXT NOT NULL,
			applied_hashes TEXT NOT NULL,
			diverged INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL DEFAULT (strftime('%s','now'))
		)`,
		// Economy-in-block pool (issue #2, step 3): typed economy transactions (orders / HMS / SUP)
		// awaiting inclusion in a block. Enqueued by the economy submit path; booked by the block
		// applier at/above the economy activation height. Pending until applied/rejected. Changes no
		// consensus state until that activation.
		`CREATE TABLE IF NOT EXISTS economy_pool (
			tx_hash TEXT PRIMARY KEY,
			kind TEXT NOT NULL,
			body_json TEXT NOT NULL,
			from_address TEXT NOT NULL DEFAULT '',
			received_at INTEGER NOT NULL,
			status TEXT NOT NULL DEFAULT 'pending',
			reject_code TEXT NOT NULL DEFAULT ''
		)`,
		// Hub-local payer_ref for in-block orders (#181): the label is deliberately NOT committed in
		// the block body (served publicly via /api/chain); the originating node keeps it here keyed by
		// order id and serves it access-controlled. Not consensus state.
		`CREATE TABLE IF NOT EXISTS order_payer_ref (
			order_id TEXT PRIMARY KEY,
			payer_ref TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS tx_history (
			tx_hash TEXT PRIMARY KEY,
			tx_json TEXT NOT NULL,
			from_address TEXT NOT NULL,
			to_address TEXT NOT NULL,
			nonce INTEGER NOT NULL,
			fee_units INTEGER NOT NULL,
			amount_units INTEGER NOT NULL,
			status TEXT NOT NULL,
			block_index INTEGER NOT NULL DEFAULT -1,
			block_hash TEXT NOT NULL DEFAULT '',
			applied_at INTEGER NOT NULL,
			reject_code TEXT NOT NULL DEFAULT ''
		)`,
		// Explorer lookup by PoH task id over the whole chain (public endpoint must not full-scan).
		`CREATE INDEX IF NOT EXISTS idx_blocks_task_id ON blocks(json_extract(json, '$.task.id'))`,
		`CREATE INDEX IF NOT EXISTS idx_tx_pool_from_nonce ON tx_pool(from_address, nonce)`,
		`CREATE INDEX IF NOT EXISTS idx_tx_pool_status_received ON tx_pool(status, received_at)`,
		`CREATE INDEX IF NOT EXISTS idx_tx_history_from_applied ON tx_history(from_address, applied_at DESC)`,
		// /api/tx/by-nonce + the settler's stranded-intent resolver look up (from, nonce).
		`CREATE INDEX IF NOT EXISTS idx_tx_history_from_nonce ON tx_history(from_address, nonce)`,
		`CREATE INDEX IF NOT EXISTS idx_tx_history_to_applied ON tx_history(to_address, applied_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_tx_history_status_applied ON tx_history(status, applied_at DESC)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			return err
		}
	}
	if _, err := db.Exec(
		`INSERT INTO accounts (address, balance_units, next_nonce, updated_at)
		 SELECT address, CAST(ROUND(balance_hmc * 1000000.0) AS INTEGER), 0, strftime('%s','now')
		 FROM wallet WHERE id = 1
		 ON CONFLICT(address) DO NOTHING`,
	); err != nil {
		return err
	}
	return nil
}

func migrateSUPLedger(db *sql.DB) error {
	alters := []string{
		`ALTER TABLE accounts ADD COLUMN balance_sup_units INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE accounts ADD COLUMN sup_next_nonce INTEGER NOT NULL DEFAULT 0`,
	}
	for _, s := range alters {
		if _, err := db.Exec(s); err != nil {
			if !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return err
			}
		}
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS sup_tx_pool (
			tx_hash TEXT PRIMARY KEY,
			tx_json TEXT NOT NULL,
			from_address TEXT NOT NULL,
			to_address TEXT NOT NULL,
			nonce INTEGER NOT NULL,
			fee_units INTEGER NOT NULL,
			amount_units INTEGER NOT NULL,
			received_at INTEGER NOT NULL,
			status TEXT NOT NULL DEFAULT 'pending',
			reject_code TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS sup_tx_history (
			tx_hash TEXT PRIMARY KEY,
			tx_json TEXT NOT NULL,
			from_address TEXT NOT NULL,
			to_address TEXT NOT NULL,
			nonce INTEGER NOT NULL,
			fee_units INTEGER NOT NULL,
			amount_units INTEGER NOT NULL,
			status TEXT NOT NULL,
			block_index INTEGER NOT NULL DEFAULT -1,
			block_hash TEXT NOT NULL DEFAULT '',
			applied_at INTEGER NOT NULL,
			reject_code TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_sup_tx_pool_from_nonce ON sup_tx_pool(from_address, nonce)`,
		`CREATE INDEX IF NOT EXISTS idx_sup_tx_history_from_nonce ON sup_tx_history(from_address, nonce)`,
		`CREATE INDEX IF NOT EXISTS idx_sup_tx_history_to_applied ON sup_tx_history(to_address, applied_at DESC)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			return err
		}
	}
	return nil
}

func migrateHMSLedger(db *sql.DB) error {
	alters := []string{
		`ALTER TABLE accounts ADD COLUMN balance_hms_units INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE accounts ADD COLUMN hms_next_nonce INTEGER NOT NULL DEFAULT 0`,
	}
	for _, s := range alters {
		if _, err := db.Exec(s); err != nil {
			if !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return err
			}
		}
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS hms_tx_pool (
			tx_hash TEXT PRIMARY KEY,
			tx_json TEXT NOT NULL,
			from_address TEXT NOT NULL,
			to_address TEXT NOT NULL,
			nonce INTEGER NOT NULL,
			fee_units INTEGER NOT NULL,
			amount_units INTEGER NOT NULL,
			received_at INTEGER NOT NULL,
			status TEXT NOT NULL DEFAULT 'pending',
			reject_code TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS hms_tx_history (
			tx_hash TEXT PRIMARY KEY,
			tx_json TEXT NOT NULL,
			from_address TEXT NOT NULL,
			to_address TEXT NOT NULL,
			nonce INTEGER NOT NULL,
			fee_units INTEGER NOT NULL,
			amount_units INTEGER NOT NULL,
			status TEXT NOT NULL,
			block_index INTEGER NOT NULL DEFAULT -1,
			block_hash TEXT NOT NULL DEFAULT '',
			applied_at INTEGER NOT NULL,
			reject_code TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_hms_tx_pool_from_nonce ON hms_tx_pool(from_address, nonce)`,
		`CREATE INDEX IF NOT EXISTS idx_hms_tx_history_to_applied ON hms_tx_history(to_address, applied_at DESC)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			return err
		}
	}
	return nil
}

// migrateAddressPubKeys creates the address → spending pubkey binding (Economics v2) and, once,
// seeds it from every included signed spend: the earliest key that spent from an address is the
// one bound to it. Burns/mints carry no pubkey and are skipped.
func migrateAddressPubKeys(db *sql.DB) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS address_pubkeys (
			address TEXT PRIMARY KEY,
			pubkey_ed25519 TEXT NOT NULL,
			bound_at_index INTEGER NOT NULL DEFAULT 0,
			source TEXT NOT NULL DEFAULT ''
		)`); err != nil {
		return err
	}
	var done string
	err := db.QueryRow(`SELECT value FROM meta WHERE key='address_pubkeys_backfill_v1'`).Scan(&done)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// One ordered pass over all three ledgers: the earliest spend (by block, then time, then
	// nonce) wins across HMC/SUP/HMS. json_valid keeps a malformed legacy row from failing the
	// migration (and the node start).
	if _, err := tx.Exec(`INSERT OR IGNORE INTO address_pubkeys (address, pubkey_ed25519, bound_at_index, source)
		SELECT address, pub, block_index, source FROM (
		  SELECT from_address AS address, lower(trim(json_extract(tx_json, '$.pubkey_ed25519'))) AS pub,
		         block_index, applied_at, nonce, 'backfill_hmc' AS source
		    FROM tx_history WHERE status='included' AND json_valid(tx_json)
		  UNION ALL
		  SELECT from_address, lower(trim(json_extract(tx_json, '$.pubkey_ed25519'))),
		         block_index, applied_at, nonce, 'backfill_sup'
		    FROM sup_tx_history WHERE status='included' AND json_valid(tx_json)
		  UNION ALL
		  SELECT from_address, lower(trim(json_extract(tx_json, '$.pubkey_ed25519'))),
		         block_index, applied_at, nonce, 'backfill_hms'
		    FROM hms_tx_history WHERE status='included' AND json_valid(tx_json)
		)
		 WHERE address LIKE 'HMC-%' AND length(COALESCE(pub, '')) = 64
		 ORDER BY block_index ASC, applied_at ASC, nonce ASC`); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO meta (key, value) VALUES ('address_pubkeys_backfill_v1', '1')
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`); err != nil {
		return err
	}
	return tx.Commit()
}

func migrateWalletUnits(db *sql.DB) error {
	if _, err := db.Exec(`ALTER TABLE wallet ADD COLUMN balance_units INTEGER NOT NULL DEFAULT 0`); err != nil {
		if !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return err
		}
	}
	if _, err := db.Exec(`UPDATE wallet SET balance_units = CAST(ROUND(balance_hmc * 1000000.0) AS INTEGER) WHERE balance_units <= 0`); err != nil {
		return err
	}
	return nil
}

func migrateUnitsScaleToSatoshi(db *sql.DB) error {
	const (
		oldUnits = int64(1_000_000)
		newUnits = int64(100_000_000)
	)
	var cur sql.NullString
	err := db.QueryRow(`SELECT value FROM meta WHERE key='units_per_hmc'`).Scan(&cur)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if cur.Valid && strings.TrimSpace(cur.String) == fmt.Sprintf("%d", newUnits) {
		return nil
	}
	// Existing deployments before this migration used 1e6 units/HMC.
	// Scale integer-ledger columns by x100 once, then pin meta units_per_hmc=1e8.
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	factor := newUnits / oldUnits
	stmts := []string{
		fmt.Sprintf(`UPDATE wallet SET balance_units = balance_units * %d`, factor),
		fmt.Sprintf(`UPDATE accounts SET balance_units = balance_units * %d`, factor),
		fmt.Sprintf(`UPDATE tx_pool SET amount_units = amount_units * %d, fee_units = fee_units * %d`, factor, factor),
		fmt.Sprintf(`UPDATE tx_history SET amount_units = amount_units * %d, fee_units = fee_units * %d`, factor, factor),
	}
	for _, s := range stmts {
		if _, err := tx.Exec(s); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE wallet SET balance_hmc = balance_units / 100000000.0`); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO meta(key, value) VALUES('units_per_hmc', ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, fmt.Sprintf("%d", newUnits)); err != nil {
		return err
	}
	return tx.Commit()
}

func migrateP2PSyncStage(db *sql.DB) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS p2p_sync_stage (
			block_hash TEXT PRIMARY KEY,
			block_index INTEGER NOT NULL,
			prev_hash TEXT NOT NULL,
			peer_url TEXT NOT NULL,
			block_json TEXT NOT NULL,
			fetched_at INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_p2p_sync_stage_index ON p2p_sync_stage(block_index ASC)`,
		`CREATE INDEX IF NOT EXISTS idx_p2p_sync_stage_fetched ON p2p_sync_stage(fetched_at DESC)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			return err
		}
	}
	return nil
}

func migrateEconomicsMetaUnits(db *sql.DB) error {
	_, _ = db.Exec(`INSERT INTO meta(key, value)
		SELECT 'econ_total_minted_units', CAST(ROUND(CAST(value AS REAL) * 100000000.0) AS INTEGER)
		  FROM meta
		 WHERE key='econ_total_minted_hmc'
		ON CONFLICT(key) DO NOTHING`)
	_, _ = db.Exec(`INSERT INTO meta(key, value)
		SELECT 'econ_total_burned_units', CAST(ROUND(CAST(value AS REAL) * 100000000.0) AS INTEGER)
		  FROM meta
		 WHERE key='econ_total_burned_hmc'
		ON CONFLICT(key) DO NOTHING`)
	return nil
}

func migrateFuzzCampaigns(db *sql.DB) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS fuzz_campaigns (
			id TEXT PRIMARY KEY,
			campaign_type TEXT NOT NULL,
			status TEXT NOT NULL DEFAULT 'planned',
			title TEXT NOT NULL DEFAULT '',
			description TEXT NOT NULL DEFAULT '',
			owner_ref TEXT NOT NULL DEFAULT '',
			task_id TEXT NOT NULL DEFAULT '',
			target_ref TEXT NOT NULL DEFAULT '',
			budget_runs INTEGER NOT NULL DEFAULT 0,
			budget_seconds INTEGER NOT NULL DEFAULT 0,
			config_json TEXT NOT NULL DEFAULT '{}',
			summary_json TEXT NOT NULL DEFAULT '{}',
			created_at INTEGER NOT NULL,
			started_at INTEGER NOT NULL DEFAULT 0,
			completed_at INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE INDEX IF NOT EXISTS idx_fuzz_campaigns_status_created ON fuzz_campaigns(status, created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_fuzz_campaigns_type_created ON fuzz_campaigns(campaign_type, created_at DESC)`,
		`CREATE TABLE IF NOT EXISTS fuzz_findings (
			id TEXT PRIMARY KEY,
			campaign_id TEXT NOT NULL,
			finding_type TEXT NOT NULL,
			severity TEXT NOT NULL DEFAULT 'info',
			title TEXT NOT NULL DEFAULT '',
			input_sha256 TEXT NOT NULL DEFAULT '',
			artifact_path TEXT NOT NULL DEFAULT '',
			repro_cmd TEXT NOT NULL DEFAULT '',
			detail_json TEXT NOT NULL DEFAULT '{}',
			created_at INTEGER NOT NULL,
			FOREIGN KEY(campaign_id) REFERENCES fuzz_campaigns(id) ON DELETE CASCADE
		)`,
		`CREATE INDEX IF NOT EXISTS idx_fuzz_findings_campaign_created ON fuzz_findings(campaign_id, created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_fuzz_findings_campaign_severity ON fuzz_findings(campaign_id, severity, created_at DESC)`,
		`CREATE TABLE IF NOT EXISTS fuzz_corpus (
			campaign_id TEXT NOT NULL,
			input_sha256 TEXT NOT NULL,
			first_seen_at INTEGER NOT NULL,
			last_seen_at INTEGER NOT NULL,
			hits INTEGER NOT NULL DEFAULT 1,
			last_finding_id TEXT NOT NULL DEFAULT '',
			artifact_path TEXT NOT NULL DEFAULT '',
			PRIMARY KEY(campaign_id, input_sha256),
			FOREIGN KEY(campaign_id) REFERENCES fuzz_campaigns(id) ON DELETE CASCADE
		)`,
		`CREATE INDEX IF NOT EXISTS idx_fuzz_corpus_campaign_last_seen ON fuzz_corpus(campaign_id, last_seen_at DESC)`,
		`CREATE TABLE IF NOT EXISTS fuzz_runtime_samples (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			campaign_id TEXT NOT NULL,
			sampled_at INTEGER NOT NULL,
			status TEXT NOT NULL DEFAULT '',
			runs_done INTEGER NOT NULL DEFAULT 0,
			new_edges INTEGER NOT NULL DEFAULT 0,
			new_paths INTEGER NOT NULL DEFAULT 0,
			unique_crashes INTEGER NOT NULL DEFAULT 0,
			heartbeat_at INTEGER NOT NULL DEFAULT 0,
			FOREIGN KEY(campaign_id) REFERENCES fuzz_campaigns(id) ON DELETE CASCADE
		)`,
		`CREATE INDEX IF NOT EXISTS idx_fuzz_runtime_samples_campaign_time ON fuzz_runtime_samples(campaign_id, sampled_at DESC)`,
		`CREATE TABLE IF NOT EXISTS fuzz_work_items (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			campaign_id TEXT NOT NULL,
			input_n INTEGER NOT NULL,
			status TEXT NOT NULL DEFAULT 'pending',
			attempts INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			lease_owner TEXT NOT NULL DEFAULT '',
			lease_until INTEGER NOT NULL DEFAULT 0,
			result_ok INTEGER NOT NULL DEFAULT 0,
			duration_ms INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			FOREIGN KEY(campaign_id) REFERENCES fuzz_campaigns(id) ON DELETE CASCADE
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_fuzz_work_items_campaign_input ON fuzz_work_items(campaign_id, input_n)`,
		`CREATE INDEX IF NOT EXISTS idx_fuzz_work_items_campaign_status ON fuzz_work_items(campaign_id, status, updated_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_fuzz_work_items_lease_reclaim ON fuzz_work_items(status, lease_until)`,
		`CREATE TABLE IF NOT EXISTS fuzz_coverage_seen (
			campaign_id TEXT NOT NULL,
			kind TEXT NOT NULL,
			bucket INTEGER NOT NULL,
			first_seen_at INTEGER NOT NULL,
			PRIMARY KEY(campaign_id, kind, bucket),
			FOREIGN KEY(campaign_id) REFERENCES fuzz_campaigns(id) ON DELETE CASCADE
		)`,
		`CREATE TABLE IF NOT EXISTS fuzz_report_access_log (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			campaign_id TEXT NOT NULL,
			actor_type TEXT NOT NULL,
			access_kind TEXT NOT NULL,
			remote_ip TEXT NOT NULL DEFAULT '',
			user_agent TEXT NOT NULL DEFAULT '',
			accessed_at INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_fuzz_report_access_campaign_time ON fuzz_report_access_log(campaign_id, accessed_at DESC)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			return err
		}
	}
	// Existing databases may already have fuzz_campaigns without report token columns.
	for _, q := range []string{
		`ALTER TABLE fuzz_campaigns ADD COLUMN report_token_hash TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE fuzz_campaigns ADD COLUMN report_token_issued_at INTEGER NOT NULL DEFAULT 0`,
	} {
		if _, err := db.Exec(q); err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				continue
			}
			return err
		}
	}
	return nil
}

func migrateFuzzNativeQueue(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS fuzz_native_queue (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		finding_id TEXT NOT NULL,
		campaign_id TEXT NOT NULL,
		input_sha256 TEXT NOT NULL DEFAULT '',
		input_bytes BLOB,
		status TEXT NOT NULL DEFAULT 'pending',
		upstream_target TEXT NOT NULL DEFAULT '',
		guard_name TEXT NOT NULL DEFAULT '',
		detail_json TEXT NOT NULL DEFAULT '{}',
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL
	)`)
	if err != nil {
		return err
	}
	_, err = db.Exec(`CREATE INDEX IF NOT EXISTS idx_fuzz_native_queue_status ON fuzz_native_queue(status, created_at ASC)`)
	if err != nil {
		return err
	}
	// Drain joins live campaigns to pending jobs. Without this index SQLite
	// walks every leftover pending row on terminal campaigns each tick.
	_, err = db.Exec(`CREATE INDEX IF NOT EXISTS idx_fuzz_native_queue_campaign_status ON fuzz_native_queue(campaign_id, status, created_at)`)
	if err != nil {
		return err
	}
	_, err = db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_fuzz_native_queue_finding ON fuzz_native_queue(finding_id)`)
	return err
}

func migrateFuzzEscrow(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS fuzz_campaign_escrow (
		campaign_id TEXT PRIMARY KEY,
		budget_units INTEGER NOT NULL,
		runs_pool_units INTEGER NOT NULL,
		bounty_pool_units INTEGER NOT NULL,
		runs_paid_units INTEGER NOT NULL DEFAULT 0,
		bounty_paid_units INTEGER NOT NULL DEFAULT 0,
		crash_bonus_paid_units INTEGER NOT NULL DEFAULT 0,
		runs_done INTEGER NOT NULL DEFAULT 0,
		budget_runs INTEGER NOT NULL,
		per_run_units INTEGER NOT NULL,
		finding_winner TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'open',
		refunded_bounty_units INTEGER NOT NULL DEFAULT 0,
		created_at INTEGER NOT NULL
	)`)
	if err != nil {
		return err
	}
	if _, err := db.Exec(`ALTER TABLE fuzz_campaign_escrow ADD COLUMN crash_bonus_paid_units INTEGER NOT NULL DEFAULT 0`); err != nil {
		if !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return err
		}
	}
	if _, err := db.Exec(`ALTER TABLE fuzz_campaign_escrow ADD COLUMN escrow_split TEXT NOT NULL DEFAULT '20_80'`); err != nil {
		if !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return err
		}
	}
	if _, err := db.Exec(`ALTER TABLE fuzz_campaign_escrow ADD COLUMN payer_address TEXT NOT NULL DEFAULT ''`); err != nil {
		if !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return err
		}
	}
	if _, err := db.Exec(`ALTER TABLE fuzz_campaign_escrow ADD COLUMN debit_address TEXT NOT NULL DEFAULT ''`); err != nil {
		if !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return err
		}
	}
	if err := migrateOrdersPrepaid(db); err != nil {
		return err
	}
	if err := migrateOrdersPoolDelegates(db); err != nil {
		return err
	}
	if err := migrateOrdersPoolIdempotency(db); err != nil {
		return err
	}
	return migrateOrderFeeColumns(db, "fuzz_campaign_escrow")
}

// migrateOrdersPrepaid is the hub multi-tenant Fund Orders ledger (rc20 pool Dig/Hunt).
func migrateOrdersPrepaid(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS orders_prepaid (
		address TEXT PRIMARY KEY,
		balance_units INTEGER NOT NULL DEFAULT 0,
		updated_at INTEGER NOT NULL DEFAULT 0
	)`)
	return err
}

// migrateOrdersPoolDelegates holds the CI publish delegates for pool Dig orders.
//
// A delegate is an Ed25519 public key that a customer registers once, from their own
// machine, signing the registration with the wallet that owns the prepaid balance. The
// delegate key may then sign the owner proof for ONE operation — creating a pool Dig
// order — so a CI runner never needs the wallet key that can move the funds.
//
// max_hmc_per_day is mandatory and is the whole safety property: a leaked delegate can
// spend at most that much of its owner's prepaid balance per day, and the owner can
// revoke it without touching the wallet. Use is recorded append-only in
// orders_pool_delegate_use so the cap survives a restart, exactly like the CI caps that
// are counted from the campaigns table.
func migrateOrdersPoolDelegates(db *sql.DB) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS orders_pool_delegates (
		pubkey_hex TEXT PRIMARY KEY,
		owner_addr TEXT NOT NULL,
		note TEXT NOT NULL DEFAULT '',
		max_hmc_per_day REAL NOT NULL,
		created_at INTEGER NOT NULL DEFAULT 0,
		revoked_at INTEGER NOT NULL DEFAULT 0,
		last_used_at INTEGER NOT NULL DEFAULT 0
	)`); err != nil {
		return err
	}
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_orders_pool_delegates_owner
		ON orders_pool_delegates(owner_addr)`); err != nil {
		return err
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS orders_pool_delegate_use (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		pubkey_hex TEXT NOT NULL,
		owner_addr TEXT NOT NULL,
		budget_units INTEGER NOT NULL,
		campaign_id TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL
	)`); err != nil {
		return err
	}
	_, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_orders_pool_delegate_use_key_at
		ON orders_pool_delegate_use(pubkey_hex, created_at)`)
	return err
}

// migrateOrdersPoolIdempotency remembers which pool order a request key already created.
//
// Creating an order is one POST with no retry, because a retry spends escrow twice. That
// leaves the case where the order was created and the response was lost: the client sees
// a failure, the customer presses Re-run, and a second paid order appears. The key makes
// the second attempt return the first order instead of creating another.
//
// Only the campaign id is kept. The report token is never stored — not even hashed here —
// because a replay re-issues one from the campaign row, so this table holds nothing that
// is useful to steal.
func migrateOrdersPoolIdempotency(db *sql.DB) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS orders_pool_idempotency (
		key_hash TEXT PRIMARY KEY,
		owner_addr TEXT NOT NULL,
		campaign_id TEXT NOT NULL,
		created_at INTEGER NOT NULL
	)`); err != nil {
		return err
	}
	_, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_orders_pool_idempotency_at
		ON orders_pool_idempotency(created_at)`)
	return err
}

// migrateOrderFeeColumns adds the Economics v2 order-fee record (asset + legs in units).
func migrateOrderFeeColumns(db *sql.DB, table string) error {
	for _, col := range []string{
		`fee_asset TEXT NOT NULL DEFAULT ''`,
		`fee_burn_units INTEGER NOT NULL DEFAULT 0`,
		`fee_platform_units INTEGER NOT NULL DEFAULT 0`,
		`fee_sup_units INTEGER NOT NULL DEFAULT 0`,
	} {
		if _, err := db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + col); err != nil {
			if !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return err
			}
		}
	}
	return nil
}

func migrateFuzzSettleOutbox(db *sql.DB) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS fuzz_settle_outbox (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			campaign_id TEXT NOT NULL,
			kind TEXT NOT NULL,
			miner_address TEXT NOT NULL DEFAULT '',
			severity TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'pending',
			created_at INTEGER NOT NULL,
			applied_at INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE INDEX IF NOT EXISTS idx_fuzz_settle_outbox_pending ON fuzz_settle_outbox(status, id)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			return err
		}
	}
	for _, col := range []string{
		`ALTER TABLE fuzz_work_items ADD COLUMN miner_address TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE fuzz_work_items ADD COLUMN settle_run_status TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE fuzz_work_items ADD COLUMN settle_finding_status TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE fuzz_work_items ADD COLUMN settle_finding_severity TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE fuzz_work_items ADD COLUMN settle_run_outbox_id INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE fuzz_work_items ADD COLUMN settle_finding_outbox_id INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE fuzz_settle_outbox ADD COLUMN work_item_id INTEGER NOT NULL DEFAULT 0`,
	} {
		if _, err := db.Exec(col); err != nil {
			if !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return err
			}
		}
	}
	// UNIQUE must live in migrate (not only runtime ensure) so migrate-only DBs cannot
	// duplicate outbox rows before the first EnqueueSettleOutbox.
	_, _ = db.Exec(`
		DELETE FROM fuzz_settle_outbox
		 WHERE id NOT IN (
		   SELECT MIN(id) FROM fuzz_settle_outbox
		    GROUP BY campaign_id, kind, miner_address, severity, COALESCE(work_item_id,0)
		 )`)
	if _, err := db.Exec(`
		CREATE UNIQUE INDEX IF NOT EXISTS idx_fuzz_settle_outbox_uq
		 ON fuzz_settle_outbox(campaign_id, kind, miner_address, severity, work_item_id)`); err != nil {
		return err
	}
	return nil
}

// migrateFuzzSettleApplied records durable pull-settle event IDs so ACK loss cannot double-pay.
func migrateFuzzSettleApplied(db *sql.DB) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS fuzz_settle_applied (
			event_id TEXT PRIMARY KEY,
			campaign_id TEXT NOT NULL,
			kind TEXT NOT NULL,
			applied_at INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_fuzz_settle_applied_campaign ON fuzz_settle_applied(campaign_id, kind)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			return err
		}
	}
	return nil
}

// migrateFuzzPoolCorpus adds shared scheduling corpus + claim-time expected inputs (P3 guided pilot).
func migrateFuzzPoolCorpus(db *sql.DB) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS fuzz_pool_corpus (
			campaign_id TEXT NOT NULL,
			input_u64 INTEGER NOT NULL,
			input_bytes BLOB NOT NULL DEFAULT X'',
			energy INTEGER NOT NULL DEFAULT 1,
			edge_bucket INTEGER NOT NULL DEFAULT 0,
			path_bucket INTEGER NOT NULL DEFAULT 0,
			is_crash INTEGER NOT NULL DEFAULT 0,
			first_seen_at INTEGER NOT NULL,
			last_seen_at INTEGER NOT NULL,
			exec_count INTEGER NOT NULL DEFAULT 1,
			PRIMARY KEY (campaign_id, input_u64),
			FOREIGN KEY(campaign_id) REFERENCES fuzz_campaigns(id) ON DELETE CASCADE
		)`,
		`CREATE INDEX IF NOT EXISTS idx_fuzz_pool_corpus_campaign_energy ON fuzz_pool_corpus(campaign_id, energy DESC, last_seen_at DESC)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			return err
		}
	}
	for _, col := range []string{
		`ALTER TABLE fuzz_work_items ADD COLUMN expected_input_u64 INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE fuzz_work_items ADD COLUMN expected_input_bytes BLOB NOT NULL DEFAULT X''`,
		`ALTER TABLE fuzz_work_items ADD COLUMN expected_input_locked INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE fuzz_work_items ADD COLUMN corpus_snapshot_json BLOB NOT NULL DEFAULT X''`,
		`ALTER TABLE fuzz_work_items ADD COLUMN corpus_snapshot_sha256 TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE fuzz_pool_corpus ADD COLUMN input_bytes BLOB NOT NULL DEFAULT X''`,
	} {
		if _, err := db.Exec(col); err != nil {
			if !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				return err
			}
		}
	}
	return nil
}

// migrateFuzzCorpusNamespace adds cross-campaign corpus reuse keyed by pack/owner namespace.
func migrateFuzzCorpusNamespace(db *sql.DB) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS fuzz_corpus_namespace (
			namespace TEXT NOT NULL,
			input_u64 INTEGER NOT NULL,
			input_bytes BLOB NOT NULL DEFAULT X'',
			energy INTEGER NOT NULL DEFAULT 1,
			edge_bucket INTEGER NOT NULL DEFAULT 0,
			path_bucket INTEGER NOT NULL DEFAULT 0,
			is_crash INTEGER NOT NULL DEFAULT 0,
			first_seen_at INTEGER NOT NULL,
			last_seen_at INTEGER NOT NULL,
			exec_count INTEGER NOT NULL DEFAULT 1,
			PRIMARY KEY (namespace, input_u64)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_fuzz_corpus_namespace_energy ON fuzz_corpus_namespace(namespace, energy DESC, last_seen_at DESC)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			return err
		}
	}
	return nil
}

// migrateHuntHarnessArtifacts stores published Hunt ASAN harness binaries for pool workers.
func migrateHuntHarnessArtifacts(db *sql.DB) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS hunt_harness_artifacts (
			harness_hash TEXT PRIMARY KEY,
			binary_blob BLOB NOT NULL,
			byte_size INTEGER NOT NULL,
			source_rel TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL
		)`,
		`ALTER TABLE hunt_harness_artifacts ADD COLUMN content_sha256 TEXT NOT NULL DEFAULT ''`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				continue
			}
			return err
		}
	}
	return nil
}

// migrateFuzzWorkCanary marks Dig challenge shards for CLEAN canary_miss rejection.
func migrateFuzzWorkCanary(db *sql.DB) error {
	_, err := db.Exec(`ALTER TABLE fuzz_work_items ADD COLUMN is_canary INTEGER NOT NULL DEFAULT 0`)
	if err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
		return err
	}
	return nil
}

// migrateFuzzWorkHuntProven persists coordinator-proven Hunt novelty across restarts (audit M3).
func migrateFuzzWorkHuntProven(db *sql.DB) error {
	cols := []string{
		`ALTER TABLE fuzz_work_items ADD COLUMN hunt_proven_edges INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE fuzz_work_items ADD COLUMN hunt_proven_seeds INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE fuzz_work_items ADD COLUMN hunt_proven_crashes INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE fuzz_work_items ADD COLUMN hunt_proven_engine TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE fuzz_work_items ADD COLUMN hunt_proven_engine_ver TEXT NOT NULL DEFAULT ''`,
	}
	for _, q := range cols {
		if _, err := db.Exec(q); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return err
		}
	}
	return nil
}

// migrateFuzzWorkLeaseChurnRequeues counts how often a shard was returned to the
// queue after lease churn. attempts resets on that handoff; this counter does not.
func migrateFuzzWorkLeaseChurnRequeues(db *sql.DB) error {
	_, err := db.Exec(`ALTER TABLE fuzz_work_items ADD COLUMN lease_churn_requeues INTEGER NOT NULL DEFAULT 0`)
	if err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
		return err
	}
	return nil
}

// migrateOrderFoundNonces rejects reused (order_task_id, found_nonce) so multi-solve escrow cannot re-drain one PoH hit.
func migrateOrderFoundNonces(db *sql.DB) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS order_found_nonces (
			order_task_id TEXT NOT NULL,
			found_nonce INTEGER NOT NULL,
			block_hash TEXT NOT NULL DEFAULT '',
			recorded_at INTEGER NOT NULL,
			PRIMARY KEY (order_task_id, found_nonce)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_order_found_nonces_order ON order_found_nonces(order_task_id)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			return err
		}
	}
	return nil
}
