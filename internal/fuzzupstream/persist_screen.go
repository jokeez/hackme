package fuzzupstream

import (
	"context"
	"errors"
	"fmt"

	"hackme/internal/hotlog"
)

// batchScreen clears inputs in bulk through a persistent-batch binary so the hunt
// loop pays one process spawn per batch instead of one per input.
//
// It hands the loop one input at a time to keep the loop's shape — seed choice,
// novelty bookkeeping and crash handling all stay as they were. next returns
// (input, true) when the batch already cleared that input, and (input, false) when
// the caller must run it itself, which happens for the suspect a batch stopped at,
// for a batch whose finding belongs to no single input, and for every input once
// screening gives up.
//
// Giving up is the normal path on any trouble: a missing afl-cc, a driver that will
// not build as a batch variant, a sandboxed runner, a batch that errors. The hunt
// then runs exactly as it did before, only slower.
type batchScreen struct {
	bin string
	off bool
	// queue holds the batch just screened; the driver acked queue[:cleared], in
	// order, so those are the ones that may be handed back as clean. pos is how
	// far through that cleared prefix the loop has got.
	queue   [][]byte
	cleared int
	pos     int
	// unscreened is a batch that must be classified one input at a time because
	// the batch exited with a sanitizer report belonging to no single input
	// (ErrPersistExitFinding). None of it may be treated as cleared, and
	// discarding it would lose a finding that only one of those inputs provokes.
	unscreened [][]byte
	upos       int

	// offReason is why screening gave up, empty when it is running. The log
	// line below is printed from this exact string, so a test can assert the
	// diagnostic without racing hotlog's asynchronous writer - and the two
	// cannot drift apart into a log that says one thing and a field another.
	offReason string
}

func newBatchScreen(ctx context.Context, repoRoot string, t Target, maxInput int, opts HuntRunOptions) *batchScreen {
	s := &batchScreen{}
	if !opts.PersistentBatch {
		s.off = true
		return s
	}
	bin, err := BuildTargetPersistent(ctx, repoRoot, t)
	if err != nil || bin == "" {
		// Say so. Falling back is correct - the hunt still runs, and nothing is
		// misclassified - but it costs roughly two orders of magnitude: the
		// nightly rotate measured 55-81 exec/s on the one-shot path against
		// ~16k for the same driver batched. A silent 100x is indistinguishable
		// from a slow target, and on this project it hid for weeks: every
		// driver except cjson had no cached persistent binary, so every run
		// rebuilt, failed, and fell back without a word.
		if err == nil {
			err = errors.New("no binary produced")
		}
		s.offReason = fmt.Sprintf("hunt persistent batch off for %s: %v (one-shot path is ~100x slower)", t.ID, err)
		hotlog.Stderrf("%s", s.offReason)
		s.off = true
		return s
	}
	s.bin = bin
	return s
}

func (s *batchScreen) enabled() bool { return s != nil && !s.off }

func (s *batchScreen) close() {}

// next returns the next input and whether it is already known clean. mutate is
// called to produce fresh inputs; it is a callback so a batch can be filled
// without the loop knowing how many inputs that took.
//
// mutate takes the position in the batch and must pick its own seed and its own
// randomness for it. huntMutateInput is deterministic in (seed, rnd), so a
// callback that closed over one iteration's seed and rnd would hand back 256
// copies of the same input: a batch that executes 256 times and fuzzes once.
func (s *batchScreen) next(ctx context.Context, mutate func(k int) []byte, opts RunInputOpts) ([]byte, bool, error) {
	// The unscreened queue is drained even once screening is off: it holds a
	// batch whose sanitizer report belongs to no single input, and every one of
	// them still has to reach the one-shot classifier.
	if s.upos < len(s.unscreened) {
		in := s.unscreened[s.upos]
		s.upos++
		return in, false, nil
	}
	if s.off {
		return nil, false, nil
	}
	if in, ok := s.takeCleared(); ok {
		return in, true, nil
	}

	// Fill and screen a fresh batch.
	batch := make([][]byte, 0, MaxPersistBatch)
	for k := 0; len(batch) < MaxPersistBatch; k++ {
		in := mutate(k)
		if len(in) == 0 {
			continue
		}
		batch = append(batch, in)
	}
	res, err := RunBatchPersistent(ctx, s.bin, batch, opts)
	if err != nil {
		// Stop screening rather than keep paying for a path that is not working.
		s.off = true
		if errors.Is(err, ErrPersistExitFinding) {
			// The report belongs to the batch, not to any one input, so none of
			// them may be cleared and none may be thrown away either: a leak
			// that only one of these 256 inputs provokes would be lost. They all
			// go to the one-shot classifier.
			s.unscreened = batch
			s.upos = 1
			return batch[0], false, nil
		}
		return nil, false, nil
	}

	// The suspect goes back on this call, ahead of the cleared inputs. Handing
	// out a cleared input and keeping the suspect for the next call loses the
	// crash outright when the budget or the deadline ends in between: the hunt
	// would finish and report CLEAN on a batch that had found something. The
	// cleared inputs are only novelty bookkeeping and can wait their turn.
	s.queue = batch
	s.cleared = res.Clean
	s.pos = 0
	if s.cleared > len(batch) {
		s.cleared = len(batch)
	}
	if res.Suspect >= 0 && res.Suspect < len(batch) {
		return batch[res.Suspect], false, nil
	}
	if in, ok := s.takeCleared(); ok {
		return in, true, nil
	}
	// A batch that cleared nothing and named no suspect would spin; fall back.
	s.off = true
	return nil, false, nil
}

// takeCleared hands back the next input from the acked prefix queue[:cleared].
// The acks arrive in the order the inputs were fed, so the prefix is exactly the
// set the driver returned from: walking it forwards is what makes "cleared" mean
// "this input did not crash". Counting back from the end of the batch instead
// would hand out inputs the batch never reached and call them clean.
func (s *batchScreen) takeCleared() ([]byte, bool) {
	if s.pos >= s.cleared || s.pos >= len(s.queue) {
		return nil, false
	}
	in := s.queue[s.pos]
	s.pos++
	return in, true
}
