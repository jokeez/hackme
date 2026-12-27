package sandbox

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

const (
	defaultMaxWasmCheckBytes  = 65536
	maxWasmCheckBytesFloor    = 1024
	maxWasmCheckBytesCeil     = 2 * 1024 * 1024
	defaultMaxCheckInputBytes = 4096
	minCheckInputBytes        = 1
	maxCheckInputBytesCeil    = 4096
	defaultWasmCheckTimeout   = 500 * time.Millisecond
	defaultCompiledCacheMax   = 256
	defaultMemoryLimitPages   = 128
)

// MinimalGateWasmHex is a tiny valid module exporting check(i64)->i32 that always returns 1.
// Use in ./tasks manifests as wasm_check_hex for demos (still requires native PoH hit first).
const MinimalGateWasmHex = "0061736d0100000001060160017e017f0302010007090105636865636b00000a0601040041010b"

var (
	checkCompileMu   sync.Mutex
	checkCompiled    sync.Map // sha256 hex -> wazero.CompiledModule (owned by checkRuntime)
	checkCompiledLRU []string
	// checkCompiledCost is an approximate retained-heap charge (input bytes × compile
	// amplification). The LRU is also entry-capped; without a byte budget a few
	// authenticated br_table modules can sit in the cache at ~38× their upload size.
	checkCompiledCost = map[string]int{}
	checkQuarantine   sync.Map // sha256 hex -> reason string (blocked signatures)
	checkRuntime      wazero.Runtime
	checkRuntimeMu    sync.Mutex
	checkInstSerial   uint64
	checkInvokeOnce   sync.Once
	checkInvokeSem    chan struct{}
)

type PolicySnapshot struct {
	Locked             bool   `json:"locked"`
	Profile            string `json:"profile"`
	MaxCheckWasmBytes  int    `json:"max_check_wasm_bytes"`
	MaxCheckInputBytes int    `json:"max_check_input_bytes"`
	CheckTimeoutMS     int64  `json:"check_timeout_ms"`
	CompiledCacheMax   int    `json:"compiled_cache_max"`
	MemoryLimitPages   uint32 `json:"memory_limit_pages"`
	BlockQuarantined   bool   `json:"block_quarantined"`
}

func sandboxProfile() string {
	if sandboxLocked() {
		return "secure"
	}
	v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_SANDBOX_PROFILE")))
	switch v {
	case "secure", "default", "permissive":
		return v
	default:
		return "default"
	}
}

func sandboxLocked() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_SANDBOX_LOCKED")))
	if v == "" {
		return true
	}
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

func maxMemoryLimitPages() uint32 {
	v := defaultMemoryLimitPages
	switch sandboxProfile() {
	case "secure":
		v = 96
	case "default":
		v = 128
	case "permissive":
		v = 256
	}
	pages := uint32(v)
	if pages < 32 {
		pages = 32
	}
	if pages > 1024 {
		pages = 1024
	}
	if !sandboxLocked() && sandboxProfile() == "permissive" {
		if s := strings.TrimSpace(os.Getenv("HACKME_SANDBOX_MEMORY_PAGES")); s != "" {
			if x, err := strconv.Atoi(s); err == nil && x >= 32 && x <= 1024 {
				pages = uint32(x)
			}
		}
	}
	return pages
}

// Policy returns active sandbox policy values.
func Policy() PolicySnapshot {
	return PolicySnapshot{
		Locked:             sandboxLocked(),
		Profile:            sandboxProfile(),
		MaxCheckWasmBytes:  MaxCheckWasmBytes(),
		MaxCheckInputBytes: MaxCheckInputBytes(),
		CheckTimeoutMS:     wasmCheckTimeout().Milliseconds(),
		CompiledCacheMax:   compiledCacheMax(),
		MemoryLimitPages:   maxMemoryLimitPages(),
		BlockQuarantined:   blockQuarantinedWasm(),
	}
}

// newCheckRuntimeConfig is the single wazero config for check-wasm validation
// and execution (hub parent + wasm-validate child). Interpreter avoids
// executable mmap and matches the IR path the hub uses after the child OK.
func newCheckRuntimeConfig() wazero.RuntimeConfig {
	return wazero.NewRuntimeConfigInterpreter().
		WithMemoryLimitPages(maxMemoryLimitPages()).
		WithCloseOnContextDone(true)
}

func ensureCheckRuntime() wazero.Runtime {
	checkRuntimeMu.Lock()
	defer checkRuntimeMu.Unlock()
	if checkRuntime != nil {
		return checkRuntime
	}
	checkRuntime = wazero.NewRuntimeWithConfig(context.Background(), newCheckRuntimeConfig())
	return checkRuntime
}

// resetCheckRuntime drops a runtime closed by WithCloseOnContextDone (timeout)
// and clears compiled modules owned by that runtime.
func resetCheckRuntime() {
	checkRuntimeMu.Lock()
	defer checkRuntimeMu.Unlock()
	if checkRuntime != nil {
		_ = checkRuntime.Close(context.Background())
		checkRuntime = nil
	}
	checkCompileMu.Lock()
	checkCompiled.Range(func(k, _ any) bool {
		checkCompiled.Delete(k)
		return true
	})
	checkCompiledLRU = nil
	checkCompiledCost = map[string]int{}
	checkCompileMu.Unlock()
}

// MaxCheckInputBytes is the platform ceiling for check_bytes / InvokeCheckInput payloads.
func MaxCheckInputBytes() int {
	v := defaultMaxCheckInputBytes
	if !sandboxLocked() && sandboxProfile() == "permissive" {
		if s := strings.TrimSpace(os.Getenv("HACKME_SANDBOX_MAX_CHECK_INPUT_BYTES")); s != "" {
			if x, err := strconv.Atoi(s); err == nil {
				v = x
			}
		}
	}
	if v < minCheckInputBytes {
		v = minCheckInputBytes
	}
	if v > maxCheckInputBytesCeil {
		v = maxCheckInputBytesCeil
	}
	return v
}

func clampCheckInput(input []byte) []byte {
	max := MaxCheckInputBytes()
	if len(input) <= max {
		return input
	}
	return input[:max]
}

func compiledKey(wasm []byte) string {
	sum := sha256.Sum256(wasm)
	return fmt.Sprintf("%x", sum[:])
}

// MaxCheckWasmBytes is the active size cap for wasm_check_hex / wasm_artifact_path payloads.
// Tune with HACKME_SANDBOX_MAX_CHECK_WASM_BYTES (floor=1024, ceil=2MiB).
func MaxCheckWasmBytes() int {
	v := defaultMaxWasmCheckBytes
	switch sandboxProfile() {
	case "secure":
		// Keep secure mode conservative, but large enough for practical
		// audited Rust payloads that otherwise exceed 64KiB after compile.
		v = 1536 * 1024
	case "default":
		v = 131072
	case "permissive":
		v = 262144
	}
	if !sandboxLocked() && sandboxProfile() == "permissive" {
		if s := strings.TrimSpace(os.Getenv("HACKME_SANDBOX_MAX_CHECK_WASM_BYTES")); s != "" {
			if x, err := strconv.Atoi(s); err == nil {
				v = x
			}
		}
	}
	if v < maxWasmCheckBytesFloor {
		v = maxWasmCheckBytesFloor
	}
	if v > maxWasmCheckBytesCeil {
		v = maxWasmCheckBytesCeil
	}
	return v
}

func wasmCheckTimeout() time.Duration {
	d := defaultWasmCheckTimeout
	switch sandboxProfile() {
	case "secure":
		d = 300 * time.Millisecond
	case "default":
		d = 500 * time.Millisecond
	case "permissive":
		d = 800 * time.Millisecond
	}
	if !sandboxLocked() && sandboxProfile() == "permissive" {
		if s := strings.TrimSpace(os.Getenv("HACKME_SANDBOX_CHECK_TIMEOUT_MS")); s != "" {
			if x, err := strconv.Atoi(s); err == nil && x >= 50 {
				d = time.Duration(x) * time.Millisecond
			}
		}
	}
	return d
}

func compiledCacheMax() int {
	v := defaultCompiledCacheMax
	switch sandboxProfile() {
	case "secure":
		v = 128
	case "default":
		v = 256
	case "permissive":
		v = 512
	}
	if !sandboxLocked() && sandboxProfile() == "permissive" {
		if s := strings.TrimSpace(os.Getenv("HACKME_SANDBOX_COMPILED_CACHE_MAX")); s != "" {
			if x, err := strconv.Atoi(s); err == nil {
				v = x
			}
		}
	}
	if v < 16 {
		return 16
	}
	if v > 4096 {
		return 4096
	}
	return v
}

func blockQuarantinedWasm() bool {
	if sandboxLocked() {
		return true
	}
	v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_SANDBOX_BLOCK_QUARANTINED")))
	if v == "" {
		return true
	}
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

func quarantineWasm(key, reason string) {
	if strings.TrimSpace(key) == "" || strings.TrimSpace(reason) == "" {
		return
	}
	checkQuarantine.Store(key, reason)
}

func wasmMagicAndVersionOK(wasm []byte) bool {
	// Wasm 1.0 magic+version header: 00 61 73 6d 01 00 00 00
	if len(wasm) < 8 {
		return false
	}
	return wasm[0] == 0x00 && wasm[1] == 0x61 && wasm[2] == 0x73 && wasm[3] == 0x6d &&
		wasm[4] == 0x01 && wasm[5] == 0x00 && wasm[6] == 0x00 && wasm[7] == 0x00
}

// ValidateCheckWasm ensures wasm exports check(i64)->i32 or check_bytes(i32,i32)->i32 + memory.
func ValidateCheckWasm(ctx context.Context, wasm []byte) error {
	if len(wasm) == 0 {
		return errors.New("sandbox: empty wasm")
	}
	if !wasmMagicAndVersionOK(wasm) {
		return errors.New("sandbox: invalid wasm magic/version")
	}
	maxBytes := MaxCheckWasmBytes()
	if len(wasm) > maxBytes {
		return fmt.Errorf("sandbox: wasm too large (%d > %d)", len(wasm), maxBytes)
	}
	if err := rejectWasmHostileSections(wasm); err != nil {
		return err
	}
	key := compiledKey(wasm)
	if _, ok := checkCompiled.Load(key); ok {
		return nil
	}
	if blockQuarantinedWasm() {
		if v, ok := checkQuarantine.Load(key); ok {
			return fmt.Errorf("sandbox: wasm is quarantined: %v", v)
		}
	}
	// Architectural OOM barrier: CompileModule in a RLIMIT_AS child first.
	// Nested LEB bombs that bypass the pre-parser kill only the child.
	// Skip once cached (above) so pool submit bursts do not fork-bomb.
	if err := validateWasmInChild(ctx, wasm); err != nil {
		if !wasmValidateTransientFailure(err.Error()) {
			quarantineWasm(key, "wasm-validate child rejected")
		}
		return err
	}
	stripped, err := stripWasmCustomSections(wasm)
	if err != nil {
		return err
	}
	validateCtx, cancel := context.WithTimeout(ctx, wasmCheckTimeout())
	defer cancel()
	rt := ensureCheckRuntime()
	checkCompileMu.Lock()
	if blockQuarantinedWasm() {
		if v, ok := checkQuarantine.Load(key); ok {
			checkCompileMu.Unlock()
			return fmt.Errorf("sandbox: wasm is quarantined: %v", v)
		}
	}
	if _, ok := checkCompiled.Load(key); ok {
		checkCompileMu.Unlock()
		return nil
	}
	checkCompileMu.Unlock()

	compiled, err := rt.CompileModule(validateCtx, stripped)
	if err != nil {
		quarantineWasm(key, "compile wasm failed")
		return fmt.Errorf("sandbox: compile wasm: %w", err)
	}
	// Unique names: the compile mutex is released before instantiate, so two
	// validates of the same bytes must not share "chk-"+key. A name collision
	// is not a hostile module and must not quarantine honest bytecode.
	instID := atomic.AddUint64(&checkInstSerial, 1)
	mod, err := rt.InstantiateModule(validateCtx, compiled, wazero.NewModuleConfig().WithName(fmt.Sprintf("chk-%s-%d", key[:12], instID)))
	if err != nil {
		_ = compiled.Close(validateCtx)
		if !wasmInstantiateNameCollision(err) {
			quarantineWasm(key, "instantiate wasm failed")
		}
		return fmt.Errorf("sandbox: instantiate wasm: %w", err)
	}
	exports := mod.ExportedFunctionDefinitions()
	if err := validateCheckExports(validateCtx, mod, exports); err != nil {
		_ = mod.Close(validateCtx)
		_ = compiled.Close(validateCtx)
		quarantineWasm(key, "invalid check export")
		return err
	}
	_ = mod.Close(validateCtx)

	checkCompileMu.Lock()
	defer checkCompileMu.Unlock()
	if blockQuarantinedWasm() {
		if v, ok := checkQuarantine.Load(key); ok {
			_ = compiled.Close(validateCtx)
			return fmt.Errorf("sandbox: wasm is quarantined: %v", v)
		}
	}
	if _, exists := checkCompiled.Load(key); exists {
		// Another goroutine won the race: keep the live cache entry.
		// Closing the cached module here caused
		// "source module must be compiled before instantiation" under pool load.
		_ = compiled.Close(validateCtx)
		return nil
	}
	checkQuarantine.Delete(key)
	cost := compiledRetentionCost(len(stripped))
	// A single module bigger than the budget is valid but must not stay resident.
	// The RLIMIT child already bounded this compile; the next call compiles again.
	if cost > compiledCacheByteBudget {
		_ = compiled.Close(validateCtx)
		return nil
	}
	checkCompiled.Store(key, compiled)
	checkCompiledCost[key] = cost
	checkCompiledLRU = append(checkCompiledLRU, key)
	maxEntries := compiledCacheMax()
	guard := len(checkCompiledLRU) + 2
	for guard > 0 && len(checkCompiledLRU) > 1 && (len(checkCompiledLRU) > maxEntries || compiledRetentionTotal() > compiledCacheByteBudget) {
		guard--
		evictKey := checkCompiledLRU[0]
		checkCompiledLRU = checkCompiledLRU[1:]
		if evictKey == key {
			checkCompiledLRU = append(checkCompiledLRU, evictKey)
			continue
		}
		if old, ok := checkCompiled.Load(evictKey); ok {
			checkCompiled.Delete(evictKey)
			delete(checkCompiledCost, evictKey)
			_ = old.(wazero.CompiledModule).Close(validateCtx)
		} else {
			delete(checkCompiledCost, evictKey)
		}
	}
	return nil
}

// compiledCacheByteBudget caps retained compiled modules. 38× is the measured
// br_table amplification; 256 MiB keeps a full cache of ordinary gates and
// evicts a pile of large authenticated modules.
const compiledCacheByteBudget = 256 << 20

func compiledRetentionCost(n int) int {
	if n < 0 {
		return 0
	}
	cost := n * 40
	if cost < n {
		return n
	}
	return cost
}

func compiledRetentionTotal() int {
	total := 0
	for _, n := range checkCompiledCost {
		total += n
	}
	return total
}

func loadCompiledModule(key string) (wazero.CompiledModule, bool) {
	v, ok := checkCompiled.Load(key)
	if !ok || v == nil {
		return nil, false
	}
	compiled, ok := v.(wazero.CompiledModule)
	return compiled, ok
}

func dropCompiledModule(key string) {
	if key == "" {
		return
	}
	checkCompileMu.Lock()
	defer checkCompileMu.Unlock()
	if old, ok := checkCompiled.Load(key); ok {
		checkCompiled.Delete(key)
		delete(checkCompiledCost, key)
		_ = old.(wazero.CompiledModule).Close(context.Background())
	} else {
		delete(checkCompiledCost, key)
	}
	// Drop stale LRU entries for this key (best-effort; duplicates are skipped on eviction).
	dst := checkCompiledLRU[:0]
	for _, k := range checkCompiledLRU {
		if k != key {
			dst = append(dst, k)
		}
	}
	checkCompiledLRU = dst
}

func isClosedCompiledErr(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	// A check call that hits its deadline closes that module instance
	// ("module closed with context deadline exceeded"). That is this call's
	// error. It must not drop the shared interpreter and the compiled cache
	// other orders are using.
	if strings.Contains(low, "context deadline") || strings.Contains(low, "deadline exceeded") ||
		strings.Contains(low, "context canceled") || strings.Contains(low, "context cancelled") {
		return false
	}
	return strings.Contains(low, "must be compiled before instantiation") ||
		strings.Contains(low, "module has already been closed") ||
		strings.Contains(low, "closed module") ||
		strings.Contains(low, "module closed") ||
		strings.Contains(low, "runtime closed")
}

var errEmptyWasm = errors.New("sandbox: empty wasm")

// InvokeCheckInput runs check_bytes when exported, else packs bytes into check(i64).
func InvokeCheckInput(ctx context.Context, wasm []byte, input []byte) (bool, error) {
	out, err := InvokeCheckOutcomeInput(ctx, wasm, input)
	if err != nil {
		return false, err
	}
	return out.OK, nil
}

// InvokeCheckOutcomeInput runs check_bytes/check and returns pass/fail plus optional cov bitmap.
func InvokeCheckOutcomeInput(ctx context.Context, wasm []byte, input []byte) (CheckOutcome, error) {
	if len(wasm) == 0 {
		return CheckOutcome{}, errEmptyWasm
	}
	sem := ensureCheckInvokeSem()
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		return CheckOutcome{}, ctx.Err()
	}
	return invokeCheckOutcomeInputHeld(ctx, wasm, input, 1)
}

func invokeCheckOutcomeInputHeld(ctx context.Context, wasm []byte, input []byte, retriesLeft int) (CheckOutcome, error) {
	rt := ensureCheckRuntime()
	key := compiledKey(wasm)
	compiled, ok := loadCompiledModule(key)
	if !ok {
		if err := ValidateCheckWasm(ctx, wasm); err != nil {
			return CheckOutcome{}, err
		}
		compiled, ok = loadCompiledModule(key)
		if !ok {
			return CheckOutcome{}, errors.New("sandbox: compiled module missing after validate")
		}
	}
	id := atomic.AddUint64(&checkInstSerial, 1)
	instCtx, instCancel := context.WithTimeout(ctx, wasmCheckTimeout())
	defer instCancel()
	mod, err := rt.InstantiateModule(instCtx, compiled, wazero.NewModuleConfig().WithName(fmt.Sprintf("chk-%s-%d", key[:16], id)))
	if err != nil && isClosedCompiledErr(err) {
		resetCheckRuntime()
		dropCompiledModule(key)
		rt = ensureCheckRuntime()
		if vErr := ValidateCheckWasm(ctx, wasm); vErr != nil {
			return CheckOutcome{}, vErr
		}
		compiled, ok = loadCompiledModule(key)
		if !ok {
			return CheckOutcome{}, errors.New("sandbox: compiled module missing after revalidate")
		}
		id = atomic.AddUint64(&checkInstSerial, 1)
		mod, err = rt.InstantiateModule(instCtx, compiled, wazero.NewModuleConfig().WithName(fmt.Sprintf("chk-%s-%d", key[:16], id)))
	}
	if err != nil {
		return CheckOutcome{}, err
	}
	defer mod.Close(ctx)
	if fn := mod.ExportedFunction("check_bytes"); fn != nil {
		mem := mod.Memory()
		if mem == nil {
			return CheckOutcome{}, errors.New("sandbox: check_bytes requires memory export")
		}
		if len(input) == 0 {
			input = []byte{0}
		}
		input = clampCheckInput(input)
		const inputMemOff = uint32(8) // avoid Rust null-pointer check on wasm address 0
		if !mem.Write(inputMemOff, input) {
			return CheckOutcome{}, errors.New("sandbox: check_bytes memory write failed")
		}
		callCtx, cancel := context.WithTimeout(ctx, wasmCheckTimeout())
		res, err := fn.Call(callCtx, uint64(inputMemOff), uint64(len(input)))
		cancel()
		if err != nil {
			if retriesLeft > 0 && isClosedCompiledErr(err) {
				resetCheckRuntime()
				// One retry after timeout closed the shared runtime (race/CI flakes).
				return invokeCheckOutcomeInputHeld(ctx, wasm, input, retriesLeft-1)
			}
			return CheckOutcome{}, err
		}
		if len(res) == 0 {
			return CheckOutcome{}, errors.New("sandbox: check_bytes returned no value")
		}
		return checkOutcomeFromRet(res[0], ReadCovBitmap(mem)), nil
	}
	var n uint64
	for i := 0; i < len(input) && i < 8; i++ {
		n |= uint64(input[i]) << (8 * i)
	}
	return invokeCheckOutcomeHeld(ctx, wasm, n)
}

// InvokeCheck runs export check(n) once; wasm must have passed ValidateCheckWasm.
func InvokeCheck(ctx context.Context, wasm []byte, n uint64) (bool, error) {
	out, err := InvokeCheckOutcome(ctx, wasm, n)
	if err != nil {
		return false, err
	}
	return out.OK, nil
}

// InvokeCheckOutcome runs check(i64) and returns optional cov bitmap from memory.
func InvokeCheckOutcome(ctx context.Context, wasm []byte, n uint64) (CheckOutcome, error) {
	if len(wasm) == 0 {
		return CheckOutcome{}, errEmptyWasm
	}
	sem := ensureCheckInvokeSem()
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		return CheckOutcome{}, ctx.Err()
	}
	return invokeCheckOutcomeHeld(ctx, wasm, n)
}

func invokeCheckOutcomeHeld(ctx context.Context, wasm []byte, n uint64) (CheckOutcome, error) {
	rt := ensureCheckRuntime()
	key := compiledKey(wasm)
	compiled, ok := loadCompiledModule(key)
	if !ok {
		if err := ValidateCheckWasm(ctx, wasm); err != nil {
			return CheckOutcome{}, err
		}
		compiled, ok = loadCompiledModule(key)
		if !ok {
			return CheckOutcome{}, errors.New("sandbox: compiled module missing after validate")
		}
	}

	id := atomic.AddUint64(&checkInstSerial, 1)
	instCtx, instCancel := context.WithTimeout(ctx, wasmCheckTimeout())
	defer instCancel()
	mod, err := rt.InstantiateModule(instCtx, compiled, wazero.NewModuleConfig().WithName(fmt.Sprintf("chk-%s-%d", key[:16], id)))
	if err != nil && isClosedCompiledErr(err) {
		dropCompiledModule(key)
		if vErr := ValidateCheckWasm(ctx, wasm); vErr != nil {
			return CheckOutcome{}, vErr
		}
		// Validate may have replaced the shared runtime (a peer saw it closed).
		// Instantiating the new compiled module on the runtime captured above
		// fails closed for this call and can quarantine a good gate.
		rt = ensureCheckRuntime()
		compiled, ok = loadCompiledModule(key)
		if !ok {
			return CheckOutcome{}, errors.New("sandbox: compiled module missing after revalidate")
		}
		id = atomic.AddUint64(&checkInstSerial, 1)
		mod, err = rt.InstantiateModule(instCtx, compiled, wazero.NewModuleConfig().WithName(fmt.Sprintf("chk-%s-%d", key[:16], id)))
	}
	if err != nil {
		return CheckOutcome{}, err
	}
	defer mod.Close(ctx)
	fn := mod.ExportedFunction("check")
	if fn == nil {
		return CheckOutcome{}, errors.New("sandbox: missing check export")
	}
	callCtx, cancel := context.WithTimeout(ctx, wasmCheckTimeout())
	defer cancel()
	res, err := fn.Call(callCtx, n)
	if err != nil {
		return CheckOutcome{}, err
	}
	if len(res) == 0 {
		return CheckOutcome{}, errors.New("sandbox: check returned no value")
	}
	var bitmap []byte
	if mem := mod.Memory(); mem != nil {
		bitmap = ReadCovBitmap(mem)
	}
	return checkOutcomeFromRet(res[0], bitmap), nil
}

func invokeCheckHeld(ctx context.Context, wasm []byte, n uint64) (bool, error) {
	out, err := invokeCheckOutcomeHeld(ctx, wasm, n)
	if err != nil {
		return false, err
	}
	return out.OK, nil
}

func ensureCheckInvokeSem() chan struct{} {
	checkInvokeOnce.Do(func() {
		n := 4
		// Locked profile is the prod default: do not honor permissive concurrency overrides.
		if !sandboxLocked() {
			if v := strings.TrimSpace(os.Getenv("HACKME_SANDBOX_MAX_CONCURRENT")); v != "" {
				if x, err := strconv.Atoi(v); err == nil && x >= 1 && x <= 64 {
					n = x
				}
			}
		}
		checkInvokeSem = make(chan struct{}, n)
	})
	return checkInvokeSem
}

func exactCheckSignature(params, results []api.ValueType) bool {
	return len(params) == 1 && len(results) == 1 && params[0] == api.ValueTypeI64 && results[0] == api.ValueTypeI32
}

func exactCheckBytesSignature(params, results []api.ValueType) bool {
	return len(params) == 2 && len(results) == 1 &&
		params[0] == api.ValueTypeI32 && params[1] == api.ValueTypeI32 && results[0] == api.ValueTypeI32
}

func validateCheckExports(ctx context.Context, mod api.Module, exports map[string]api.FunctionDefinition) error {
	_, hasBytes := exports["check_bytes"]
	_, hasCheck := exports["check"]
	if hasBytes && hasCheck {
		return errors.New("sandbox: wasm must not export both check and check_bytes")
	}
	if hasBytes {
		if len(exports) != 1 {
			return errors.New("sandbox: check_bytes module must export only check_bytes(i32,i32)->i32")
		}
		def := exports["check_bytes"]
		if !exactCheckBytesSignature(def.ParamTypes(), def.ResultTypes()) {
			return errors.New("sandbox: check_bytes export must be exactly check_bytes(i32,i32)->i32")
		}
		if mod.Memory() == nil {
			return errors.New("sandbox: check_bytes requires exported memory")
		}
		fn := mod.ExportedFunction("check_bytes")
		if fn == nil {
			return errors.New("sandbox: missing check_bytes export")
		}
		mem := mod.Memory()
		const probeOff = uint32(8)
		if !mem.Write(probeOff, []byte{0}) {
			return errors.New("sandbox: check_bytes memory probe write failed")
		}
		res, err := fn.Call(ctx, uint64(probeOff), uint64(1))
		if err != nil {
			return fmt.Errorf("sandbox: %s", probeTrapReason(err))
		}
		if len(res) != 1 {
			return errors.New("sandbox: check_bytes export must return i32")
		}
		return nil
	}
	if len(exports) != 1 || !hasCheck {
		return errors.New("sandbox: wasm must export only check(i64)->i32")
	}
	def := exports["check"]
	if !exactCheckSignature(def.ParamTypes(), def.ResultTypes()) {
		return errors.New("sandbox: check export must be exactly check(i64)->i32")
	}
	fn := mod.ExportedFunction("check")
	if fn == nil {
		return errors.New("sandbox: missing check export")
	}
	res, err := fn.Call(ctx, 0)
	if err != nil || len(res) != 1 {
		reason := "check export call signature mismatch"
		if err != nil {
			reason = probeTrapReason(err)
		}
		return fmt.Errorf("sandbox: %s", reason)
	}
	return nil
}

func probeTrapReason(err error) string {
	low := strings.ToLower(err.Error())
	switch {
	case strings.Contains(low, "out of bounds"), strings.Contains(low, "oob"):
		return "check trapped: out-of-bounds memory access"
	case strings.Contains(low, "divide by zero"):
		return "check trapped: integer divide by zero"
	case strings.Contains(low, "unreachable"), strings.Contains(low, "indirect call"):
		return "check trapped: " + strings.TrimSpace(err.Error())
	default:
		return "check trapped during validation probe: " + strings.TrimSpace(err.Error())
	}
}

// WasmExportsCheckBytes reports whether a guard module uses the bytes ABI
// (check_bytes(ptr,len)->i32) rather than check(i64)->i32. Callers use it to pick
// input_mode when the customer did not set one: calling a check_bytes guard in uint64
// mode feeds it garbage and every run "violates" (customer e2e 2026-11-13).
func WasmExportsCheckBytes(ctx context.Context, wasm []byte) bool {
	if !wasmMagicAndVersionOK(wasm) {
		return false
	}
	// This probe compiles in-process (no RLIMIT child). Reject the same
	// hostile sections ValidateCheckWasm does, and stay inside the size cap,
	// before any compile. Custom sections are skipped by that filter and
	// removed below; exports live outside them.
	if len(wasm) > MaxCheckWasmBytes() {
		return false
	}
	if err := rejectWasmHostileSections(wasm); err != nil {
		return false
	}
	_ = ctx
	return wasmModuleExportsName(wasm, "check_bytes")
}

func wasmInstantiateNameCollision(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "already instantiated") || strings.Contains(low, "module name") && strings.Contains(low, "already")
}
