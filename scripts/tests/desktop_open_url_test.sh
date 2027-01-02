#!/usr/bin/env bash
# Launcher bootstrap helper: find the 0600 secret, never print it, refuse loose modes.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# Isolate discovery from the live desktop node's data dir.
unset HACKME_DATA_DIR || true
# shellcheck source=../ops/desktop_open_url.sh
source "$ROOT/scripts/ops/desktop_open_url.sh"

fail() { echo "[desktop-open-url] FAIL: $*" >&2; exit 1; }

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
DATA="$TMP/data"
mkdir -p "$DATA"
SECRET_HEX="$(python3 -c 'import secrets; print(secrets.token_hex(32))')"
printf '%s\n' "$SECRET_HEX" >"$DATA/desktop_bootstrap.secret"
chmod 600 "$DATA/desktop_bootstrap.secret"

url="$(hackme_desktop_open_url "http://127.0.0.1:18099" "$DATA" "#ecosystem")"
[[ "$url" == *"#ecosystem&hm_boot=${SECRET_HEX}" ]] || fail "expected hash bootstrap URL"
[[ "$url" != *"hm_boot="* || "$url" == *"#"* ]] || fail "bootstrap must be in the fragment"

# Running-node discovery must not keep the '=' from HACKME_DATA_DIR=.
parsed="$(printf 'HACKME_DATA_DIR=%s\n' "$DATA" | awk -F= '/^HACKME_DATA_DIR=/{print substr($0, index($0, "=") + 1); exit}')"
[[ "$parsed" == "$DATA" ]] || fail "HACKME_DATA_DIR parse kept '='"

# Helper stdout of open_url contains the secret; callers must not echo it.
# Confirm find + read work and a world-readable file is ignored.
chmod 644 "$DATA/desktop_bootstrap.secret"
if hackme_desktop_find_secret_file "http://127.0.0.1:18099" "$DATA" >/dev/null; then
  fail "world-readable bootstrap file must be refused"
fi
chmod 600 "$DATA/desktop_bootstrap.secret"

tramp="$(hackme_desktop_write_trampoline "http://127.0.0.1:18099" "$SECRET_HEX" "#orders")"
[[ -f "$tramp" ]] || fail "trampoline missing"
mode="$(stat -c '%a' "$tramp")"
[[ "$mode" == "600" ]] || fail "trampoline mode $mode"
grep -q 'hm_boot' "$tramp" || fail "trampoline must carry bootstrap in JS"
rm -f "$tramp"

# Installed launchers must source the helper and must not hard-open a bare dashboard URL.
for f in \
  "$ROOT/scripts/release/linux/hackme_desktop_launch.sh" \
  "$ROOT/scripts/release/linux/start_hackme_orders.sh" \
  "$ROOT/scripts/release/linux/start_hackme_miner.sh" \
  "$ROOT/scripts/ops/desktop_mode_up.sh"; do
  grep -q 'desktop_open_url.sh' "$f" || fail "$f does not use desktop_open_url.sh"
  if grep -E 'xdg-open "\$\{?BASE_URL\}?/#(ecosystem|orders)"' "$f" >/dev/null; then
    fail "$f still opens a dashboard URL without bootstrap"
  fi
done
grep -q 'desktop_open_dashboard.bat' "$ROOT/scripts/release/windows/start_hackme_miner.bat" \
  || fail "Windows miner launcher missing bootstrap helper"
grep -q 'dashboard_url' "$ROOT/scripts/release/iso/hackme-os-kiosk-gate.py" \
  || fail "HackMe OS kiosk gate must open the dashboard with bootstrap"

# Windows Start-menu Dashboard shortcut must use the bootstrap launcher, not a bare URL.
iss="$ROOT/scripts/release/windows/hackme.iss"
grep -q 'start_hackme_dashboard.bat' "$iss" || fail "hackme.iss Dashboard shortcut must launch start_hackme_dashboard.bat"
if grep -E 'Name: "\{group\}\\\{#MyAppName\} Dashboard"; Filename: "http://127\.0\.0\.1:8080/"' "$iss" >/dev/null; then
  fail "hackme.iss Dashboard shortcut still opens a bare dashboard URL"
fi
grep -q 'desktop_open_dashboard.bat' "$iss" || fail "hackme.iss must install desktop_open_dashboard.bat"
grep -q 'desktop_open_dashboard.bat' "$ROOT/scripts/release/windows/start_hackme_dashboard.bat" \
  || fail "Windows dashboard launcher missing bootstrap helper"

# Any release/installer asset that opens the dashboard must not hard-code a bare URL.
while IFS= read -r f; do
  if grep -E 'Filename: "http://127\.0\.0\.1:8080/?("|/#)' "$f" >/dev/null; then
    fail "$f opens a bare dashboard URL"
  fi
  if grep -E 'Exec=.*(xdg-open|gio open).*:8080' "$f" >/dev/null; then
    fail "$f desktop Exec opens a bare dashboard URL"
  fi
done < <(find "$ROOT/scripts/release" -type f \( -name '*.iss' -o -name '*.desktop' -o -name '*.desktop.template' -o -name '*.bat' -o -name '*.command' \))

# Trampoline cleanup: detached + hold, then gone.
export HACKME_TRAMPOLINE_HOLD_SEC=1
tramp="$(hackme_desktop_write_trampoline "http://127.0.0.1:18099" "$SECRET_HEX" "#ecosystem")"
[[ -f "$tramp" ]] || fail "trampoline missing before cleanup"
hackme_desktop_schedule_trampoline_cleanup "$tramp"
sleep 1
hackme_desktop_remove_trampoline "$tramp"
[[ ! -f "$tramp" ]] || fail "trampoline still present after cleanup"

# Sweep removes stale leftovers and leaves a fresh file alone.
stale="${TMPDIR:-/tmp}/hackme-boot.stale-test.html"
fresh="${TMPDIR:-/tmp}/hackme-boot.fresh-test.html"
printf 'stale\n' >"$stale"
printf 'fresh\n' >"$fresh"
chmod 600 "$stale" "$fresh"
touch -d '2 minutes ago' "$stale" 2>/dev/null || touch -t 202001010000 "$stale"
hackme_desktop_sweep_trampolines
[[ ! -f "$stale" ]] || fail "sweep left a stale trampoline"
[[ -f "$fresh" ]] || fail "sweep removed a fresh trampoline"
rm -f "$fresh"

# --open must not rewrite an existing user env.
LAUNCH_TMP="$(mktemp -d)"
mkdir -p "$LAUNCH_TMP/bin" "$LAUNCH_TMP/config" "$LAUNCH_TMP/data" "$LAUNCH_TMP/state"
ENV_KEEP="$LAUNCH_TMP/config/env"
cat >"$ENV_KEEP" <<'EOF'
HACKME_ADMIN_TOKEN=keep-this-token-value-not-a-secret
HACKME_CUSTOM_KEEP=unrelated-setting
DESKTOP_PROFILE=custom
EOF
chmod 600 "$ENV_KEEP"
if ! grep -q 'Keep an existing user env' "$ROOT/scripts/release/linux/hackme_desktop_launch.sh"; then
  fail "desktop launcher still rewrites an existing env"
fi
python3 - "$ROOT/scripts/release/linux/hackme_desktop_launch.sh" "$LAUNCH_TMP" "$ENV_KEEP" <<'PY'
import pathlib, subprocess, sys
src = pathlib.Path(sys.argv[1]).read_text()
start = src.index("ensure_env() {")
# Brace-match the function body.
i = src.index("{", start)
depth = 0
for j, ch in enumerate(src[i:], i):
    if ch == "{":
        depth += 1
    elif ch == "}":
        depth -= 1
        if depth == 0:
            fn = src[start:j+1]
            break
else:
    raise SystemExit("ensure_env not found")
script = f"""
set -euo pipefail
INSTALL_DIR={sys.argv[2]!r}/bin
CONFIG_DIR={sys.argv[2]!r}/config
DATA_DIR={sys.argv[2]!r}/data
STATE_DIR={sys.argv[2]!r}/state
ENV_FILE={sys.argv[3]!r}
pick_pool_token() {{ echo ""; }}
{fn}
ensure_env
"""
subprocess.check_call(["bash", "-c", script])
PY
grep -q '^HACKME_CUSTOM_KEEP=unrelated-setting$' "$ENV_KEEP" || fail "--open/ensure_env dropped an unrelated env setting"
grep -q '^DESKTOP_PROFILE=custom$' "$ENV_KEEP" || fail "--open/ensure_env rewrote DESKTOP_PROFILE"
grep -q '^HACKME_ADMIN_TOKEN=keep-this-token-value-not-a-secret$' "$ENV_KEEP" || fail "--open/ensure_env replaced the existing admin token"
rm -rf "$LAUNCH_TMP"

echo "[desktop-open-url] PASS"
