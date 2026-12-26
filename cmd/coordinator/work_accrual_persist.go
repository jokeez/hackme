package main

import (
	"context"
	"database/sql"
	"log"
	"strings"
	"sync"
	"time"

	"hackme/internal/chain"
)

// Durable worker accrual (payout_hmc / attempts) across coordinator restarts.
// Settlement already uses session_anchor to avoid double-pay when counters reset;
// without persistence, unsettled session growth is silently abandoned on restart.

const workerAccrualTable = `
CREATE TABLE IF NOT EXISTS worker_accrual (
  worker_id TEXT PRIMARY KEY,
  accepted_ranges INTEGER NOT NULL DEFAULT 0,
  accepted_hits INTEGER NOT NULL DEFAULT 0,
  accepted_attempts INTEGER NOT NULL DEFAULT 0,
  payout_hmc REAL NOT NULL DEFAULT 0,
  payout_units INTEGER NOT NULL DEFAULT 0,
  payout_sup REAL NOT NULL DEFAULT 0,
  payout_address TEXT NOT NULL DEFAULT '',
  signed_submits INTEGER NOT NULL DEFAULT 0,
  last_ghs REAL NOT NULL DEFAULT 0,
  peak_ghs REAL NOT NULL DEFAULT 0,
  last_seen_unix INTEGER NOT NULL DEFAULT 0,
  last_poh_seen_unix INTEGER NOT NULL DEFAULT 0,
  last_fuzz_seen_unix INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL DEFAULT 0
)`

// Append-only accrual journal (units). Watermark stays in worker_accrual; deltas land here.
const workerAccrualJournalTable = `
CREATE TABLE IF NOT EXISTS accrual_journal (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  worker_id TEXT NOT NULL,
  delta_units INTEGER NOT NULL DEFAULT 0,
  payout_units INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_accrual_journal_worker_ts ON accrual_journal(worker_id, created_at);
`

// Durable revoke tombstone: survives crash between stale persist INSERT and epoch purge
// so loadWorkerAccruals / settle cannot resurrect unpaid after revoke.
const workerAccrualRevokedTable = `
CREATE TABLE IF NOT EXISTS worker_accrual_revoked (
  worker_id TEXT PRIMARY KEY,
  revoked_at INTEGER NOT NULL DEFAULT 0
)`

func migrateWorkerAccrualTable(db *sql.DB) error {
	if db == nil {
		return nil
	}
	if _, err := db.Exec(workerAccrualTable); err != nil {
		return err
	}
	_, _ = db.Exec(`ALTER TABLE worker_accrual ADD COLUMN payout_units INTEGER NOT NULL DEFAULT 0`)
	_, _ = db.Exec(`ALTER TABLE worker_accrual ADD COLUMN last_client_ip TEXT NOT NULL DEFAULT ''`)
	_, _ = db.Exec(`UPDATE worker_accrual SET payout_units = CAST(ROUND(payout_hmc * 100000000) AS INTEGER) WHERE payout_units = 0 AND payout_hmc > 0`)
	_, _ = db.Exec(workerAccrualJournalTable)
	_, _ = db.Exec(workerAccrualRevokedTable)
	ensureSharePriceJournal(db)
	ensurePoolPayDayTable(db)
	return nil
}

func (m *workManager) loadWorkerAccruals() {
	if m == nil || m.dedupDB == nil {
		return
	}
	rows, err := m.dedupDB.Query(`
SELECT a.worker_id, a.accepted_ranges, a.accepted_hits, a.accepted_attempts,
       a.payout_hmc, COALESCE(a.payout_units,0), a.payout_sup, a.payout_address, a.signed_submits,
       a.last_ghs, a.peak_ghs, a.last_seen_unix, a.last_poh_seen_unix, a.last_fuzz_seen_unix,
       COALESCE(a.last_client_ip,'')
FROM worker_accrual a
LEFT JOIN worker_accrual_revoked r ON r.worker_id = a.worker_id
WHERE r.worker_id IS NULL`)
	if err != nil {
		log.Printf("worker accrual load: %v", err)
		return
	}
	defer rows.Close()

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.worker == nil {
		m.worker = map[string]workerPayoutStat{}
	}
	var n int
	var sumHMC, sumSUP float64
	for rows.Next() {
		var id, addr string
		var st workerPayoutStat
		if err := rows.Scan(&id, &st.AcceptedRanges, &st.AcceptedHits, &st.AcceptedAtt,
			&st.PayoutHMC, &st.PayoutUnits, &st.PayoutSUP, &addr, &st.SignedSubmits,
			&st.LastHashrateGHS, &st.PeakHashrateGHS, &st.LastSeenUnix, &st.LastPoHSeenUnix, &st.LastFuzzSeenUnix,
			&st.LastClientIP); err != nil {
			log.Printf("worker accrual scan: %v", err)
			continue
		}
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		st.PayoutAddress = strings.TrimSpace(addr)
		// Units authoritative (float is UI mirror). Legacy float→units only when units unset.
		if st.PayoutUnits == 0 && st.PayoutHMC > 0 {
			st.PayoutUnits = chain.HMCToUnits(st.PayoutHMC)
		}
		st.PayoutHMC = chain.UnitsToHMC(st.PayoutUnits)
		// Prefer any already-warm in-memory row (tests); else restore durable.
		// A warm row that has not yet learned the client IP still takes the durable bind.
		if cur, ok := m.worker[id]; ok && (cur.PayoutHMC > 0 || cur.AcceptedAtt > 0) {
			if strings.TrimSpace(cur.LastClientIP) == "" && strings.TrimSpace(st.LastClientIP) != "" {
				cur.LastClientIP = st.LastClientIP
				m.worker[id] = cur
			}
			continue
		}
		if m.shareStrict {
			// PPS era: do not rehydrate FORCE/calib GH into pool M; re-earn via shares/wall.
			st.LastHashrateGHS = 0
			st.PeakHashrateGHS = 0
		}
		m.worker[id] = st
		sumHMC += st.PayoutHMC
		sumSUP += st.PayoutSUP
		n++
	}
	if err := rows.Err(); err != nil {
		log.Printf("worker accrual rows: %v", err)
	}
	// Rebuild fleet totals from durable rows when memory was empty/ephemeral.
	if n > 0 && m.totalPayoutHMC == 0 && m.totalPayoutSUP == 0 {
		m.totalPayoutHMC = sumHMC
		m.totalPayoutSUP = sumSUP
	}
	if n > 0 {
		log.Printf("worker accrual: restored %d worker(s) payout_hmc=%.6f payout_sup=%.6f", n, m.totalPayoutHMC, m.totalPayoutSUP)
	}
}

func (m *workManager) fetchDurableAccrual(workerID string) (workerPayoutStat, bool) {
	var st workerPayoutStat
	if m == nil || m.dedupDB == nil {
		return st, false
	}
	workerID = strings.TrimSpace(workerID)
	if workerID == "" {
		return st, false
	}
	if m.accrualRevoked(workerID) {
		return st, false
	}
	var addr string
	err := m.dedupDB.QueryRow(`
SELECT accepted_ranges, accepted_hits, accepted_attempts,
       payout_hmc, COALESCE(payout_units,0), payout_sup, payout_address, signed_submits,
       last_ghs, peak_ghs, last_seen_unix, last_poh_seen_unix, last_fuzz_seen_unix,
       COALESCE(last_client_ip,'')
FROM worker_accrual WHERE worker_id=?`, workerID).Scan(
		&st.AcceptedRanges, &st.AcceptedHits, &st.AcceptedAtt,
		&st.PayoutHMC, &st.PayoutUnits, &st.PayoutSUP, &addr, &st.SignedSubmits,
		&st.LastHashrateGHS, &st.PeakHashrateGHS, &st.LastSeenUnix, &st.LastPoHSeenUnix, &st.LastFuzzSeenUnix,
		&st.LastClientIP)
	if err != nil {
		return st, false
	}
	st.PayoutAddress = strings.TrimSpace(addr)
	if st.PayoutUnits == 0 && st.PayoutHMC > 0 {
		st.PayoutUnits = chain.HMCToUnits(st.PayoutHMC)
	}
	st.PayoutHMC = chain.UnitsToHMC(st.PayoutUnits)
	return st, true
}

// prefetchWorkerAccrual hydrates a missing in-memory row from durable store.
// Must NOT run while holding m.mu (SQLite under the submit lock stalls the pool).
func (m *workManager) prefetchWorkerAccrual(workerID string) {
	if m == nil || m.dedupDB == nil {
		return
	}
	workerID = strings.TrimSpace(workerID)
	if workerID == "" {
		return
	}
	m.mu.Lock()
	_, exists := m.worker[workerID]
	m.mu.Unlock()
	if exists {
		return
	}
	st, ok := m.fetchDurableAccrual(workerID)
	if !ok {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.worker == nil {
		m.worker = map[string]workerPayoutStat{}
	}
	if _, exists := m.worker[workerID]; exists {
		return
	}
	if m.shareStrict {
		st.LastHashrateGHS = 0
		st.PeakHashrateGHS = 0
	}
	m.worker[workerID] = st
	m.totalPayoutHMC += st.PayoutHMC
	m.totalPayoutSUP += st.PayoutSUP
}

// ensureWorkerAccrualLocked returns the in-memory accrual row (possibly empty).
// Caller must hold m.mu. Prefer prefetchWorkerAccrual before taking the lock.
func (m *workManager) ensureWorkerAccrualLocked(workerID string) workerPayoutStat {
	if m == nil {
		return workerPayoutStat{}
	}
	if m.worker == nil {
		m.worker = map[string]workerPayoutStat{}
	}
	workerID = strings.TrimSpace(workerID)
	if workerID == "" {
		return workerPayoutStat{}
	}
	return m.worker[workerID]
}

var (
	accrualPersistMu   sync.Mutex
	accrualPersistLast = map[string]int64{}
	// accrualDirty marks a credit that the 2s throttle skipped or a write that failed.
	// A trailing persist flushes it; the throttle must not drop the last credit of a burst.
	accrualDirty = map[string]bool{}
	accrualTrail = map[string]bool{}
)

func accrualPersistMinGapSec() int64 {
	return 2 // throttle DB writes on the hot submit path
}

// scheduleAccrualTrail flushes a throttled or failed credit once the gap elapses.
// force=true so the trailing write is not dropped by the same throttle.
func (m *workManager) scheduleAccrualTrail(workerID string) {
	gap := time.Duration(accrualPersistMinGapSec()) * time.Second
	time.AfterFunc(gap, func() {
		accrualPersistMu.Lock()
		accrualTrail[workerID] = false
		dirty := accrualDirty[workerID]
		accrualPersistMu.Unlock()
		if dirty {
			m.persistWorkerAccrual(workerID, true)
		}
	})
}

// noteAccrualUnpersisted keeps a failed write dirty so the trailing flush retries it.
func (m *workManager) noteAccrualUnpersisted(workerID string) {
	if m == nil || workerID == "" {
		return
	}
	accrualPersistMu.Lock()
	accrualDirty[workerID] = true
	schedule := !accrualTrail[workerID]
	if schedule {
		accrualTrail[workerID] = true
	}
	accrualPersistMu.Unlock()
	if schedule {
		m.scheduleAccrualTrail(workerID)
	}
}

// clearAccrualDirtyIfCaughtUp drops the dirty bit only when memory is not ahead of
// the row just committed. A credit that landed during the write stays dirty.
func (m *workManager) clearAccrualDirtyIfCaughtUp(workerID string, persistedUnits uint64) {
	m.mu.Lock()
	st, ok := m.worker[workerID]
	m.mu.Unlock()
	memUnits := uint64(0)
	if ok {
		memUnits = st.PayoutUnits
		if memUnits == 0 && st.PayoutHMC > 0 {
			memUnits = chain.HMCToUnits(st.PayoutHMC)
		}
	}
	accrualPersistMu.Lock()
	defer accrualPersistMu.Unlock()
	if !ok || memUnits <= persistedUnits {
		delete(accrualDirty, workerID)
		return
	}
	if !accrualTrail[workerID] {
		accrualTrail[workerID] = true
		accrualDirty[workerID] = true
		go m.scheduleAccrualTrail(workerID)
	} else {
		accrualDirty[workerID] = true
	}
}

// deleteWorkerAccrualLocked removes durable unpaid for workerID and stamps a revoke tombstone.
// Caller must hold m.mu. Safe no-op when DB is nil.
func (m *workManager) deleteWorkerAccrualLocked(workerID string) {
	if m == nil || m.dedupDB == nil {
		return
	}
	workerID = strings.TrimSpace(workerID)
	if workerID == "" {
		return
	}
	now := time.Now().Unix()
	if _, err := m.dedupDB.Exec(
		`INSERT INTO worker_accrual_revoked(worker_id, revoked_at) VALUES(?,?)
		 ON CONFLICT(worker_id) DO UPDATE SET revoked_at=excluded.revoked_at`,
		workerID, now); err != nil {
		log.Printf("worker accrual tombstone id=%s err=%v", sanitizeLogToken(workerID), err)
	}
	// Mark in memory even if the INSERT failed: a later clear must then try the DELETE.
	if m.accrualRevokedMem != nil {
		m.accrualRevokedMem[workerID] = struct{}{}
	}
	if _, err := m.dedupDB.Exec(`DELETE FROM worker_accrual WHERE worker_id=?`, workerID); err != nil {
		// Avoid logging raw worker_id (code-scanning go/log-injection); token is sanitized.
		log.Printf("worker accrual revoke id=%s err=%v", sanitizeLogToken(workerID), err)
	}
	accrualPersistMu.Lock()
	delete(accrualPersistLast, workerID)
	delete(accrualDirty, workerID)
	delete(accrualTrail, workerID)
	accrualPersistMu.Unlock()
}

// clearAccrualRevokedLocked drops the tombstone so a soft-revoked worker can accrue again.
// Caller must hold m.mu. No-op when permabanned (submit path should not clear).
func (m *workManager) clearAccrualRevokedLocked(workerID string) {
	if m == nil || m.dedupDB == nil {
		return
	}
	workerID = strings.TrimSpace(workerID)
	if workerID == "" {
		return
	}
	// Runs on every credited submit while m.mu is held. A synchronous DELETE here waited
	// out the 60s busy_timeout whenever another writer held the DB, freezing every
	// claim/submit (2026-11-12: 116 such waits in 10h, ~4.4h without blocks). Only
	// workers that actually carry a tombstone (rare) reach SQLite; the write stays
	// synchronous so it can never reorder with a later tombstone INSERT.
	if m.accrualRevokedMem != nil {
		if _, ok := m.accrualRevokedMem[workerID]; !ok {
			return
		}
	}
	if _, err := m.dedupDB.Exec(`DELETE FROM worker_accrual_revoked WHERE worker_id=?`, workerID); err != nil {
		log.Printf("worker accrual clear tombstone id=%s err=%v", sanitizeLogToken(workerID), err)
		return
	}
	if m.accrualRevokedMem != nil {
		delete(m.accrualRevokedMem, workerID)
	}
}

// loadAccrualRevokedMem fills the in-memory tombstone set from SQLite (attach time,
// before the coordinator serves). On error the set stays nil → DB fallback.
func (m *workManager) loadAccrualRevokedMem() {
	if m == nil || m.dedupDB == nil {
		return
	}
	rows, err := m.dedupDB.Query(`SELECT worker_id FROM worker_accrual_revoked`)
	if err != nil {
		log.Printf("worker accrual tombstones load: %v (submit falls back to SQLite)", err)
		return
	}
	defer rows.Close()
	set := map[string]struct{}{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			log.Printf("worker accrual tombstones load: %v (submit falls back to SQLite)", err)
			return
		}
		set[strings.TrimSpace(id)] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		log.Printf("worker accrual tombstones load: %v (submit falls back to SQLite)", err)
		return
	}
	m.mu.Lock()
	m.accrualRevokedMem = set
	m.mu.Unlock()
}

func (m *workManager) accrualRevoked(workerID string) bool {
	if m == nil || m.dedupDB == nil {
		return false
	}
	workerID = strings.TrimSpace(workerID)
	if workerID == "" {
		return false
	}
	var n int
	err := m.dedupDB.QueryRow(`SELECT COUNT(1) FROM worker_accrual_revoked WHERE worker_id=?`, workerID).Scan(&n)
	return err == nil && n > 0
}

// bumpAccrualEpochLocked invalidates in-flight persist snapshots for workerID.
// Caller must hold m.mu. Prune must NOT call this — durable unpaid must survive UI prune.
func (m *workManager) bumpAccrualEpochLocked(workerID string) {
	if m == nil {
		return
	}
	workerID = strings.TrimSpace(workerID)
	if workerID == "" {
		return
	}
	m.accrualEpochMu.Lock()
	defer m.accrualEpochMu.Unlock()
	if m.accrualEpoch == nil {
		m.accrualEpoch = map[string]uint64{}
	}
	m.accrualEpoch[workerID]++
	if m.accrualEpoch[workerID] == 0 {
		m.accrualEpoch[workerID] = 1
	}
}

// accrualEpochLocked reads the epoch; callable with or without m.mu held.
func (m *workManager) accrualEpochLocked(workerID string) uint64 {
	if m == nil {
		return 0
	}
	m.accrualEpochMu.Lock()
	defer m.accrualEpochMu.Unlock()
	if m.accrualEpoch == nil {
		return 0
	}
	return m.accrualEpoch[workerID]
}

// testHookAccrualAfterBegin is a test seam: called while persistWorkerAccrual holds
// the SQLite write lock (after BEGIN IMMEDIATE). Always nil in production.
var testHookAccrualAfterBegin func()

func (m *workManager) persistWorkerAccrual(workerID string, force bool) {
	if m == nil || m.dedupDB == nil {
		return
	}
	workerID = strings.TrimSpace(workerID)
	if workerID == "" {
		return
	}
	now := time.Now().Unix()
	if !force {
		accrualPersistMu.Lock()
		last := accrualPersistLast[workerID]
		if now-last < accrualPersistMinGapSec() {
			accrualDirty[workerID] = true
			schedule := !accrualTrail[workerID]
			if schedule {
				accrualTrail[workerID] = true
			}
			accrualPersistMu.Unlock()
			if schedule {
				m.scheduleAccrualTrail(workerID)
			}
			return
		}
		accrualPersistLast[workerID] = now
		accrualPersistMu.Unlock()
	}

	m.mu.Lock()
	st, ok := m.worker[workerID]
	if !ok {
		m.mu.Unlock()
		// Prune removed memory on purpose — leave durable unpaid alone.
		return
	}
	epoch := m.accrualEpochLocked(workerID)
	snap := st
	m.mu.Unlock()

	// Tombstone wins over any stale snapshot (crash-safe vs epoch-only purge).
	if m.accrualRevoked(workerID) {
		if _, err := m.dedupDB.Exec(`DELETE FROM worker_accrual WHERE worker_id=?`, workerID); err != nil {
			log.Printf("worker accrual tombstone purge id=%s err=%v", sanitizeLogToken(workerID), err)
		}
		return
	}

	// Monotonic upsert: a delayed goroutine must not overwrite a newer row.
	// SHARE_STRICT found-bonus can raise payout_units while accepted_attempts stays
	// flat (0) — gate on units too, or stale persist clobbers unpaid found credit.
	pu := snap.PayoutUnits
	if pu == 0 && snap.PayoutHMC > 0 {
		pu = chain.HMCToUnits(snap.PayoutHMC)
	}
	hmcMirror := chain.UnitsToHMC(pu)

	// BEGIN IMMEDIATE: a deferred tx reads first and then upgrades to write, which fails at once
	// with SQLITE_BUSY_SNAPSHOT (517) when another writer committed in between — busy_timeout
	// never applies. ~1000 accrual persists/day were lost that way under D1 load.
	ctx := context.Background()
	tx, err := m.dedupDB.Conn(ctx)
	if err != nil {
		log.Printf("worker accrual conn id=%s err=%v", sanitizeLogToken(workerID), err)
		return
	}
	defer tx.Close()
	if _, err := tx.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		log.Printf("worker accrual begin id=%s err=%v", sanitizeLogToken(workerID), err)
		m.noteAccrualUnpersisted(workerID)
		return
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = tx.ExecContext(ctx, `ROLLBACK`)
		}
	}()
	if testHookAccrualAfterBegin != nil {
		testHookAccrualAfterBegin()
	}
	var revoked int
	_ = tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM worker_accrual_revoked WHERE worker_id=?`, workerID).Scan(&revoked)
	if revoked > 0 {
		_, _ = tx.ExecContext(ctx, `DELETE FROM worker_accrual WHERE worker_id=?`, workerID)
		if _, err := tx.ExecContext(ctx, `COMMIT`); err == nil {
			committed = true
		}
		return
	}
	// Epoch may have moved (forfeit/revoke) after we snapped — abandon before any UPSERT
	// so a stale high watermark cannot land and then race a soft-recovery persist.
	// Epoch only (accrualEpochMu) — never m.mu while holding the SQLite write lock.
	epochAlive := m.accrualEpochLocked(workerID) == epoch
	if !epochAlive {
		return
	}
	var prevUnits uint64
	_ = tx.QueryRowContext(ctx, `SELECT COALESCE(payout_units,0) FROM worker_accrual WHERE worker_id=?`, workerID).Scan(&prevUnits)
	res, err := tx.ExecContext(ctx, `
INSERT INTO worker_accrual (
  worker_id, accepted_ranges, accepted_hits, accepted_attempts,
  payout_hmc, payout_units, payout_sup, payout_address, signed_submits,
  last_ghs, peak_ghs, last_seen_unix, last_poh_seen_unix, last_fuzz_seen_unix, last_client_ip, updated_at
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(worker_id) DO UPDATE SET
  accepted_ranges=excluded.accepted_ranges,
  accepted_hits=excluded.accepted_hits,
  accepted_attempts=excluded.accepted_attempts,
  payout_hmc=excluded.payout_hmc,
  payout_units=excluded.payout_units,
  payout_sup=excluded.payout_sup,
  -- Flat watermark + stale snap must not clobber a newer rebind address.
  payout_address=CASE
    WHEN excluded.payout_units > worker_accrual.payout_units
      OR excluded.accepted_attempts > worker_accrual.accepted_attempts
      THEN excluded.payout_address
    ELSE worker_accrual.payout_address
  END,
  signed_submits=excluded.signed_submits,
  last_ghs=excluded.last_ghs,
  peak_ghs=excluded.peak_ghs,
  last_seen_unix=excluded.last_seen_unix,
  last_poh_seen_unix=excluded.last_poh_seen_unix,
  last_fuzz_seen_unix=excluded.last_fuzz_seen_unix,
  -- An empty snap must not erase a bind already recorded for this worker.
  last_client_ip=CASE WHEN excluded.last_client_ip != '' THEN excluded.last_client_ip ELSE worker_accrual.last_client_ip END,
  updated_at=excluded.updated_at
WHERE excluded.accepted_attempts >= worker_accrual.accepted_attempts
  AND excluded.payout_units >= worker_accrual.payout_units
`, workerID, snap.AcceptedRanges, snap.AcceptedHits, snap.AcceptedAtt,
		hmcMirror, pu, snap.PayoutSUP, strings.TrimSpace(snap.PayoutAddress), snap.SignedSubmits,
		snap.LastHashrateGHS, snap.PeakHashrateGHS, snap.LastSeenUnix, snap.LastPoHSeenUnix, snap.LastFuzzSeenUnix,
		strings.TrimSpace(snap.LastClientIP), now)
	if err != nil {
		log.Printf("worker accrual persist id=%s err=%v", sanitizeLogToken(workerID), err)
		m.noteAccrualUnpersisted(workerID)
		return
	}
	n, _ := res.RowsAffected()
	if n > 0 && pu > prevUnits {
		delta := pu - prevUnits
		if _, jerr := tx.ExecContext(ctx, `
INSERT INTO accrual_journal (worker_id, delta_units, payout_units, created_at)
VALUES (?, ?, ?, ?)`, workerID, delta, pu, now); jerr != nil {
			log.Printf("accrual journal id=%s err=%v", sanitizeLogToken(workerID), jerr)
			m.noteAccrualUnpersisted(workerID)
			return
		}
	}
	// Re-check epoch before COMMIT: forfeit/revoke may have bumped during UPSERT.
	epochAlive = m.accrualEpochLocked(workerID) == epoch
	if !epochAlive {
		return // ROLLBACK via defer — do not publish stale unpaid
	}
	if _, err := tx.ExecContext(ctx, `COMMIT`); err != nil {
		log.Printf("worker accrual commit id=%s err=%v", sanitizeLogToken(workerID), err)
		m.noteAccrualUnpersisted(workerID)
		return
	}
	committed = true
	accrualPersistMu.Lock()
	accrualPersistLast[workerID] = time.Now().Unix()
	accrualPersistMu.Unlock()
	m.clearAccrualDirtyIfCaughtUp(workerID, pu)

	// Belt-and-suspenders: if epoch moved in the commit window, drop the row only.
	// Do NOT re-stamp worker_accrual_revoked — that would tombstone a soft-revoked
	// worker who already cleared the tombstone and started a fresh unpaid session.
	cur := m.accrualEpochLocked(workerID)
	if cur != epoch {
		if _, err := m.dedupDB.Exec(`DELETE FROM worker_accrual WHERE worker_id=?`, workerID); err != nil {
			log.Printf("worker accrual stale-epoch purge id=%s err=%v", sanitizeLogToken(workerID), err)
		}
	}
}

// flushAllWorkerAccruals force-persists every in-memory row (SIGTERM / graceful stop).
func (m *workManager) flushAllWorkerAccruals() {
	if m == nil || m.dedupDB == nil {
		return
	}
	m.mu.Lock()
	ids := make([]string, 0, len(m.worker))
	for id := range m.worker {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	for _, id := range ids {
		m.persistWorkerAccrual(id, true)
	}
	if len(ids) > 0 {
		log.Printf("worker accrual: flushed %d worker(s) on shutdown", len(ids))
	}
}
