package main

// Proves the pool's own sandbox finds a real bug class, end to end: the guard fixtures
// in testdata/guards model an integer-overflow bounds check (CWE-190 into CWE-125), and
// these tests push them through sandbox.ValidateCheckWasm — the gate a published order
// passes — and sandbox.InvokeCheck, which is how a Dig evaluates a candidate. A hit here
// is a hit the pool would record as a guard_violation and pay a bounty for.

import (
	"context"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hackme/internal/sandbox"
)

const (
	guardVulnPath  = "testdata/guards/overflow_bounds_check.wasm"
	guardFixedPath = "testdata/guards/overflow_bounds_check_fixed.wasm"
)

func loadGuard(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.FromSlash(path))
	if err != nil {
		t.Fatalf("guard fixture missing (see testdata/guards/README.md): %v", err)
	}
	return b
}

func TestGuardFixturesPassThePoolGate(t *testing.T) {
	ctx := context.Background()
	for _, p := range []string{guardVulnPath, guardFixedPath} {
		wasm := loadGuard(t, p)
		if err := sandbox.ValidateCheckWasm(ctx, wasm); err != nil {
			t.Fatalf("%s rejected by the pool gate: %v", p, err)
		}
		if len(wasm) > sandbox.MaxCheckWasmBytes() {
			t.Fatalf("%s is %d bytes, over the %d cap", p, len(wasm), sandbox.MaxCheckWasmBytes())
		}
	}
}

// The hand-worked input: offset 60000 + len 5536 is exactly 65536, which wraps to 0 in
// u16, so the narrow check sees an empty span and accepts it.
func TestGuardKnownOverflowInput(t *testing.T) {
	ctx := context.Background()
	n := uint64(60000) | uint64(5536)<<16 | uint64(0x5a)<<32

	hit, err := sandbox.InvokeCheck(ctx, loadGuard(t, guardVulnPath), n)
	if err != nil {
		t.Fatal(err)
	}
	if !hit {
		t.Fatal("the vulnerable guard did not report its own bug")
	}
	fixedHit, err := sandbox.InvokeCheck(ctx, loadGuard(t, guardFixedPath), n)
	if err != nil {
		t.Fatal(err)
	}
	if fixedHit {
		t.Fatal("the fixed guard reported a hit, which would be a false positive")
	}
}

// Inputs that must never be reported, so a bounty is not paid for nothing: the wrong
// record tag, a zero-length span, and a span that is genuinely in bounds.
func TestGuardRejectsWhatItShould(t *testing.T) {
	ctx := context.Background()
	wasm := loadGuard(t, guardVulnPath)
	for _, tc := range []struct {
		name string
		n    uint64
	}{
		{"wrong tag", uint64(60000) | uint64(5536)<<16 | uint64(0x41)<<32},
		{"zero length", uint64(60000) | uint64(0)<<16 | uint64(0x5a)<<32},
		{"in bounds", uint64(100) | uint64(200)<<16 | uint64(0x5a)<<32},
		{"correctly rejected, no wrap", uint64(4000) | uint64(5000)<<16 | uint64(0x5a)<<32},
	} {
		hit, err := sandbox.InvokeCheck(ctx, wasm, tc.n)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if hit {
			t.Fatalf("%s: reported a finding it should not have", tc.name)
		}
	}
}

// What a Dig does: draw nonces and evaluate. Fixed seed, so a regression that makes the
// bug unreachable fails here instead of quietly costing a customer a campaign.
func TestGuardIsFindableBySearch(t *testing.T) {
	if testing.Short() {
		t.Skip("evaluates the guard thousands of times")
	}
	ctx := context.Background()
	vuln := loadGuard(t, guardVulnPath)
	fixed := loadGuard(t, guardFixedPath)

	const budget = 20000
	rng := rand.New(rand.NewSource(20261207))
	var firstHit, hits int
	start := time.Now()
	for i := 1; i <= budget; i++ {
		hit, err := sandbox.InvokeCheck(ctx, vuln, rng.Uint64())
		if err != nil {
			t.Fatalf("invoke %d: %v", i, err)
		}
		if hit {
			hits++
			if firstHit == 0 {
				firstHit = i
			}
		}
	}
	if hits == 0 {
		t.Fatalf("no hit in %d evaluations: the fixture is findable, so this is a regression", budget)
	}
	t.Logf("vulnerable: first hit at %d, %d hits in %d (%.3f%%), %.0f evals/s",
		firstHit, hits, budget, 100*float64(hits)/budget, float64(budget)/time.Since(start).Seconds())

	// The identical nonce stream against the fixed guard: a single hit here is a false
	// positive, which costs a customer more trust than a miss costs them coverage.
	rng = rand.New(rand.NewSource(20261207))
	for i := 1; i <= budget; i++ {
		hit, err := sandbox.InvokeCheck(ctx, fixed, rng.Uint64())
		if err != nil {
			t.Fatalf("fixed invoke %d: %v", i, err)
		}
		if hit {
			t.Fatalf("the fixed guard reported a hit at evaluation %d", i)
		}
	}
}
