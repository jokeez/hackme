package sandbox

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

// CheckSession keeps one wasm instance for a whole Dig segment.
// Each call restores the linear memory taken just after instantiate, so a
// later exec cannot see the previous input. A fresh instantiate per exec was
// most of the time: the call itself is small.
type CheckSession struct {
	wasm    []byte
	mod     api.Module
	mem     api.Memory
	fnBytes api.Function
	fnI64   api.Function
	snap    []byte
	sem     chan struct{}
	held    bool
	perCall time.Duration
	// reopenEachCall is set when the module has a table or a mutable global.
	// Restoring linear memory alone would leak those slots into the next input.
	reopenEachCall bool
}

// SetPerCall is the budget for one exec. Zero keeps the sandbox default.
func (s *CheckSession) SetPerCall(d time.Duration) {
	if s == nil {
		return
	}
	s.perCall = d
}

// OpenCheckSession validates wasm once and instantiates it once.
// Close releases the instance and the concurrency slot.
func OpenCheckSession(ctx context.Context, wasm []byte) (*CheckSession, error) {
	if len(wasm) == 0 {
		return nil, errEmptyWasm
	}
	sem := ensureCheckInvokeSem()
	select {
	case sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	s := &CheckSession{wasm: wasm, sem: sem, held: true}
	if err := s.reopen(ctx); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *CheckSession) Close() {
	if s == nil {
		return
	}
	s.drop()
	if s.held {
		<-s.sem
		s.held = false
	}
}

// OutcomeInput runs check_bytes, or packs the input into check(i64) when that
// is the only export. The pass/fail matches InvokeCheckOutcomeInput.
func (s *CheckSession) OutcomeInput(ctx context.Context, input []byte) (CheckOutcome, error) {
	if s == nil {
		return CheckOutcome{}, errors.New("sandbox: nil check session")
	}
	if err := s.ensure(ctx); err != nil {
		return CheckOutcome{}, err
	}
	if s.fnBytes != nil {
		if len(input) == 0 {
			input = []byte{0}
		}
		input = clampCheckInput(input)
		if err := s.restore(ctx); err != nil {
			return CheckOutcome{}, err
		}
		if s.mem == nil || !s.mem.Write(8, input) {
			return CheckOutcome{}, errors.New("sandbox: check_bytes memory write failed")
		}
		res, err := s.call(ctx, s.fnBytes, uint64(8), uint64(len(input)))
		if err != nil {
			return CheckOutcome{}, err
		}
		if len(res) == 0 {
			return CheckOutcome{}, errors.New("sandbox: check_bytes returned no value")
		}
		return checkOutcomeFromRet(res[0], ReadCovBitmap(s.mem)), nil
	}
	var n uint64
	for i := 0; i < len(input) && i < 8; i++ {
		n |= uint64(input[i]) << (8 * i)
	}
	return s.Outcome(ctx, n)
}

// Outcome runs check(i64).
func (s *CheckSession) Outcome(ctx context.Context, n uint64) (CheckOutcome, error) {
	if s == nil {
		return CheckOutcome{}, errors.New("sandbox: nil check session")
	}
	if err := s.ensure(ctx); err != nil {
		return CheckOutcome{}, err
	}
	if s.fnI64 == nil {
		return CheckOutcome{}, errors.New("sandbox: missing check export")
	}
	if err := s.restore(ctx); err != nil {
		return CheckOutcome{}, err
	}
	res, err := s.call(ctx, s.fnI64, n)
	if err != nil {
		return CheckOutcome{}, err
	}
	if len(res) == 0 {
		return CheckOutcome{}, errors.New("sandbox: check returned no value")
	}
	return checkOutcomeFromRet(res[0], ReadCovBitmap(s.mem)), nil
}

func (s *CheckSession) restore(ctx context.Context) (err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.reopenEachCall {
		s.drop()
		return s.reopen(ctx)
	}
	if s.mem == nil || len(s.snap) == 0 {
		// No snapshot: a later exec must not see memory left by the previous input.
		if s.mod != nil {
			s.drop()
			return s.reopen(ctx)
		}
		return nil
	}
	defer func() {
		if recover() != nil {
			s.drop()
			err = errors.New("sandbox: memory restore failed")
		}
	}()
	if s.mem.Size() != uint32(len(s.snap)) {
		s.drop()
		return s.reopen(ctx)
	}
	if !s.mem.Write(0, s.snap) {
		return errors.New("sandbox: memory restore failed")
	}
	return nil
}

func (s *CheckSession) call(ctx context.Context, fn api.Function, args ...uint64) ([]uint64, error) {
	budget := s.perCall
	if budget <= 0 {
		budget = wasmCheckTimeout()
	}
	timer := time.AfterFunc(budget, func() {
		if s.mod != nil {
			_ = s.mod.Close(context.Background())
		}
	})
	res, err := fn.Call(ctx, args...)
	if !timer.Stop() {
		s.drop()
		if err == nil {
			err = fmt.Errorf("sandbox: check exceeded %s", budget)
		}
	}
	if err != nil && s.mod != nil && s.mod.IsClosed() {
		s.drop()
	}
	return res, err
}

func (s *CheckSession) ensure(ctx context.Context) error {
	if s.mod != nil && !s.mod.IsClosed() {
		return nil
	}
	return s.reopen(ctx)
}

func (s *CheckSession) drop() {
	if s.mod != nil {
		_ = s.mod.Close(context.Background())
		s.mod = nil
	}
	s.mem = nil
	s.fnBytes = nil
	s.fnI64 = nil
	s.snap = nil
	s.reopenEachCall = false
}

func (s *CheckSession) reopen(ctx context.Context) error {
	s.drop()
	rt := ensureCheckRuntime()
	key := compiledKey(s.wasm)
	compiled, ok := loadCompiledModule(key)
	if !ok {
		if err := ValidateCheckWasm(ctx, s.wasm); err != nil {
			return err
		}
		compiled, ok = loadCompiledModule(key)
		if !ok {
			return errors.New("sandbox: compiled module missing after validate")
		}
	}
	id := atomic.AddUint64(&checkInstSerial, 1)
	mod, err := rt.InstantiateModule(ctx, compiled, wazero.NewModuleConfig().WithName(fmt.Sprintf("chk-seg-%s-%d", key[:16], id)))
	if err != nil && isClosedCompiledErr(err) {
		resetCheckRuntime()
		dropCompiledModule(key)
		if vErr := ValidateCheckWasm(ctx, s.wasm); vErr != nil {
			return vErr
		}
		compiled, ok = loadCompiledModule(key)
		if !ok {
			return errors.New("sandbox: compiled module missing after revalidate")
		}
		rt = ensureCheckRuntime()
		id = atomic.AddUint64(&checkInstSerial, 1)
		mod, err = rt.InstantiateModule(ctx, compiled, wazero.NewModuleConfig().WithName(fmt.Sprintf("chk-seg-%s-%d", key[:16], id)))
	}
	if err != nil {
		return err
	}
	s.mod = mod
	s.reopenEachCall = wasmNeedsFreshInstance(s.wasm)
	s.fnBytes = mod.ExportedFunction("check_bytes")
	s.fnI64 = mod.ExportedFunction("check")
	if s.fnBytes == nil && s.fnI64 == nil {
		s.drop()
		return errors.New("sandbox: missing check export")
	}
	mem := mod.Memory()
	if mem != nil {
		// Keep the live memory even when a snapshot is unavailable. Dropping it
		// made every later check_bytes call fail as if the guard had crashed.
		s.mem = mem
	}
	if snapMem, snap, ok := snapshotModuleMemory(mem); ok {
		s.mem = snapMem
		s.snap = snap
	}
	return nil
}

// snapshotModuleMemory copies linear memory for later restore.
// A module that only exports check(i64) can hand back a typed-nil memory;
// Size on that panics, and a session must skip the snapshot instead.
func snapshotModuleMemory(mem api.Memory) (api.Memory, []byte, bool) {
	if mem == nil {
		return nil, nil, false
	}
	defer func() { _ = recover() }()
	n := mem.Size()
	// 128 pages is the default check-module memory limit (8 MiB). The old 4 MiB
	// snapshot cap dropped supported guards whose initial memory was above 64 pages.
	if n == 0 || n > 8<<20 {
		return nil, nil, false
	}
	raw, ok := mem.Read(0, n)
	if !ok || len(raw) == 0 {
		return nil, nil, false
	}
	return mem, append([]byte(nil), raw...), true
}
