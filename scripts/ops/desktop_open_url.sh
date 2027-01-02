# Build and open a dashboard URL that carries the one-time desktop bootstrap secret.
# The secret stays in a 0600 file. Helpers never print the secret or a URL that contains it.
# Usage:
#   url="$(hackme_desktop_open_url "$BASE_URL" "$DATA_DIR" "#ecosystem")"
#   hackme_desktop_open_browser "$BASE_URL" "$DATA_DIR" "#ecosystem"

hackme_desktop_secret_ok() {
  local f="$1" mode owner
  [[ -n "$f" && -f "$f" && -r "$f" ]] || return 1
  owner="$(stat -c '%u' "$f" 2>/dev/null || stat -f '%u' "$f" 2>/dev/null || true)"
  [[ -z "$owner" || "$owner" == "$(id -u)" ]] || return 1
  mode="$(stat -c '%a' "$f" 2>/dev/null || stat -f '%OLp' "$f" 2>/dev/null || true)"
  # Refuse group/other-readable secrets.
  if [[ -n "$mode" ]]; then
    [[ "$mode" == "600" || "$mode" == "400" || "$mode" == "0600" || "$mode" == "0400" ]] || return 1
  fi
  return 0
}

hackme_desktop_read_secret() {
  local f="$1" boot=""
  hackme_desktop_secret_ok "$f" || return 1
  boot="$(tr -d '\r\n' <"$f" 2>/dev/null || true)"
  [[ "$boot" =~ ^[0-9a-fA-F]{32,}$ ]] || return 1
  printf '%s' "$boot"
}

hackme_desktop_port_from_base() {
  local base="${1:-http://127.0.0.1:8080}"
  local hostport="${base#*://}"
  hostport="${hostport%%/*}"
  if [[ "$hostport" == *:* ]]; then
    printf '%s' "${hostport##*:}"
  else
    printf '8080'
  fi
}

hackme_desktop_listen_pid() {
  local port="$1" pid=""
  if command -v ss >/dev/null 2>&1; then
    pid="$(ss -ltnp 2>/dev/null | awk -v p=":$port" '$4 ~ p { if (match($0, /pid=[0-9]+/)) { print substr($0, RSTART+4, RLENGTH-4); exit } }')"
  fi
  if [[ -z "$pid" ]] && command -v lsof >/dev/null 2>&1; then
    pid="$(lsof -nP -iTCP:"$port" -sTCP:LISTEN -t 2>/dev/null | head -n1 || true)"
  fi
  printf '%s' "$pid"
}

hackme_desktop_data_dir_from_pid() {
  local pid="$1" data="" cwd=""
  [[ -n "$pid" && -r "/proc/$pid/environ" ]] || return 1
  data="$(tr '\0' '\n' <"/proc/$pid/environ" 2>/dev/null | awk -F= '/^HACKME_DATA_DIR=/{print substr($0, index($0, "=") + 1); exit}')"
  if [[ -n "$data" ]]; then
    printf '%s' "$data"
    return 0
  fi
  cwd="$(readlink "/proc/$pid/cwd" 2>/dev/null || true)"
  if [[ -n "$cwd" ]]; then
    printf '%s' "$cwd/data"
    return 0
  fi
  return 1
}

hackme_desktop_find_secret_file() {
  local base="${1:-http://127.0.0.1:8080}"
  local hint="${2:-}"
  local port pid data f
  local -a cands=()
  [[ -n "$hint" ]] && cands+=("${hint%/}/desktop_bootstrap.secret")
  [[ -n "${HACKME_DATA_DIR:-}" ]] && cands+=("${HACKME_DATA_DIR%/}/desktop_bootstrap.secret")
  port="$(hackme_desktop_port_from_base "$base")"
  pid="$(hackme_desktop_listen_pid "$port")"
  if data="$(hackme_desktop_data_dir_from_pid "$pid" 2>/dev/null)"; then
    cands+=("${data%/}/desktop_bootstrap.secret")
  fi
  cands+=(
    "${XDG_DATA_HOME:-$HOME/.local/share}/hackme/data/desktop_bootstrap.secret"
    "${XDG_DATA_HOME:-$HOME/.local/share}/hackme/data/orders/desktop_bootstrap.secret"
    "${HOME}/.local/share/hackme/data/desktop_bootstrap.secret"
    "/opt/hackme/data/desktop_bootstrap.secret"
    "/var/lib/hackme/node/desktop_bootstrap.secret"
    "$(pwd)/data/desktop_bootstrap.secret"
  )
  for f in "${cands[@]}"; do
    if hackme_desktop_secret_ok "$f"; then
      printf '%s' "$f"
      return 0
    fi
  done
  return 1
}

hackme_desktop_wait_secret_file() {
  local base="$1" hint="$2" i f=""
  for i in $(seq 1 20); do
    if f="$(hackme_desktop_find_secret_file "$base" "$hint")"; then
      printf '%s' "$f"
      return 0
    fi
    sleep 0.15
  done
  return 1
}

# Returns a dashboard URL. Prefer hash delivery so the secret is not sent as a query
# on the first HTTP request. Callers must not echo the result.
hackme_desktop_open_url() {
  local base="${1:-http://127.0.0.1:8080}"
  local data="${2:-}"
  local hash="${3:-}"
  local boot="" f=""
  if f="$(hackme_desktop_wait_secret_file "$base" "$data")"; then
    boot="$(hackme_desktop_read_secret "$f" || true)"
  fi
  hash="${hash:-}"
  if [[ -n "$hash" && "$hash" != \#* ]]; then
    hash="#$hash"
  fi
  if [[ -n "$boot" ]]; then
    if [[ -n "$hash" ]]; then
      printf '%s/%s&hm_boot=%s' "${base%/}" "$hash" "$boot"
    else
      printf '%s/#hm_boot=%s' "${base%/}" "$boot"
    fi
  else
    printf '%s/%s' "${base%/}" "$hash"
  fi
}

hackme_desktop_trampoline_dirs() {
  local dir
  for dir in "${TMPDIR:-}" /tmp "/tmp/user/$(id -u)" "${XDG_RUNTIME_DIR:-}"; do
    [[ -n "$dir" && -d "$dir" ]] || continue
    printf '%s\n' "$dir"
  done
}

hackme_desktop_remove_trampoline() {
  local f="$1"
  [[ -n "$f" && -f "$f" ]] || return 0
  rm -f "$f" 2>/dev/null || true
}

# Drop leftover 0600 trampolines from earlier launches. App-menu process groups
# often kill a plain `(sleep; rm)` child before it runs.
hackme_desktop_sweep_trampolines() {
  local dir f owner mode mtime now age
  now="$(date +%s)"
  while IFS= read -r dir; do
    [[ -n "$dir" && -d "$dir" && -r "$dir" ]] || continue
    for f in "$dir"/hackme-boot*.html "$dir"/hackme-boot-*.html; do
      [[ -f "$f" ]] || continue
      owner="$(stat -c '%u' "$f" 2>/dev/null || true)"
      [[ -z "$owner" || "$owner" == "$(id -u)" ]] || continue
      mode="$(stat -c '%a' "$f" 2>/dev/null || true)"
      [[ "$mode" == "600" || "$mode" == "400" || "$mode" == "0600" || "$mode" == "0400" ]] || continue
      mtime="$(stat -c '%Y' "$f" 2>/dev/null || echo 0)"
      age=$((now - mtime))
      [[ "$age" -ge 15 ]] || continue
      rm -f "$f" 2>/dev/null || true
    done
  done < <(hackme_desktop_trampoline_dirs | awk 'NF && !seen[$0]++')
}

hackme_desktop_schedule_trampoline_cleanup() {
  local tramp="$1" hold="${HACKME_TRAMPOLINE_HOLD_SEC:-8}"
  [[ -n "$tramp" ]] || return 0
  # Detach from the launcher process group so .desktop / app-menu teardown
  # cannot skip deletion. The helper also deletes after a short hold.
  if command -v setsid >/dev/null 2>&1; then
    setsid -f sh -c 'sleep "$1"; rm -f "$2"' _ "$hold" "$tramp" >/dev/null 2>&1 || true
  else
    nohup sh -c 'sleep "$1"; rm -f "$2"' _ "$hold" "$tramp" >/dev/null 2>&1 &
  fi
}

hackme_desktop_write_trampoline() {
  local dest_base="$1" boot="$2" hash="$3" tmp
  tmp="$(mktemp "${TMPDIR:-/tmp}/hackme-boot.XXXXXX.html")"
  chmod 600 "$tmp"
  if [[ -n "$hash" && "$hash" != \#* ]]; then
    hash="#$hash"
  fi
  DEST_BASE="${dest_base%/}/" DEST_HASH="$hash" DEST_BOOT="$boot" python3 - "$tmp" <<'PY'
import json, os, sys
path = sys.argv[1]
dest = os.environ.get("DEST_BASE", "http://127.0.0.1:8080/")
frag = os.environ.get("DEST_HASH", "") or "#"
boot = os.environ.get("DEST_BOOT", "")
html = """<!doctype html>
<meta charset="utf-8">
<title>HackMe</title>
<script>
(function () {
  var dest = %s;
  var frag = %s;
  var boot = %s;
  if (boot) {
    frag = (frag === "#" ? "#hm_boot=" + boot : frag + "&hm_boot=" + boot);
  }
  location.replace(dest + frag);
})();
</script>
""" % (json.dumps(dest), json.dumps(frag), json.dumps(boot))
with open(path, "w", encoding="utf-8") as f:
    f.write(html)
PY
  printf '%s' "$tmp"
}

hackme_desktop_open_browser() {
  local base="${1:-http://127.0.0.1:8080}"
  local data="${2:-}"
  local hash="${3:-}"
  local f="" boot="" tramp="" target="" hold=""
  hackme_desktop_sweep_trampolines
  if f="$(hackme_desktop_wait_secret_file "$base" "$data")"; then
    boot="$(hackme_desktop_read_secret "$f" || true)"
  fi
  if [[ -n "$boot" ]] && command -v python3 >/dev/null 2>&1; then
    tramp="$(hackme_desktop_write_trampoline "$base" "$boot" "$hash")"
    target="$tramp"
  else
    target="$(hackme_desktop_open_url "$base" "$data" "$hash")"
  fi
  if [[ -n "$tramp" ]]; then
    hackme_desktop_schedule_trampoline_cleanup "$tramp"
  fi
  if command -v xdg-open >/dev/null 2>&1; then
    xdg-open "$target" >/dev/null 2>&1 || /usr/bin/xdg-open "$target" >/dev/null 2>&1 || true
  elif command -v gio >/dev/null 2>&1; then
    gio open "$target" >/dev/null 2>&1 || true
  else
    echo "Open the dashboard from this launcher so it receives a local session." >&2
  fi
  if [[ -n "$tramp" ]]; then
    # Give the browser time to read the 0600 file, then delete it even if the
    # detached cleaner is skipped. Hold is short so app-menu launch still returns.
    hold="${HACKME_TRAMPOLINE_HOLD_SEC:-2}"
    sleep "$hold"
    hackme_desktop_remove_trampoline "$tramp"
  fi
}
