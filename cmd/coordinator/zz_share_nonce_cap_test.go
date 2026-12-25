package main

import (
	"testing"
	"time"
)

func TestShareNonceFloodRejectedBeforeHashing(t *testing.T) {
	wm := secWM(t)
	wm.submitPerMin = 0
	l := secClaim(t, wm, "w-cap", "HMC-aaaaaaaaaaaaaaaa")
	bad := make([]uint64, 0, maxShareNoncesPerSubmit+50)
	for n := l.base; n < l.base+l.size && len(bad) < maxShareNoncesPerSubmit+50; n++ {
		if !validFoundNoncePoH(n, l.sm, 3, l.prev, l.addr) {
			bad = append(bad, n)
		}
	}
	if len(bad) <= maxShareNoncesPerSubmit {
		t.Fatalf("need more than %d invalid nonces, got %d", maxShareNoncesPerSubmit, len(bad))
	}
	start := time.Now()
	reason, payout := secSubmit(wm, "w-cap", l, bad)
	if reason != "share_nonces_too_many" || payout != 0 {
		t.Fatalf("reason=%s payout=%v", reason, payout)
	}
	if time.Since(start) > 50*time.Millisecond {
		t.Fatalf("oversized submit took %s", time.Since(start))
	}
	if _, ok := wm.active[workKey{base: l.base, batch: l.size}]; !ok {
		t.Fatal("oversized reject must not burn the lease")
	}
	if wm.shareRejectBadPoH != 0 {
		t.Fatalf("oversized list was hashed: bad_poh=%d", wm.shareRejectBadPoH)
	}
}

func TestShareNonceCapStillAcceptsHonestFlood(t *testing.T) {
	wm := secWM(t)
	l := secClaim(t, wm, "w-honest", "HMC-aaaaaaaaaaaaaaaa")
	shares := honestShares(l, l.prev, l.addr, maxSharesPerSubmit)
	if len(shares) > maxShareNoncesPerSubmit {
		t.Fatalf("honest flood %d exceeds cap %d", len(shares), maxShareNoncesPerSubmit)
	}
	reason, payout := secSubmit(wm, "w-honest", l, shares)
	if reason != "" || payout <= 0 {
		t.Fatalf("honest shares rejected: reason=%s payout=%v", reason, payout)
	}
}
