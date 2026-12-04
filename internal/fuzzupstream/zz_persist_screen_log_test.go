package fuzzupstream

import (
	"context"
	"testing"
)

// A failed persistent build costs ~100x and used to say nothing at all: every
// driver but one had no cached binary, rebuilt, failed and fell back silently.
// The screen must end up off (the hunt still runs) and must not panic on the way.
func TestBatchScreenFallsBackWhenBuildFails(t *testing.T) {
	// No driver source for this id, so BuildTargetPersistent cannot produce a binary.
	s := newBatchScreen(context.Background(), t.TempDir(), Target{ID: "zz-no-such-target"}, 4096,
		HuntRunOptions{PersistentBatch: true})
	if s == nil {
		t.Fatal("screen must never be nil")
	}
	if s.enabled() {
		t.Fatal("screen must be off when the persistent build fails")
	}
	// And it must still be safe to drive: the hunt loop calls these regardless.
	if _, ok := s.takeCleared(); ok {
		t.Fatal("a disabled screen must not hand out cleared inputs")
	}
}
