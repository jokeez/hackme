package hunt

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBuildSandboxEnabledDefaultOn(t *testing.T) {
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "")
	t.Setenv("HACKME_HUNT_BUILD_SANDBOX", "")
	if !BuildSandboxEnabled() {
		t.Fatal("empty env: build sandbox should default ON")
	}
	t.Setenv("HACKME_HUNT_BUILD_SANDBOX", "0")
	if BuildSandboxEnabled() {
		t.Fatal("HACKME_HUNT_BUILD_SANDBOX=0 should disable cage")
	}
}

func TestMintingHubIgnoresBuildSandboxOptOut(t *testing.T) {
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "1")
	t.Setenv("HACKME_HUNT_BUILD_SANDBOX", "0")
	if !BuildSandboxEnabled() {
		t.Fatal("minting hub must keep harness build sandbox on")
	}
}

func TestDeskBuildSandboxOptOutStillAllowed(t *testing.T) {
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "")
	t.Setenv("HACKME_HUNT_BUILD_SANDBOX", "0")
	if BuildSandboxEnabled() {
		t.Fatal("unpaid desk BUILD_SANDBOX=0 should disable cage")
	}
}

func TestUniqueBindPathsDedupes(t *testing.T) {
	got := uniqueBindPaths("/tmp/a", "/tmp/a", "", "/tmp/b")
	if len(got) != 2 {
		t.Fatalf("got %#v", got)
	}
}

func TestBuildToolchainRoBindsNeverMountsPrefixRoot(t *testing.T) {
	tmp := t.TempDir()
	prefix := filepath.Join(tmp, "hackme-prefix")
	for _, sub := range []string{filepath.Join(".cargo", "bin"), "bin", "toolchains", filepath.Join(".rustup", "toolchains")} {
		if err := os.MkdirAll(filepath.Join(prefix, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Operator secret next to toolchains — must stay outside the cage.
	if err := os.WriteFile(filepath.Join(prefix, ".env.vps"), []byte("HACKME_ADMIN_TOKEN=secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prefix, ".cargo", "credentials.toml"), []byte("token = \"secret\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prefix, ".cargo", "config.toml"), []byte("[registry]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(filepath.Join(home, ".rustup", "toolchains"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".cargo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".cargo", "credentials.toml"), []byte("token = \"home\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HACKME_PREFIX", prefix)
	t.Setenv("HOME", home)

	got := buildToolchainRoBinds()
	for _, p := range got {
		clean := filepath.Clean(p)
		if clean == filepath.Clean(prefix) || clean == "/opt/hackme" {
			t.Fatalf("prefix root must not be RO-bound: %#v", got)
		}
		if strings.HasSuffix(clean, ".env.vps") || strings.HasSuffix(clean, "credentials.toml") || strings.HasSuffix(clean, "config.toml") {
			t.Fatalf("secret file must not be RO-bound: %#v", got)
		}
		base := filepath.Base(clean)
		if base == ".cargo" || base == ".rustup" {
			t.Fatalf("cargo/rustup home must not be RO-bound wholesale: %s in %#v", clean, got)
		}
	}
	wantSub := filepath.Join(prefix, ".cargo", "bin")
	found := false
	for _, p := range got {
		if filepath.Clean(p) == wantSub {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected toolchain subdir %s in %#v", wantSub, got)
	}
	if !bindListHas(got, filepath.Join(prefix, ".rustup", "toolchains")) {
		t.Fatalf("expected rustup toolchains in %#v", got)
	}
	if !bindListHas(got, filepath.Join(home, ".rustup", "toolchains")) {
		t.Fatalf("expected HOME rustup toolchains in %#v", got)
	}
}

func bindListHas(got []string, want string) bool {
	want = filepath.Clean(want)
	for _, p := range got {
		if filepath.Clean(p) == want {
			return true
		}
	}
	return false
}

func TestNarrowSecretToolchainBindsDropsCargoHome(t *testing.T) {
	dir := t.TempDir()
	cargo := filepath.Join(dir, ".cargo")
	if err := os.MkdirAll(filepath.Join(cargo, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cargo, "credentials.toml"), []byte("token=\"x\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rustup := filepath.Join(dir, ".rustup")
	if err := os.MkdirAll(filepath.Join(rustup, "toolchains"), 0o755); err != nil {
		t.Fatal(err)
	}
	got := narrowSecretToolchainBinds([]string{cargo, rustup, filepath.Join(cargo, "credentials.toml"), filepath.Join(dir, "work")})
	if bindListHas(got, cargo) || bindListHas(got, rustup) || bindListHas(got, filepath.Join(cargo, "credentials.toml")) {
		t.Fatalf("secret homes leaked: %#v", got)
	}
	if !bindListHas(got, filepath.Join(cargo, "bin")) || !bindListHas(got, filepath.Join(rustup, "toolchains")) {
		t.Fatalf("narrow toolchain dirs missing: %#v", got)
	}
	if !bindListHas(got, filepath.Join(dir, "work")) {
		t.Fatalf("unrelated dir dropped: %#v", got)
	}
}

func TestFilterSecretPrefixRootsDropsWholePrefix(t *testing.T) {
	t.Setenv("HACKME_PREFIX", "/opt/hackme")
	got := filterSecretPrefixRoots([]string{
		"/opt/hackme",
		"/opt/hackme/.cargo",
		"/usr",
		"/etc",
		"/home",
	})
	for _, p := range got {
		switch filepath.Clean(p) {
		case "/opt/hackme", "/etc", "/home":
			t.Fatalf("unexpected bind kept: %s in %#v", p, got)
		}
	}
	ok := map[string]bool{}
	for _, p := range got {
		ok[filepath.Clean(p)] = true
	}
	if !ok["/opt/hackme/.cargo"] || !ok["/usr"] {
		t.Fatalf("expected subdir + /usr kept: %#v", got)
	}
}

func TestFilterSecretPrefixRootsAppliesToExtraBindAndDir(t *testing.T) {
	t.Setenv("HACKME_PREFIX", "/opt/hackme")
	// Simulate catalog/inventory callers that still pass repoRoot / pin = prefix.
	extraBind := filterSecretPrefixRoots(uniqueBindPaths(
		"/opt/hackme",
		"/tmp/hunt-build",
		"/opt/hackme/.cache/oss-cve-clones/cjson",
	))
	for _, p := range extraBind {
		if filepath.Clean(p) == "/opt/hackme" {
			t.Fatalf("prefix root must not appear in ExtraBind: %#v", extraBind)
		}
	}
	if sanitizeCageDir("/opt/hackme") != "" {
		t.Fatal("Dir=/opt/hackme must be stripped")
	}
	if sanitizeCageDir("/home") != "" || sanitizeCageDir("/root") != "" {
		t.Fatal("/home and /root must not be cage dirs")
	}
	if got := sanitizeCageDir("/tmp/hunt-work"); got == "" {
		t.Fatal("safe work dir must remain")
	}
}

func TestFilterSecretPrefixRootsRejectsAncestorOfPrefix(t *testing.T) {
	t.Setenv("HACKME_PREFIX", "/usr/local/hackme")
	got := filterSecretPrefixRoots([]string{"/usr", "/usr/bin", "/usr/local/hackme/.cargo", "/opt/hackme"})
	for _, p := range got {
		switch filepath.Clean(p) {
		case "/usr", "/opt/hackme", "/usr/local/hackme":
			t.Fatalf("ancestor/prefix root must be stripped: %s in %#v", p, got)
		}
	}
	ok := false
	for _, p := range got {
		if filepath.Clean(p) == "/usr/bin" || filepath.Clean(p) == "/usr/local/hackme/.cargo" {
			ok = true
		}
	}
	if !ok {
		t.Fatalf("leaf tool paths should remain: %#v", got)
	}
}

func TestFilterSecretPrefixRootsRejectsSymlinkToPrefix(t *testing.T) {
	prefix := t.TempDir()
	t.Setenv("HACKME_PREFIX", prefix)
	if err := os.MkdirAll(filepath.Join(prefix, "secrets"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "alias-prefix")
	if err := os.Symlink(prefix, link); err != nil {
		t.Fatal(err)
	}
	got := filterSecretPrefixRoots([]string{link, filepath.Join(prefix, "secrets")})
	for _, p := range got {
		if filepath.Clean(p) == filepath.Clean(prefix) {
			t.Fatalf("symlink to prefix root must be stripped: %#v", got)
		}
	}
	if len(got) != 1 || filepath.Clean(got[0]) != filepath.Clean(filepath.Join(prefix, "secrets")) {
		t.Fatalf("subdir under prefix must remain, got %#v", got)
	}
}

func TestEphemeralHomeEnvExclusiveAfterStrip(t *testing.T) {
	tmp := t.TempDir()
	env := []string{
		"PATH=/usr/bin",
		"HOME=/home/operator",
		"CARGO_HOME=/home/operator/.cargo",
		"XDG_CACHE_HOME=/home/operator/.cache",
		"HACKME_ADMIN_TOKEN=secret",
	}
	env = scrubIsolateEnv(env)
	env = stripEnvKeys(env, "CARGO_HOME", "HOME", "XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME")
	_, _, _, homeEnv := buildEphemeralHomeBinds(tmp)
	if len(homeEnv) == 0 {
		t.Fatal("expected ephemeral home env")
	}
	env = append(env, homeEnv...)
	vals := map[string]string{}
	for _, e := range env {
		k, v, ok := strings.Cut(e, "=")
		if !ok {
			continue
		}
		if _, exists := vals[k]; exists {
			t.Fatalf("duplicate env key %s (first-wins leak risk): %#v", k, env)
		}
		vals[k] = v
	}
	if vals["HOME"] == "/home/operator" || vals["CARGO_HOME"] == "/home/operator/.cargo" {
		t.Fatalf("operator HOME/CARGO_HOME survived: %#v", vals)
	}
	if !strings.Contains(vals["CARGO_HOME"], ".hackme-build-home") {
		t.Fatalf("expected ephemeral CARGO_HOME, got %q", vals["CARGO_HOME"])
	}
	if _, ok := vals["HACKME_ADMIN_TOKEN"]; ok {
		t.Fatal("admin token must stay scrubbed")
	}
}

func TestRunBareBuildSeesEphemeralWrapper(t *testing.T) {
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang not in PATH")
	}
	t.Setenv("HACKME_HUNT_BUILD_SANDBOX", "0")
	t.Setenv("HACKME_HUNT_ISOLATE_STRICT", "0")
	t.Setenv("HACKME_HUNT_ALLOW_ROOT", "1")
	if BuildSandboxEnabled() {
		t.Fatal("sandbox should be off")
	}
	tmp := t.TempDir()
	wrapper := filepath.Join(tmp, "hunt_wrapper.c")
	if err := os.WriteFile(wrapper, []byte("int main(void){return 0;}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(tmp, "t.o")
	stderr, err := runCompilerBuild(context.Background(), "clang", []string{"-c", "-o", out, wrapper}, []string{tmp}, 30*time.Second)
	if err != nil {
		t.Fatalf("bare clang failed: %v (%s)", err, stderr)
	}
	if _, err := os.Stat(out); err != nil {
		t.Fatal(err)
	}
}

// The Hunt build cage never binds the operator prefix itself — that tree holds
// .env.vps — so it enumerates the toolchain subdirectories under it instead. On
// 2026-12-06 that enumeration was missing the one AFL++ is installed into, and
// every afl-cc build inside the cage failed with
// "bwrap: execvp .../afl-clang-fast: No such file or directory". Nothing failed
// loudly: the coordinator discarded the build error and coverage-guided campaigns
// quietly proved zero edges for a month, paying every shard the floor rate.
//
// bwrap cannot run on a CI runner (no network namespace), so the cage itself is
// untestable here. The bind list is not, and it is where the bug lived.
func TestBuildToolchainRoBindsIncludesAFLPlusPlus(t *testing.T) {
	prefix := t.TempDir()
	t.Setenv("HACKME_PREFIX", prefix)
	aflBin := filepath.Join(prefix, "aflpp", "bin")
	if err := os.MkdirAll(aflBin, 0o755); err != nil {
		t.Fatal(err)
	}
	// Where the LLVM passes and afl-compiler-rt.o actually live. Binding only
	// aflpp/bin is not enough for afl-clang-fast to compile anything.
	if err := os.MkdirAll(filepath.Join(prefix, "aflpp", "lib", "afl"), 0o755); err != nil {
		t.Fatal(err)
	}

	binds := buildToolchainRoBinds()

	wantAFL := filepath.Join(prefix, "aflpp")
	var gotAFL bool
	for _, b := range binds {
		if b == wantAFL {
			gotAFL = true
		}
		// The security property this list exists for: never the prefix root.
		if b == filepath.Clean(prefix) {
			t.Fatalf("bind list contains the operator prefix root %q — .env.vps would be inside the cage", b)
		}
	}
	if !gotAFL {
		t.Fatalf("bind list is missing the AFL++ install %q; afl-cc cannot build in the cage without it\ngot: %v", wantAFL, binds)
	}
}

// resolveToolPath exists because PATH lookup finds /usr/local/bin/afl-clang-fast,
// which install_hunt_engines.sh leaves as a symlink into the prefix. Binding the
// link's own directory puts a dangling symlink in the cage, and AFL_PATH — derived
// from the same path — points at a directory holding no AFL++ runtime.
func TestResolveToolPathFollowsSymlinkToRealDirectory(t *testing.T) {
	real := filepath.Join(t.TempDir(), "aflpp", "bin")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	tool := filepath.Join(real, "afl-clang-fast")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	linkDir := t.TempDir()
	link := filepath.Join(linkDir, "afl-clang-fast")
	if err := os.Symlink(tool, link); err != nil {
		t.Fatal(err)
	}

	got := resolveToolPath(link)
	wantDir, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(got) != wantDir {
		t.Fatalf("resolveToolPath(%q) = %q, want something under %q so the cage binds the real toolchain", link, got, wantDir)
	}

	// A plain path must come back untouched, and a path that cannot be resolved
	// must not turn into an empty string (that would bind "" into the cage).
	if got := resolveToolPath(tool); got != tool {
		t.Fatalf("resolveToolPath on a real file changed it: %q", got)
	}
	missing := filepath.Join(linkDir, "does-not-exist")
	if got := resolveToolPath(missing); got != missing {
		t.Fatalf("resolveToolPath on a missing path = %q, want it returned unchanged", got)
	}
}
