package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hackme/internal/chain"
	"hackme/internal/store"
	"hackme/internal/workersettle"
)

// High (fimasw): decoy bare-base claim must not flip fleet export key and
// re-pay lifetime accrual under a new settler wid (SettledUnits=0).
func TestFleetFoldSettlementKeyChurnDoesNotDoublePay(t *testing.T) {
	t.Setenv("HACKME_COORDINATOR_AUTO_PRUNE_IDLE", "0")
	const addrA = "0x1111111111111111111111111111111111111111"
	const addrB = "0x2222222222222222222222222222222222222222"
	const units = uint64(1_000_000_000) // 10 HMC

	wm := &workManager{
		worker: map[string]workerPayoutStat{
			"rig-gpu0": {PayoutUnits: units, PayoutAddress: addrA},
		},
		abuse:           make(map[string]workerAbuseState),
		active:          make(map[workKey]leaseRecord),
		dropReasonCount: map[string]uint64{},
	}

	w1 := wm.stats(true)["workers"].(map[string]workerPayoutStat)
	if w1["rig"].PayoutUnits != units || w1["rig"].PayoutAddress != addrA {
		t.Fatalf("fold broken: %#v", w1["rig"])
	}
	if _, ok := w1["rig-gpu0"]; ok {
		t.Fatal("member should be folded into rig")
	}

	// Attacker: one claim on bare base id with a different address.
	wm.notePayoutLock("rig", addrB)

	w2 := wm.stats(true)["workers"].(map[string]workerPayoutStat)
	if _, ok := w2["rig-gpu0"]; ok {
		t.Fatal("member exported separately after decoy bare-base claim")
	}
	folded := w2["rig"]
	if folded.PayoutUnits != units {
		t.Fatalf("folded units=%d want %d", folded.PayoutUnits, units)
	}
	if folded.PayoutAddress != addrA {
		t.Fatalf("folded address=%q want miner %q (decoy must not win)", folded.PayoutAddress, addrA)
	}
	// Settler still sees the same export key; watermark stays continuous.
	d := workersettle.ComputeAccrualDelta(folded.PayoutUnits, units, 0)
	if d.DeltaUnits != 0 {
		t.Fatalf("expected zero unpaid after prior settle under 'rig', got delta=%d", d.DeltaUnits)
	}
}

// Incomplete-fix twin: PoH submit + fuzz adopt must share notePayoutLock's
// fleet-decoy guard (canAdoptBlankPayoutLocked), not only unpaid-blank.
func TestFleetFoldDecoyAdoptRefusedOnPoHAndFuzzPaths(t *testing.T) {
	t.Setenv("HACKME_COORDINATOR_AUTO_PRUNE_IDLE", "0")
	const addrA = "0x1111111111111111111111111111111111111111"
	const addrB = "0x2222222222222222222222222222222222222222"
	wm := &workManager{
		worker: map[string]workerPayoutStat{
			"rig-gpu0": {PayoutUnits: 1_000_000_000, PayoutAddress: addrA},
		},
		abuse:           make(map[string]workerAbuseState),
		active:          make(map[workKey]leaseRecord),
		dropReasonCount: map[string]uint64{},
	}
	wm.mu.Lock()
	st := wm.worker["rig"] // missing → zero
	if wm.canAdoptBlankPayoutLocked("rig", st) {
		t.Fatal("bare-base adopt must refuse while fleet member present")
	}
	if !wm.canAdoptBlankPayoutLocked("solo", st) {
		t.Fatal("non-fleet blank row should allow first adopt")
	}
	wm.mu.Unlock()

	// Memory must stay free of decoy after refused notePayoutLock.
	wm.notePayoutLock("rig", addrB)
	wm.mu.Lock()
	if _, ok := wm.worker["rig"]; ok {
		t.Fatalf("decoy bare-base row planted: %#v", wm.worker["rig"])
	}
	wm.mu.Unlock()
}

// High: even if a 0-accrual decoy is already in memory (race / pre-fix path),
// fold must not remount unpaid -gpuN under a new settler wid.
func TestFleetFoldLiveDecoyDoesNotRemountMemberKey(t *testing.T) {
	t.Setenv("HACKME_COORDINATOR_AUTO_PRUNE_IDLE", "0")
	const addrA = "0x1111111111111111111111111111111111111111"
	const addrB = "0x2222222222222222222222222222222222222222"
	const units = uint64(1_000_000_000)
	wm := &workManager{
		worker: map[string]workerPayoutStat{
			"rig-gpu0": {PayoutUnits: units, PayoutAddress: addrA},
			// Force-planted decoy (bypasses notePayoutLock) — defense in depth.
			"rig": {PayoutAddress: addrB},
		},
		abuse:           make(map[string]workerAbuseState),
		active:          make(map[workKey]leaseRecord),
		dropReasonCount: map[string]uint64{},
	}
	w := wm.stats(true)["workers"].(map[string]workerPayoutStat)
	if _, ok := w["rig-gpu0"]; ok {
		t.Fatalf("live decoy remounted member: %#v", w)
	}
	folded := w["rig"]
	if folded.PayoutUnits != units || folded.PayoutAddress != addrA {
		t.Fatalf("fold after live decoy: %#v", folded)
	}
	d := workersettle.ComputeAccrualDelta(folded.PayoutUnits, units, 0)
	if d.DeltaUnits != 0 {
		t.Fatalf("watermark reopen delta=%d", d.DeltaUnits)
	}
}

// Claim-before-members: decoy plants while no -gpuN in memory; later member
// must still fold under 'rig' (folded unpaid gate), not remount.
func TestFleetFoldClaimBeforeMembersDoesNotRemount(t *testing.T) {
	t.Setenv("HACKME_COORDINATOR_AUTO_PRUNE_IDLE", "0")
	const addrA = "0x1111111111111111111111111111111111111111"
	const addrB = "0x2222222222222222222222222222222222222222"
	const units = uint64(1_000_000_000)
	wm := &workManager{
		worker:          map[string]workerPayoutStat{},
		abuse:           make(map[string]workerAbuseState),
		active:          make(map[workKey]leaseRecord),
		dropReasonCount: map[string]uint64{},
		maxWorkers:      100,
	}
	wm.notePayoutLock("rig", addrB) // members absent → plant allowed
	wm.mu.Lock()
	if wm.worker["rig"].PayoutAddress != addrB {
		t.Fatalf("expected decoy plant when members absent: %#v", wm.worker["rig"])
	}
	wm.worker["rig-gpu0"] = workerPayoutStat{PayoutUnits: units, PayoutAddress: addrA}
	wm.mu.Unlock()
	w := wm.stats(true)["workers"].(map[string]workerPayoutStat)
	if _, ok := w["rig-gpu0"]; ok {
		t.Fatalf("claim-before-members remounted: %#v", w)
	}
	folded := w["rig"]
	if folded.PayoutUnits != units || folded.PayoutAddress != addrA {
		t.Fatalf("fold after claim-before-members: %#v", folded)
	}
	d := workersettle.ComputeAccrualDelta(folded.PayoutUnits, units, 0)
	if d.DeltaUnits != 0 {
		t.Fatalf("watermark reopen delta=%d", d.DeltaUnits)
	}
}

// Real unpaid address conflict must still eject the stranger member.
func TestFleetFoldUnpaidConflictStillExportsSeparately(t *testing.T) {
	t.Setenv("HACKME_COORDINATOR_AUTO_PRUNE_IDLE", "0")
	const addrA = "0x1111111111111111111111111111111111111111"
	const addrB = "0x2222222222222222222222222222222222222222"
	wm := &workManager{
		worker: map[string]workerPayoutStat{
			"rig":      {PayoutUnits: 100_000_000, PayoutAddress: addrA},
			"rig-gpu0": {PayoutUnits: 200_000_000, PayoutAddress: addrB},
		},
		abuse:           make(map[string]workerAbuseState),
		active:          make(map[workKey]leaseRecord),
		dropReasonCount: map[string]uint64{},
	}
	w := wm.stats(true)["workers"].(map[string]workerPayoutStat)
	if _, ok := w["rig-gpu0"]; !ok {
		t.Fatalf("unpaid conflict must export member separately: %#v", w)
	}
	if w["rig"].PayoutAddress != addrA || w["rig"].PayoutUnits != 100_000_000 {
		t.Fatalf("base row: %#v", w["rig"])
	}
}

// Share-PPS credits the public base id even when adopt is refused. That blank
// unpaid row must not split -gpuN onto a new settler id.
func TestFleetFoldSharePPSBlankBaseDoesNotSplit(t *testing.T) {
	t.Setenv("HACKME_COORDINATOR_AUTO_PRUNE_IDLE", "0")
	const addrA = "0x1111111111111111111111111111111111111111"
	const units = uint64(1_000_000_000)
	if !shareMustNotCreditBareFleetBase("rig", "", true) {
		t.Fatal("blank base share must not be credited while members exist")
	}
	if shareMustNotCreditBareFleetBase("rig-gpu0", "", true) {
		t.Fatal("a gpu id is not the bare base")
	}
	wm := &workManager{
		worker: map[string]workerPayoutStat{
			"rig-gpu0": {PayoutUnits: units, PayoutAddress: addrA},
			"rig":      {PayoutUnits: 50_000_000},
		},
		abuse:           make(map[string]workerAbuseState),
		active:          make(map[workKey]leaseRecord),
		dropReasonCount: map[string]uint64{},
	}
	w := wm.stats(true)["workers"].(map[string]workerPayoutStat)
	if _, ok := w["rig-gpu0"]; ok {
		t.Fatalf("blank unpaid base split the fleet: %#v", w)
	}
	folded := w["rig"]
	if folded.PayoutUnits != units || folded.PayoutAddress != addrA {
		t.Fatalf("fold after blank base share: %#v", folded)
	}
	d := workersettle.ComputeAccrualDelta(folded.PayoutUnits, units, 0)
	if d.DeltaUnits != 0 {
		t.Fatalf("watermark reopen delta=%d", d.DeltaUnits)
	}
}

func fleetShareWM(t *testing.T) *workManager {
	t.Helper()
	t.Setenv("HACKME_COORDINATOR_AUTO_PRUNE_IDLE", "0")
	t.Setenv("HACKME_COORDINATOR_POOL_DAILY_BUDGET_HMC", "0")
	return &workManager{
		defaultBatch:         1 << 16,
		maxClaimBatch:        1 << 20,
		targetMod:            2_000_000,
		leaseSec:             60,
		leaseWorkSec:         3,
		rewardPerM:           1.0,
		baseRewardHMC:        0.01,
		shareDivisor:         1024,
		shareStrict:          true,
		pohFormulaVersion:    3,
		tipHash:              "abababababababababababababababababababababababababababababababab",
		tipHeight:            495_000,
		maxWorkers:           100,
		maxActiveLeases:      100,
		maxDedupEntries:      1000,
		active:               make(map[workKey]leaseRecord),
		worker:               make(map[string]workerPayoutStat),
		abuse:                make(map[string]workerAbuseState),
		dropReasonCount:      map[string]uint64{},
		acceptedResultHashes: make(map[string]struct{}),
		acceptedFoundNonces:  make(map[uint64]struct{}),
	}
}

func fleetShareSubmit(t *testing.T, wm *workManager, workerID string) (reason string, payout float64) {
	t.Helper()
	base, size, _, _, _, ok, why := wm.claim(workerID, wm.defaultBatch)
	if !ok {
		t.Fatalf("claim %s: %s", workerID, why)
	}
	k := workKey{base: base, batch: size}
	rec := wm.active[k]
	rec.IssuedAt = time.Now().Unix() - 2
	rec.IssuedAtMs = time.Now().UnixMilli() - 2000
	// Blake3 rejects an empty lease address. The claim HTTP path can stamp a
	// hint onto the lease without adopting it onto a bare fleet base.
	if strings.TrimSpace(rec.MinerAddress) == "" {
		rec.MinerAddress = "0x1111111111111111111111111111111111111111"
	}
	wm.active[k] = rec
	sm := rec.ShareMod
	if sm == 0 {
		sm = shareModForLease(rec.TargetMod, wm.shareDivisor, size)
	}
	var shares []uint64
	for n := base; n < base+size && len(shares) < 4; n++ {
		if chain.PohWorkBlake3(rec.PrevHash, rec.MinerAddress, n)%sm == 0 {
			shares = append(shares, n)
		}
	}
	if len(shares) == 0 {
		t.Fatal("no shares in lease")
	}
	_, reason, payout, _, _ = wm.submit(submitWorkRequest{
		WorkerID: workerID, BaseNonce: base, BatchSize: size, Attempts: size,
		HashrateGHS: 1, ShareNonces: shares,
	})
	return reason, payout
}

// Share-rate bookkeeping must not accrue HMC/SUP/units on the public fleet id,
// and must not open a new settler id for -gpuN.
func TestShareRateOnFleetBaseDoesNotAccrueOrSplit(t *testing.T) {
	const addrA = "0x1111111111111111111111111111111111111111"
	const addrB = "0x2222222222222222222222222222222222222222"
	const units = uint64(1_000_000_000)

	solo := fleetShareWM(t)
	if reason, payout := fleetShareSubmit(t, solo, "solo"); reason != "" || payout <= 0 {
		t.Fatalf("solo share must pay, reason=%q payout=%v", reason, payout)
	}
	if solo.worker["solo"].PayoutUnits == 0 || solo.worker["solo"].PayoutHMC <= 0 {
		t.Fatalf("solo accrual missing: %#v", solo.worker["solo"])
	}

	wm := fleetShareWM(t)
	wm.worker["rig-gpu0"] = workerPayoutStat{PayoutUnits: units, PayoutHMC: 10, PayoutAddress: addrA}
	wm.mu.Lock()
	if !wm.blockBareFleetBaseCreditLocked("rig", "") {
		t.Fatal("blank base must not credit")
	}
	if !wm.blockBareFleetBaseCreditLocked("rig", addrB) {
		t.Fatal("mismatched base address must not credit")
	}
	if wm.blockBareFleetBaseCreditLocked("rig", addrA) {
		t.Fatal("base address matching members may credit")
	}
	if wm.blockBareFleetBaseCreditLocked("rig-gpu0", "") {
		t.Fatal("gpu id is not the bare base")
	}
	wm.mu.Unlock()

	reason, payout := fleetShareSubmit(t, wm, "rig")
	if reason != "" || payout != 0 {
		t.Fatalf("bare base share reason=%q payout=%v", reason, payout)
	}
	if st, ok := wm.worker["rig"]; ok {
		if st.PayoutUnits != 0 || st.PayoutHMC != 0 || st.PayoutSUP != 0 {
			t.Fatalf("share-rate row accrued: %#v", st)
		}
	}
	w := wm.stats(true)["workers"].(map[string]workerPayoutStat)
	if _, ok := w["rig-gpu0"]; ok {
		t.Fatalf("blank base share split the fleet: %#v", w)
	}
	folded := w["rig"]
	if folded.PayoutUnits != units || folded.PayoutAddress != addrA {
		t.Fatalf("fold after bare share: %#v", folded)
	}
	if d := workersettle.ComputeAccrualDelta(folded.PayoutUnits, units, 0); d.DeltaUnits != 0 {
		t.Fatalf("watermark reopen delta=%d", d.DeltaUnits)
	}

	// Decoy address planted before -gpuN existed. A later share must not give
	// that row unpaid units: unpaid plus a different address ejects the GPUs.
	wm.worker["rig"] = workerPayoutStat{PayoutAddress: addrB}
	reason, payout = fleetShareSubmit(t, wm, "rig")
	if reason != "" || payout != 0 {
		t.Fatalf("mismatched base share reason=%q payout=%v", reason, payout)
	}
	st := wm.worker["rig"]
	if st.PayoutUnits != 0 || st.PayoutHMC != 0 || st.PayoutSUP != 0 {
		t.Fatalf("mismatched base accrued: %#v", st)
	}
	if st.PayoutAddress != addrB {
		t.Fatalf("decoy address changed: %#v", st)
	}
	w = wm.stats(true)["workers"].(map[string]workerPayoutStat)
	if _, ok := w["rig-gpu0"]; ok {
		t.Fatalf("mismatched base share split the fleet: %#v", w)
	}
	folded = w["rig"]
	if folded.PayoutUnits != units || folded.PayoutAddress != addrA {
		t.Fatalf("fold after mismatched share: %#v", folded)
	}
	if d := workersettle.ComputeAccrualDelta(folded.PayoutUnits, units, 0); d.DeltaUnits != 0 {
		t.Fatalf("watermark reopen after mismatch delta=%d", d.DeltaUnits)
	}
}

// Low share-rate returns before the credit write. The counters row must still
// carry no payout, and must not be created for a new bare base.
func TestShareRateRejectDoesNotAccrueBareFleetBase(t *testing.T) {
	const addrA = "0x1111111111111111111111111111111111111111"
	const units = uint64(1_000_000_000)
	wm := fleetShareWM(t)
	wm.shareRateMin = 0.99
	wm.shareRateMinExpected = 1
	wm.shareRateReject = true
	wm.worker["rig-gpu0"] = workerPayoutStat{PayoutUnits: units, PayoutHMC: 10, PayoutAddress: addrA}
	reason, payout := fleetShareSubmit(t, wm, "rig")
	if reason != "share_rate_low" || payout != 0 {
		t.Fatalf("reason=%q payout=%v", reason, payout)
	}
	if st, ok := wm.worker["rig"]; ok {
		if st.PayoutUnits != 0 || st.PayoutHMC != 0 || st.PayoutSUP != 0 {
			t.Fatalf("rate-reject row accrued: %#v", st)
		}
	}
	w := wm.stats(true)["workers"].(map[string]workerPayoutStat)
	if _, split := w["rig-gpu0"]; split {
		t.Fatalf("rate-reject split the fleet: %#v", w)
	}
	if w["rig"].PayoutUnits != units {
		t.Fatalf("fold units=%d", w["rig"].PayoutUnits)
	}
}

// Durable payout-lock load must not adopt a stranger onto the bare base or
// move lifetime accrual onto a new settler id.
func TestLoadPayoutLockBareBaseDoesNotSplit(t *testing.T) {
	const addrA = "0x1111111111111111111111111111111111111111"
	const addrB = "0x2222222222222222222222222222222222222222"
	const units = uint64(1_000_000_000)
	t.Setenv("HACKME_COORDINATOR_AUTO_PRUNE_IDLE", "0")
	db, err := store.Open(filepath.Join(t.TempDir(), "locks.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	wm := &workManager{
		worker: map[string]workerPayoutStat{
			"rig-gpu0": {PayoutUnits: units, PayoutHMC: 10, PayoutAddress: addrA, AcceptedAtt: 10},
		},
		abuse:           make(map[string]workerAbuseState),
		active:          make(map[workKey]leaseRecord),
		dropReasonCount: map[string]uint64{},
	}
	wm.attachDedupDB(db)
	if _, err := db.Exec(
		`INSERT INTO worker_payout_lock(worker_id, payout_address, seen_at) VALUES(?,?,?)`,
		"rig", addrB, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	wm.loadPayoutLocks()
	wm.mu.Lock()
	if st, ok := wm.worker["rig"]; ok {
		if st.PayoutAddress != "" || st.PayoutUnits != 0 || st.PayoutHMC != 0 || st.PayoutSUP != 0 {
			t.Fatalf("lock load adopted or accrued: %#v", st)
		}
	}
	wm.mu.Unlock()
	w := wm.stats(true)["workers"].(map[string]workerPayoutStat)
	if _, ok := w["rig-gpu0"]; ok {
		t.Fatalf("lock load split the fleet: %#v", w)
	}
	if w["rig"].PayoutUnits != units || w["rig"].PayoutAddress != addrA {
		t.Fatalf("fold after lock load: %#v", w["rig"])
	}
	if d := workersettle.ComputeAccrualDelta(w["rig"].PayoutUnits, units, 0); d.DeltaUnits != 0 {
		t.Fatalf("watermark reopen delta=%d", d.DeltaUnits)
	}
}
