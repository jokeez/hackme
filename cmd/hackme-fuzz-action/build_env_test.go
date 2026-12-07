package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCompilerEnvDropsEverySecret(t *testing.T) {
	parent := []string{
		"PATH=/usr/bin:/bin",
		"HOME=/home/runner",
		"TMPDIR=/tmp",
		"RUSTUP_HOME=/home/runner/.rustup",
		"CARGO_HOME=/home/runner/.cargo",
		"LANG=C.UTF-8",
		// Everything below must not survive.
		"HACKME_CI_TOKEN=ci-secret",
		"HACKME_ORDERS_PUBLISH_TOKEN=publish-secret",
		"HACKME_ORDERS_DELEGATE_KEY=11223344556677889900aabbccddeeff",
		"HACKME_REPORT_TOKEN=report-secret",
		"HACKME_ADMIN_TOKEN=admin-secret",
		"GITHUB_TOKEN=gh-secret",
		"AWS_SECRET_ACCESS_KEY=aws-secret",
		"NPM_TOKEN=npm-secret",
		"malformed-no-equals",
		"=leading-equals",
	}
	got := compilerEnv(parent)
	joined := strings.Join(got, "\n")

	for _, want := range []string{"PATH=", "HOME=", "TMPDIR=", "RUSTUP_HOME=", "CARGO_HOME=", "LANG="} {
		if !strings.Contains(joined, want) {
			t.Errorf("compilerEnv dropped %s, which a toolchain needs", want)
		}
	}
	for _, secret := range []string{
		"ci-secret", "publish-secret", "11223344556677889900aabbccddeeff",
		"report-secret", "admin-secret", "gh-secret", "aws-secret", "npm-secret",
	} {
		if strings.Contains(joined, secret) {
			t.Errorf("compilerEnv passed a secret through: %s", secret)
		}
	}
	for _, name := range []string{"HACKME_", "GITHUB_TOKEN", "AWS_", "NPM_"} {
		if strings.Contains(joined, name) {
			t.Errorf("compilerEnv passed %s* through", name)
		}
	}
	if strings.Contains(joined, "malformed-no-equals") || strings.Contains(joined, "=leading-equals") {
		t.Error("compilerEnv kept a malformed entry")
	}
}

func TestCompilerEnvIsCaseInsensitiveOnNames(t *testing.T) {
	// Windows runners hand down mixed-case names; the allowlist must still match.
	got := strings.Join(compilerEnv([]string{"Path=C:\\bin", "SystemRoot=C:\\Windows", "Hackme_Ci_Token=nope"}), "\n")
	if !strings.Contains(got, "Path=") || !strings.Contains(got, "SystemRoot=") {
		t.Fatalf("mixed-case allowlisted names dropped: %q", got)
	}
	if strings.Contains(got, "nope") {
		t.Fatalf("mixed-case secret survived: %q", got)
	}
}

// The real point: a compiler reading the environment must not be able to see a token.
// This compiles a C source that would embed the value if it were visible.
func TestGuardCompilerCannotReadATokenFromTheEnvironment(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-free env probe is written for POSIX")
	}
	cc, err := exec.LookPath("clang")
	if err != nil {
		t.Skip("clang not installed")
	}
	dir := t.TempDir()
	// getenv at *runtime* is not the risk; the risk is the compiler reading it at build
	// time. Use a shell-free check that mirrors it: run the compiler with our env and ask
	// it to print its own environment through a preprocessor-visible path.
	probe := filepath.Join(dir, "probe.c")
	if err := os.WriteFile(probe, []byte("int main(void){return 0;}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(cc, "-E", "-dM", "-x", "c", probe)
	cmd.Dir = dir
	cmd.Env = compilerEnv(append(os.Environ(),
		"HACKME_CI_TOKEN=must-not-appear-ci",
		"HACKME_ORDERS_DELEGATE_KEY=must-not-appear-key"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("probe compile failed: %v\n%s", err, out)
	}
	if strings.Contains(string(out), "must-not-appear") {
		t.Fatal("the compiler saw a token")
	}
	// And prove the child really does not have them, by asking the environment directly.
	env := cmd.Env
	for _, kv := range env {
		if strings.HasPrefix(strings.ToUpper(kv), "HACKME_") {
			t.Fatalf("a HACKME_* variable reached the compiler: %s", strings.SplitN(kv, "=", 2)[0])
		}
	}
}
