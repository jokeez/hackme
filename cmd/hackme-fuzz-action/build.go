package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const buildTimeout = 5 * time.Minute

// buildGuard compiles a single-file guard (WASM ABI v1, see
// docs/TASK_LANGUAGES.md) into tmpDir. Flags mirror scripts/build_task_wasm.sh.
// The compiler is exec'd directly with fixed arguments — no shell — and the
// source must live inside the workspace.
func buildGuard(ctx context.Context, lang, workspace, source, tmpDir string) (string, error) {
	lang = strings.TrimSpace(strings.ToLower(lang))
	src, err := resolveUnder(workspace, source)
	if err != nil {
		return "", usageErr("source: %v", err)
	}
	st, err := os.Stat(src)
	if err != nil {
		return "", usageErr("source: %v", err)
	}
	if !st.Mode().IsRegular() {
		return "", usageErr("source %s is not a regular file", source)
	}
	out := filepath.Join(tmpDir, "guard.wasm")

	var name string
	var args []string
	clangArgs := []string{"--target=wasm32", "-O3", "-nostdlib",
		// export-if-defined for both: a check_bytes-only guard must link, and a
		// guard with neither export gets the sandbox's ABI error, not a linker one.
		"-Wl,--no-entry", "-Wl,--export-if-defined=check", "-Wl,--export-if-defined=check_bytes", "-Wl,--strip-all",
		"-o", out}
	switch lang {
	case "rust", "rs":
		// strip + panic=abort: a std guard is ~1.4 MiB otherwise, far over the pool cap.
		name, args = "rustc", []string{"--target", "wasm32-unknown-unknown", "-O",
			"-C", "strip=symbols", "-C", "panic=abort", "--crate-type=cdylib", "-o", out, "--", src}
	case "c", "gcc":
		name, args = "clang", append(clangArgs, "-x", "c", "--", src)
	case "cpp", "c++", "cxx":
		name, args = "clang", append(clangArgs, "-x", "c++", "--", src)
	default:
		return "", usageErr("language %q: use rust, c or cpp", lang)
	}

	bctx, cancel := context.WithTimeout(ctx, buildTimeout)
	defer cancel()
	cmd := exec.CommandContext(bctx, name, args...)
	cmd.Dir = tmpDir
	cmd.Env = compilerEnv(os.Environ())
	b, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(b))
		if len(msg) > 4000 {
			msg = msg[:4000] + "…"
		}
		return "", fmt.Errorf("build %s: %v\n%s", lang, err, msg)
	}
	return out, nil
}

// compilerAllowedEnv is everything rustc and clang need to find a toolchain and a
// temporary directory, and nothing else.
var compilerAllowedEnv = map[string]bool{
	"PATH": true, "HOME": true,
	"TMPDIR": true, "TMP": true, "TEMP": true,
	// rustup resolves the toolchain through these; without them `rustc` on a
	// rustup shim fails rather than falling back.
	"RUSTUP_HOME": true, "CARGO_HOME": true, "RUSTUP_TOOLCHAIN": true,
	// Stable, parseable diagnostics regardless of the runner's locale.
	"LANG": true, "LC_ALL": true,
	// Needed on Windows runners for a working process environment.
	"SYSTEMROOT": true, "WINDIR": true, "COMSPEC": true, "PATHEXT": true,
	"USERPROFILE": true, "LOCALAPPDATA": true, "APPDATA": true,
	"PROGRAMFILES": true, "PROGRAMFILES(X86)": true, "PROGRAMDATA": true,
}

// compilerEnv is the environment the guard compiler runs with.
//
// The source being compiled comes from the pull request, and a compiler reads the
// environment at compile time: Rust has env!(), C23 has #embed, and both can be made to
// put whatever they read into the object they emit. That object is the guard wasm, which
// this action then uploads. In publish mode the process holds the Orders CI token, the
// pool publish token and — since publish-target pool — a delegate signing key, so an
// inherited environment would let a labelled same-repo pull request compile its own
// credentials straight out of the runner.
//
// Masking in the log does not help: nothing needs to be printed for the value to leave
// inside the wasm. So the child gets an allowlist, not a filtered copy — a filter has to
// be right about every name that will ever exist, while an allowlist only has to be
// right about the handful a compiler actually needs.
func compilerEnv(parent []string) []string {
	out := make([]string, 0, len(compilerAllowedEnv))
	for _, kv := range parent {
		i := strings.IndexByte(kv, '=')
		if i <= 0 {
			continue
		}
		if compilerAllowedEnv[strings.ToUpper(kv[:i])] {
			out = append(out, kv)
		}
	}
	return out
}
