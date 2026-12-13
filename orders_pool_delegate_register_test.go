package main

import (
	"context"
	"fmt"
	"sync"
	"testing"
)

func TestDelegateRegistrationCountIsAtomic(t *testing.T) {
	a, owner := newDelegateTestApp(t)
	ctx := context.Background()
	// Leave exactly one slot, then race independent writes for that slot.
	for i := 0; i < delegateMaxPerOwner-1; i++ {
		pub := fmt.Sprintf("%064x", i+1)
		if code, err := registerPoolDelegate(ctx, a.db, pub, owner, "", 1, 1); err != nil || code != "" {
			t.Fatalf("prefill: %q %v", code, err)
		}
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			code, err := registerPoolDelegate(ctx, a.db, fmt.Sprintf("%064x", i+100), owner, "", 1, 2)
			if err != nil || (code != "" && code != "too_many_delegates") {
				t.Errorf("registration: %q %v", code, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	var count int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM orders_pool_delegates WHERE owner_addr=? AND revoked_at=0`, owner).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != delegateMaxPerOwner {
		t.Fatalf("active delegates=%d, want %d", count, delegateMaxPerOwner)
	}
}

func TestDelegateRegistrationOwnerIsAtomic(t *testing.T) {
	a, ownerA := newDelegateTestApp(t)
	const ownerB = "HMC-bbbbbbbbbbbbbbbb"
	pub, _ := delegateKeyPair(t)
	start := make(chan struct{})
	type result struct {
		owner, code string
		err         error
	}
	results := make(chan result, 2)
	for _, owner := range []string{ownerA, ownerB} {
		go func(owner string) {
			<-start
			code, err := registerPoolDelegate(context.Background(), a.db, pub, owner, owner, 5, 1)
			results <- result{owner, code, err}
		}(owner)
	}
	close(start)
	var winner string
	for i := 0; i < 2; i++ {
		r := <-results
		if r.err != nil {
			t.Fatal(r.err)
		}
		switch r.code {
		case "":
			if winner != "" {
				t.Fatal("both owners registered the same key")
			}
			winner = r.owner
		case "delegate_key_taken":
		default:
			t.Fatalf("unexpected rejection %q", r.code)
		}
	}
	if winner == "" {
		t.Fatal("no registration won")
	}
	var stored string
	if err := a.db.QueryRow(`SELECT owner_addr FROM orders_pool_delegates WHERE pubkey_hex=?`, pub).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != winner {
		t.Fatalf("stored owner %q, winner %q", stored, winner)
	}
	// Updating the cap/unrevoking remains supported at the active-key limit.
	if code, err := registerPoolDelegate(context.Background(), a.db, pub, winner, "updated", 2, 2); err != nil || code != "" {
		t.Fatalf("winner update: %q %v", code, err)
	}
}
