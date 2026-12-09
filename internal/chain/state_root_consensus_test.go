package chain

import (
	"context"
	"errors"
	"testing"

	"hackme/internal/block"
)

func TestStateRootConsensusHeightGating(t *testing.T) {
	t.Setenv("HACKME_STATE_ROOT_CONSENSUS_HEIGHT", "")
	ResetStateRootConsensusHeightForTest()
	defer ResetStateRootConsensusHeightForTest()
	if StateRootConsensusHeight() != defaultStateRootConsensusHeight {
		t.Fatalf("default height = %d", StateRootConsensusHeight())
	}
	if StateRootConsensusActiveForIndex(1) {
		t.Fatal("must be off by default")
	}

	t.Setenv("HACKME_STATE_ROOT_CONSENSUS_HEIGHT", "700000")
	ResetStateRootConsensusHeightForTest()
	if got := StateRootConsensusHeight(); got != 700000 {
		t.Fatalf("env height = %d", got)
	}
	if StateRootConsensusActiveForIndex(699999) {
		t.Fatal("below height must be inactive")
	}
	if !StateRootConsensusActiveForIndex(700000) {
		t.Fatal("at height must be active")
	}
	if StateRootConsensusActiveForIndex(0) {
		t.Fatal("index 0 is never active")
	}
}

// liveStateRoot computes the chain's current account-state root the same way the producer
// and witness do, so a test can hand a block the right (or deliberately wrong) root.
func liveStateRoot(t *testing.T, s *Service, ctx context.Context) string {
	t.Helper()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	root, err := s.stateRoot(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// verify drives only the witness branch of stampStateRootShadow (rewrite=false) against the
// live state, so it returns exactly what an importing follower would.
func verify(t *testing.T, s *Service, ctx context.Context, b *block.Block) error {
	t.Helper()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	return s.stampStateRootShadow(ctx, tx, b, false)
}

func TestStateRootWitnessAdvisoryBelowHeight(t *testing.T) {
	t.Setenv("HACKME_STATE_ROOT_CONSENSUS_HEIGHT", "")
	ResetStateRootConsensusHeightForTest()
	defer ResetStateRootConsensusHeightForTest()
	svc, ctx, _ := newSUPTestChain(t, "2")
	// A wrong root below the consensus height is logged, never rejected.
	if err := verify(t, svc, ctx, &block.Block{Index: 5, StateRoot: "deadbeef"}); err != nil {
		t.Fatalf("advisory mismatch must not reject: %v", err)
	}
	// A missing root below the height is fine too.
	if err := verify(t, svc, ctx, &block.Block{Index: 5}); err != nil {
		t.Fatalf("advisory missing root must not reject: %v", err)
	}
}

func TestStateRootWitnessEnforcedAboveHeight(t *testing.T) {
	t.Setenv("HACKME_STATE_ROOT_CONSENSUS_HEIGHT", "3")
	ResetStateRootConsensusHeightForTest()
	defer ResetStateRootConsensusHeightForTest()
	svc, ctx, _ := newSUPTestChain(t, "2")
	root := liveStateRoot(t, svc, ctx)

	// Correct root at/above the height verifies.
	if err := verify(t, svc, ctx, &block.Block{Index: 5, StateRoot: root}); err != nil {
		t.Fatalf("matching root must verify: %v", err)
	}
	// Wrong root is rejected.
	err := verify(t, svc, ctx, &block.Block{Index: 5, StateRoot: "deadbeef"})
	if !errors.Is(err, ErrStateRootMismatch) {
		t.Fatalf("wrong root: want ErrStateRootMismatch, got %v", err)
	}
	// Missing root above the height is rejected.
	err = verify(t, svc, ctx, &block.Block{Index: 5})
	if !errors.Is(err, ErrStateRootMissing) {
		t.Fatalf("missing root: want ErrStateRootMissing, got %v", err)
	}
	// Below the active height (index < 3) stays advisory even with the env set.
	if err := verify(t, svc, ctx, &block.Block{Index: 2, StateRoot: "deadbeef"}); err != nil {
		t.Fatalf("index below height must stay advisory: %v", err)
	}
}

// TestStateRootProducerStampsVerifiableRoot proves the producer and a witness agree: a real
// mined block gets a non-empty root stamped, and recomputing it over the same state matches.
func TestStateRootProducerStampsVerifiableRoot(t *testing.T) {
	t.Setenv("HACKME_STATE_ROOT_CONSENSUS_HEIGHT", "")
	ResetStateRootConsensusHeightForTest()
	defer ResetStateRootConsensusHeightForTest()
	svc, ctx, addr := newSUPTestChain(t, "2")
	m, err := svc.PoHTargetMod(ctx)
	if err != nil {
		t.Fatal(err)
	}
	nonce, eval := firstPoHHit(m)
	b, err := svc.AppendPoHBlock(ctx, addr, nonce, eval, BaseRewardForBlockIndex(1), m, "")
	if err != nil {
		t.Fatal(err)
	}
	if b.StateRoot == "" || len(b.StateRoot) != 64 {
		t.Fatalf("producer did not stamp a root: %q", b.StateRoot)
	}
	if got := liveStateRoot(t, svc, ctx); got != b.StateRoot {
		t.Fatalf("witness recompute disagrees: stamped=%s computed=%s", b.StateRoot, got)
	}
}
