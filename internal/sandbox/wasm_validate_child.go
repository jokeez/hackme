package sandbox

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/tetratelabs/wazero"
)

const (
	// Parent hard ceiling for RLIMIT_AS (second line of defense after the
	// child's self-limit). Absolute caps below ~1 GiB abort Go before wazero.
	defaultWasmValidateASMB = 2048
	minWasmValidateASMB     = 1024
	maxWasmValidateASMB     = 2048
	// Extra RSS/VAS budget above the child's already-reserved VmSize for a
	// legitimate CompileModule. Multi-GiB LEB bombs still OOM the child.
	defaultWasmValidateChildBudgetMB = 384
	minWasmValidateChildBudgetMB     = 128
	maxWasmValidateChildBudgetMB     = 1024
	defaultWasmValidateWallMS        = 3000
	wasmValidateArg                  = "-hackme-wasm-validate"
	wasmValidateOK                   = "OK\n"
	// Printed to stderr before RLIMIT/wazero so the parent can tell a real
	// sandbox child from a GPU binary that died in cuInit under AS limit.
	wasmValidateChildMarker = "hackme-wasm-validate-child"

	// Child process exit codes (prefer over attacker-controlled stderr text).
	wasmValidateExitOK        = 0
	wasmValidateExitRejected  = 1 // hostile / invalid module — safe to quarantine
	wasmValidateExitBadInput  = 2 // size/read — treat as reject
	wasmValidateExitTransient = 3 // capacity / runtime — do not quarantine
)

// Cap concurrent RLIMIT children — unbounded parallel re-execs exhaust AS /
// pthread slots and false-quarantine good gates under pool load.
var wasmValidateChildSem = make(chan struct{}, 2)

// RunValidateChildMain is the validate-child entry (via package init, or an
// explicit call from main). Reads WASM from stdin, applies a self RLIMIT_AS
// of VmSize+budget, runs the same interpreter path as the hub (compile +
// instantiate + check-export probe), prints OK or error.
func RunValidateChildMain() {
	// Prove we entered sandbox code before any driver/RLIMIT work. Parents that
	// re-exec a CUDA-linked binary never reach here (cuInit dies first).
	_, _ = os.Stderr.WriteString(wasmValidateChildMarker + "\n")

	// Pin AS relative to this process's already-warm Go runtime.
	// Parent prlimit-after-Start races mallocinit; self-limit does not.
	//
	// This is the real memory cap on validating an untrusted module - the
	// parent's setrlimit after Start is only a best-effort high ceiling that may
	// lose the race. Discarding the error here meant that when the cap failed to
	// apply, validation went ahead with no limit at all and nothing said so.
	//
	// Not fatal on purpose: this path is on the consensus route, and refusing to
	// validate because a resource knob would not set is how a node stops
	// following the chain. The parent tolerates extra stderr (it looks for the
	// marker with strings.Contains and prefers exit codes over child text), so
	// the failure is reported and the run continues uncapped but visible.
	if err := applySelfWasmValidateASLimit(wasmValidateChildBudgetMB()); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "%s: WARNING: address-space cap not applied (%v) - validating uncapped\n",
			wasmValidateChildMarker, err)
	}

	maxBytes := MaxCheckWasmBytes()
	if maxBytes < 1024 {
		maxBytes = 1024
	}
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, int64(maxBytes)+1))
	if err != nil {
		fmt.Fprintf(os.Stderr, "sandbox: read wasm: %v\n", err)
		os.Exit(wasmValidateExitBadInput)
	}
	if len(raw) == 0 || len(raw) > maxBytes {
		fmt.Fprintf(os.Stderr, "sandbox: wasm size\n")
		os.Exit(wasmValidateExitBadInput)
	}
	if err := rejectWasmHostileSections(raw); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(wasmValidateExitRejected)
	}
	stripped, err := stripWasmCustomSections(raw)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(wasmValidateExitRejected)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := compileInstantiateValidateCheck(ctx, stripped); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(wasmValidateExitRejected)
	}
	_, _ = os.Stdout.WriteString(wasmValidateOK)
	os.Exit(wasmValidateExitOK)
}

// compileInstantiateValidateCheck runs the hub check-wasm path: interpreter
// CompileModule + InstantiateModule + validateCheckExports (probe call).
func compileInstantiateValidateCheck(ctx context.Context, stripped []byte) error {
	rt := wazero.NewRuntimeWithConfig(ctx, newCheckRuntimeConfig())
	defer rt.Close(ctx)
	compiled, err := rt.CompileModule(ctx, stripped)
	if err != nil {
		return fmt.Errorf("sandbox: compile wasm: %w", err)
	}
	defer compiled.Close(ctx)
	mod, err := rt.InstantiateModule(ctx, compiled, wazero.NewModuleConfig().WithName("chk-child"))
	if err != nil {
		return fmt.Errorf("sandbox: instantiate wasm: %w", err)
	}
	defer mod.Close(ctx)
	return validateCheckExports(ctx, mod, mod.ExportedFunctionDefinitions())
}

// IsValidateChildArg reports whether argv requests the wasm-validate child mode.
func IsValidateChildArg(args []string) bool {
	for _, a := range args {
		if a == wasmValidateArg {
			return true
		}
	}
	return false
}

func wasmValidateASMB() int {
	v := strings.TrimSpace(os.Getenv("HACKME_WASM_VALIDATE_AS_MB"))
	if v == "" {
		return defaultWasmValidateASMB
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return defaultWasmValidateASMB
	}
	if n < minWasmValidateASMB {
		return minWasmValidateASMB
	}
	if n > maxWasmValidateASMB {
		return maxWasmValidateASMB
	}
	return n
}

func wasmValidateChildBudgetMB() int {
	v := strings.TrimSpace(os.Getenv("HACKME_WASM_VALIDATE_CHILD_BUDGET_MB"))
	if v == "" {
		return defaultWasmValidateChildBudgetMB
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return defaultWasmValidateChildBudgetMB
	}
	if n < minWasmValidateChildBudgetMB {
		return minWasmValidateChildBudgetMB
	}
	if n > maxWasmValidateChildBudgetMB {
		return maxWasmValidateChildBudgetMB
	}
	return n
}

func wasmValidateWall() time.Duration {
	v := strings.TrimSpace(os.Getenv("HACKME_WASM_VALIDATE_WALL_MS"))
	if v == "" {
		return time.Duration(defaultWasmValidateWallMS) * time.Millisecond
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 200 {
		return time.Duration(defaultWasmValidateWallMS) * time.Millisecond
	}
	if n > 30000 {
		n = 30000
	}
	return time.Duration(n) * time.Millisecond
}

// wasmValidateChildDisabled skips the RLIMIT child (desk/tests that already
// exercise CompileModule in-process). Production keeps the child ON.
// Explicit HACKME_WASM_VALIDATE_CHILD=1 forces the child even under go test
// (positive soak / regression tests).
func wasmValidateChildDisabled() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_WASM_VALIDATE_CHILD")))
	if v == "0" || v == "false" || v == "off" || v == "no" {
		return true
	}
	if v == "1" || v == "true" || v == "on" || v == "yes" {
		return false
	}
	for _, a := range os.Args {
		if strings.HasPrefix(a, "-test.") {
			return true
		}
	}
	exe, _ := os.Executable()
	if strings.HasSuffix(exe, ".test") || strings.Contains(exe, "__debug_bin") {
		return true
	}
	return false
}

// wasmValidateTransientFailure is a Go-runtime / capacity / infra failure under
// RLIMIT_AS, not proof the module is hostile. Callers must not quarantine.
func wasmValidateTransientFailure(msg string) bool {
	low := strings.ToLower(msg)
	for _, needle := range []string{
		"pthread_create failed",
		"resource temporarily unavailable",
		"failed to reserve page summary memory",
		"start wasm-validate child",
		"wasm-validate child infra",
		"no sandbox marker",
		"error in initialization",
		"cuinit",
	} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	// OOM before the child marker is host capacity (CUDA init, missing helper).
	// OOM after the child started validating is the module, and must quarantine.
	if strings.Contains(low, "out of memory") || strings.Contains(low, "outofmemory") {
		return !strings.Contains(low, "child failed")
	}
	return false
}

// resolveWasmValidateBin picks a no-GPU validate helper when present.
// Prefer HACKME_WASM_VALIDATE_BIN, then sibling hackme-wasm-check / workerfuzz,
// else self-reexec (safe for CPU-only binaries; CUDA self-reexec is infra-fail).
func resolveWasmValidateBin() (string, error) {
	if v := strings.TrimSpace(os.Getenv("HACKME_WASM_VALIDATE_BIN")); v != "" {
		if st, err := os.Stat(v); err == nil && !st.IsDir() {
			return v, nil
		}
		return "", fmt.Errorf("sandbox: HACKME_WASM_VALIDATE_BIN not found: %s", v)
	}
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("sandbox: resolve executable: %w", err)
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		exe, _ = os.Executable()
	}
	dir := filepath.Dir(exe)
	candidates := []string{
		filepath.Join(dir, "hackme-wasm-check"),
		filepath.Join(dir, "hackme-wasm-check.exe"),
		filepath.Join(dir, "workerfuzz"),
		filepath.Join(dir, "workerfuzz.exe"),
		filepath.Join(dir, "bin", "hackme-wasm-check"),
		filepath.Join(dir, "bin", "workerfuzz"),
	}
	for _, c := range candidates {
		if sameFilePath(c, exe) {
			continue
		}
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c, nil
		}
	}
	return exe, nil
}

func sameFilePath(a, b string) bool {
	a = filepath.Clean(a)
	b = filepath.Clean(b)
	if strings.EqualFold(a, b) {
		return true
	}
	aa, err1 := filepath.EvalSymlinks(a)
	bb, err2 := filepath.EvalSymlinks(b)
	if err1 == nil && err2 == nil {
		return strings.EqualFold(aa, bb)
	}
	return false
}

func wasmValidateChildHasMarker(stdout, stderr string) bool {
	return strings.Contains(stderr, wasmValidateChildMarker) ||
		strings.Contains(stdout, wasmValidateChildMarker)
}

// validateWasmInChild runs CompileModule in a RLIMIT_AS child.
// Prefers sibling hackme-wasm-check (no cgo/CUDA) over self-reexec.
func validateWasmInChild(ctx context.Context, wasm []byte) error {
	if wasmValidateChildDisabled() {
		return validateWasmInProcess(ctx, wasm)
	}
	bin, err := resolveWasmValidateBin()
	if err != nil {
		return fmt.Errorf("sandbox: start wasm-validate child: %w", err)
	}
	select {
	case wasmValidateChildSem <- struct{}{}:
		defer func() { <-wasmValidateChildSem }()
	case <-ctx.Done():
		return fmt.Errorf("sandbox: wasm-validate child: %w", ctx.Err())
	}
	wall := wasmValidateWall()
	runCtx, cancel := context.WithTimeout(ctx, wall)
	defer cancel()
	cmd := exec.CommandContext(runCtx, bin, wasmValidateArg)
	cmd.Stdin = bytes.NewReader(wasm)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.Env = wasmValidateChildEnv()
	setWasmValidateChildAttr(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("sandbox: start wasm-validate child: %w", err)
	}
	// Second line: absolute ceiling (generous). Child has already lowered to
	// VmSize+budget when it enters RunValidateChildMain; if we win the race
	// first, we only set the high ceiling so mallocinit can finish.
	_ = setWasmValidateASLimit(cmd.Process.Pid, wasmValidateASMB())
	waitErr := cmd.Wait()
	outStr := stdout.String()
	errStr := stderr.String()
	hasMarker := wasmValidateChildHasMarker(outStr, errStr)
	if runCtx.Err() == context.DeadlineExceeded {
		if !hasMarker {
			return fmt.Errorf("sandbox: wasm-validate child infra: no sandbox marker (wall exceeded)")
		}
		return fmt.Errorf("sandbox: wasm-validate child wall exceeded")
	}
	if !hasMarker {
		// CUDA/OpenCL-linked self-reexec often dies in driver init under AS
		// cap (exit 1, "OutOfMemory") before sandbox.init runs — not a bad module.
		detail := strings.TrimSpace(errStr)
		if detail == "" {
			detail = "empty stderr"
		}
		return fmt.Errorf("sandbox: wasm-validate child infra: no sandbox marker (%s)", detail)
	}
	if waitErr != nil {
		exitCode := -1
		if ee, ok := waitErr.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		}
		// Prefer exit code over attacker-influenced stderr for quarantine policy.
		if exitCode == wasmValidateExitTransient {
			return fmt.Errorf("sandbox: wasm-validate child: resource temporarily unavailable")
		}
		msg := strings.TrimSpace(errStr)
		if msg == "" {
			msg = waitErr.Error()
		}
		return fmt.Errorf("sandbox: wasm-validate child failed: %s", msg)
	}
	if !strings.HasPrefix(outStr, "OK") {
		return fmt.Errorf("sandbox: wasm-validate child missing OK")
	}
	return nil
}

// wasmValidateChildEnv is a minimal environment for the RLIMIT child — no hub
// secrets. Pass-through only PATH / Windows roots and HACKME_WASM_* /
// HACKME_SANDBOX_* knobs that affect MaxCheckWasmBytes / budgets.
func wasmValidateChildEnv() []string {
	env := []string{
		"GOMAXPROCS=1",
		// Child applies VmSize+budget itself; do not inherit a desk CHILD=0.
		"HACKME_WASM_VALIDATE_CHILD=1",
	}
	if p := strings.TrimSpace(os.Getenv("PATH")); p != "" {
		env = append(env, "PATH="+p)
	}
	for _, e := range os.Environ() {
		switch {
		case strings.HasPrefix(e, "HACKME_WASM_"),
			strings.HasPrefix(e, "HACKME_SANDBOX_"),
			strings.HasPrefix(e, "SystemRoot="),
			strings.HasPrefix(e, "SYSTEMROOT="),
			strings.HasPrefix(e, "WINDIR="),
			strings.HasPrefix(e, "windir="):
			// Skip inherited CHILD=0/false so production path stays forced on.
			if strings.HasPrefix(e, "HACKME_WASM_VALIDATE_CHILD=") {
				continue
			}
			env = append(env, e)
		}
	}
	return env
}

// validateWasmInProcess validates without a child (lab / child-disabled path)
// using the same interpreter + instantiate + export probe as the hub/child.
func validateWasmInProcess(ctx context.Context, wasm []byte) error {
	// Child-disabled path (tests / lab). Same pre-parser as the child so a
	// table or vector bomb is not compiled in this process.
	if err := rejectWasmHostileSections(wasm); err != nil {
		return err
	}
	stripped, err := stripWasmCustomSections(wasm)
	if err != nil {
		return err
	}
	return compileInstantiateValidateCheck(ctx, stripped)
}
