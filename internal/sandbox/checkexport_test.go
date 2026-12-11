package sandbox

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMinimalCheckWasm(t *testing.T) {
	raw, err := hex.DecodeString(MinimalGateWasmHex)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateCheckWasm(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ok, err := InvokeCheck(ctx, raw, 999)
	if err != nil || !ok {
		t.Fatalf("InvokeCheck(999)=%v,%v", ok, err)
	}
}

func TestValidateCheckWasmRejectsEvalModule(t *testing.T) {
	raw, err := hex.DecodeString(lockWasmHex) // exports eval, not check
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateCheckWasm(context.Background(), raw); err == nil {
		t.Fatal("expected missing check export error")
	}
}

func TestValidateCheckWasmRejectsTooLarge(t *testing.T) {
	tooBig := make([]byte, MaxCheckWasmBytes()+1)
	if err := ValidateCheckWasm(context.Background(), tooBig); err == nil {
		t.Fatal("expected wasm too large error")
	}
}

func TestValidateCheckWasmRejectsStartSection(t *testing.T) {
	// wat2wasm: (module (func $s (loop br 0)) (start $s) (func (export "check") (param i64) (result i32) i32.const 0))
	const withStart = "0061736d0100000001090260000060017e017f030302000107090105636865636b00010801000a0e02070003400c000b0b040041000b"
	raw, err := hex.DecodeString(withStart)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateCheckWasm(context.Background(), raw); err == nil {
		t.Fatal("expected start section rejection")
	} else if !strings.Contains(err.Error(), "start section") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestValidateCheckWasmRejectsHugeTable(t *testing.T) {
	// (module (table 1000000 funcref) (func (export "check") (param i64) (result i32) i32.const 1))
	// table section: count=1, funcref, flags=0, min=1000000 — must fail before CompileModule (H44).
	const withHugeTable = "0061736d0100000001060160017e017f030201000406017000c0843d07090105636865636b00000a0601040041010b"
	raw, err := hex.DecodeString(withHugeTable)
	if err != nil {
		t.Fatal(err)
	}
	if err := rejectWasmHostileSections(raw); err == nil {
		t.Fatal("expected huge table rejection")
	} else if !strings.Contains(err.Error(), "table") {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := ValidateCheckWasm(context.Background(), raw); err == nil {
		t.Fatal("expected ValidateCheckWasm to reject huge table")
	}
}

func TestRejectWasmHostileSectionsAllowsSmallRustTable(t *testing.T) {
	// table funcref min=1 max=1 (typical rustc wasm32 cdylib)
	const smallTable = "0061736d0100000001060160017e017f030201000405017001010107090105636865636b00000a0601040041010b"
	raw, err := hex.DecodeString(smallTable)
	if err != nil {
		t.Fatal(err)
	}
	if err := rejectWasmHostileSections(raw); err != nil {
		t.Fatal(err)
	}
}

func TestValidateCheckWasmRejectsHugeMemoryMinPages(t *testing.T) {
	// memory count=1, flags=0, min=0xFFFFFFF0 pages (~3 TiB) — must fail in the
	// pre-parser (HACKME-2026-WASM-MEM-01), not only in the RLIMIT child.
	const withHugeMemory = "0061736d0100000001060160017e017f0302010005070100f0ffffff0f07090105636865636b00000a0601040041010b"
	raw, err := hex.DecodeString(withHugeMemory)
	if err != nil {
		t.Fatal(err)
	}
	if err := rejectWasmHostileSections(raw); err == nil {
		t.Fatal("expected huge memory min-pages rejection")
	} else if !strings.Contains(err.Error(), "memory") {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := ValidateCheckWasm(context.Background(), raw); err == nil {
		t.Fatal("expected ValidateCheckWasm to reject huge memory min-pages")
	}
}

func TestRejectWasmHostileSectionsAllowsSmallMemory(t *testing.T) {
	// memory min=1 max=1 (common wasm32 linear memory)
	const smallMemory = "0061736d0100000001060160017e017f0302010005040101010107090105636865636b00000a0601040041010b"
	raw, err := hex.DecodeString(smallMemory)
	if err != nil {
		t.Fatal(err)
	}
	if err := rejectWasmHostileSections(raw); err != nil {
		t.Fatal(err)
	}
}

func TestValidateCheckWasmRejectsInvalidHeader(t *testing.T) {
	bad := []byte{0x00, 0x61, 0x73, 0x6d, 0x02, 0x00, 0x00, 0x00}
	if err := ValidateCheckWasm(context.Background(), bad); err == nil {
		t.Fatal("expected invalid wasm magic/version")
	}
}

func TestValidateCheckWasmQuarantine(t *testing.T) {
	raw, err := hex.DecodeString(lockWasmHex) // invalid for check gate
	if err != nil {
		t.Fatal(err)
	}
	_ = ValidateCheckWasm(context.Background(), raw) // first failure marks quarantine
	err = ValidateCheckWasm(context.Background(), raw)
	if err == nil || !strings.Contains(err.Error(), "quarantined") {
		t.Fatalf("expected quarantined error, got %v", err)
	}
}

func TestInvokeCheckRejectsEmptyWasm(t *testing.T) {
	ok, err := InvokeCheck(context.Background(), nil, 1)
	if err == nil || ok {
		t.Fatalf("empty wasm should fail closed, got ok=%v err=%v", ok, err)
	}
	ok, err = InvokeCheckInput(context.Background(), []byte{}, []byte{1})
	if err == nil || ok {
		t.Fatalf("empty wasm input path should fail closed, got ok=%v err=%v", ok, err)
	}
}

func TestValidateCheckWasmRejectsImportSection(t *testing.T) {
	// (module (import "env" "noop" (func)) (func (export "check") (param i64) (result i32) i32.const 1))
	const withImport = "0061736d0100000001060160017e017f020a0105656e76046e6f6f7000000302010007090105636865636b00000a0601040041010b"
	raw, err := hex.DecodeString(withImport)
	if err != nil {
		t.Fatal(err)
	}
	if err := rejectWasmHostileSections(raw); err == nil {
		t.Fatal("expected import section rejection")
	} else if !strings.Contains(err.Error(), "import") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestInvokeCheckConcurrentSameWasm(t *testing.T) {
	raw, err := hex.DecodeString(MinimalGateWasmHex)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := ValidateCheckWasm(ctx, raw); err != nil {
		t.Fatal(err)
	}
	const workers = 64
	const iters = 40
	errCh := make(chan error, workers)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(seed uint64) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				ok, err := InvokeCheck(ctx, raw, seed+uint64(i))
				if err != nil {
					errCh <- err
					return
				}
				if !ok {
					errCh <- fmt.Errorf("expected check pass")
					return
				}
			}
		}(uint64(w * iters))
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent InvokeCheck: %v", err)
	}
}

func TestWasmExportsCheckBytesDoesNotCompileHostile(t *testing.T) {
	ctx := context.Background()
	raw, err := os.ReadFile("testdata/check_bytes.wasm")
	if err != nil {
		t.Fatal(err)
	}
	if !WasmExportsCheckBytes(ctx, raw) {
		t.Fatal("bytes guard must report check_bytes")
	}
	// name section after the real module: ABI still visible, custom body not compiled.
	custom := []byte{0x00, 0x06, 0x04, 'n', 'a', 'm', 'e', 0x00}
	withCustom := append(append([]byte{}, raw...), custom...)
	if !WasmExportsCheckBytes(ctx, withCustom) {
		t.Fatal("custom section must be stripped before ABI detect")
	}
	gate, err := hex.DecodeString(MinimalGateWasmHex)
	if err != nil {
		t.Fatal(err)
	}
	if WasmExportsCheckBytes(ctx, gate) {
		t.Fatal("check(i64) must not report check_bytes")
	}
	const withHugeTable = "0061736d0100000001060160017e017f030201000406017000c0843d07090105636865636b00000a0601040041010b"
	huge, err := hex.DecodeString(withHugeTable)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if WasmExportsCheckBytes(ctx, huge) {
		t.Fatal("huge table must not be compiled for ABI detect")
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatalf("hostile ABI detect took %s — may have compiled", time.Since(start))
	}
	tooBig := make([]byte, MaxCheckWasmBytes()+8)
	copy(tooBig, raw[:8])
	if WasmExportsCheckBytes(ctx, tooBig) {
		t.Fatal("oversize wasm must not compile")
	}
}

func TestDeadlineDoesNotLookLikeDeadRuntime(t *testing.T) {
	if isClosedCompiledErr(errors.New("module closed with context deadline exceeded")) {
		t.Fatal("a call deadline must not reset the shared runtime")
	}
	if isClosedCompiledErr(errors.New("context canceled")) {
		t.Fatal("a canceled call must not reset the shared runtime")
	}
	if !isClosedCompiledErr(errors.New("runtime closed")) {
		t.Fatal("a closed runtime must still be rebuilt")
	}
	if !isClosedCompiledErr(errors.New("module has already been closed")) {
		t.Fatal("a closed module must still be rebuilt")
	}
}
