package fuzzupstream

import (
	"context"
)

// batchScreen clears inputs in bulk through a persistent-batch binary so the hunt
// loop pays one process spawn per batch instead of one per input.
//
// It hands the loop one input at a time to keep the loop's shape — seed choice,
// novelty bookkeeping and crash handling all stay as they were. next returns
// (input, true) when the batch already cleared that input, and (input, false) when
// the caller must run it itself, which happens for the suspect a batch stopped at
// and for every input once screening gives up.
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
	// suspect is the input the last batch stopped at, handed back unscreened.
	suspect []byte
}

func newBatchScreen(ctx context.Context, repoRoot string, t Target, maxInput int, opts HuntRunOptions) *batchScreen {
	s := &batchScreen{}
	if !opts.PersistentBatch {
		s.off = true
		return s
	}
	bin, err := BuildTargetPersistent(ctx, repoRoot, t)
	if err != nil || bin == "" {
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
	if s.off {
		return nil, false, nil
	}
	// The suspect from the last batch goes out first, unscreened, so the loop
	// runs and classifies it through the one-shot path.
	if s.suspect != nil {
		in := s.suspect
		s.suspect = nil
		return in, false, nil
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
		return nil, false, nil
	}
	s.queue = batch
	s.cleared = res.Clean
	s.pos = 0
	if s.cleared > len(batch) {
		s.cleared = len(batch)
	}
	if res.Suspect >= 0 && res.Suspect < len(batch) {
		s.suspect = batch[res.Suspect]
	}
	if in, ok := s.takeCleared(); ok {
		return in, true, nil
	}
	if s.suspect != nil {
		in := s.suspect
		s.suspect = nil
		return in, false, nil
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
