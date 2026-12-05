package fuzzupstream

import (
	"context"
	"strings"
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

	// The diagnostic is the point of the change, so assert it rather than the
	// side effect of it. Without this the test passes with the reporting
	// deleted, which is exactly how a 100x slowdown stayed invisible before.
	//
	// Asserted on offReason, not on captured stderr: hotlog writes
	// asynchronously and binds os.Stderr once per process, so capturing it from
	// a test is a race. The log line is printed from this same string, so they
	// cannot say different things.
	if s.offReason == "" {
		t.Fatal("a screen that gave up must record why")
	}
	for _, want := range []string{"zz-no-such-target", "persist wrapper", "slower"} {
		if !strings.Contains(s.offReason, want) {
			t.Fatalf("offReason %q must name %q: the target, the reason and the cost", s.offReason, want)
		}
	}

	// A screen that is simply not requested is not a failure and must stay quiet.
	quiet := newBatchScreen(context.Background(), t.TempDir(), Target{ID: "zz-quiet"}, 4096, HuntRunOptions{})
	if quiet.offReason != "" {
		t.Fatalf("an unrequested screen must not report a reason, got %q", quiet.offReason)
	}
}
