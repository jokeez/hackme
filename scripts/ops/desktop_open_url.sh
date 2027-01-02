# Build a dashboard URL that carries the one-time desktop bootstrap secret.
# The secret stays in a 0600 file; this helper never prints it on its own.
# Usage: url="$(hackme_desktop_open_url "$BASE_URL" "$DATA_DIR" "#ecosystem")"
hackme_desktop_open_url() {
  local base="${1:-http://127.0.0.1:8080}"
  local data="${2:-}"
  local hash="${3:-}"
  local boot=""
  local f=""
  if [[ -n "$data" ]]; then
    f="${data%/}/desktop_bootstrap.secret"
  fi
  if [[ -n "$f" && -f "$f" ]]; then
    boot="$(tr -d '\r\n' <"$f" 2>/dev/null || true)"
  fi
  if [[ -n "$boot" ]]; then
    printf '%s/?hm_boot=%s%s' "${base%/}" "$boot" "$hash"
  else
    printf '%s/%s' "${base%/}" "$hash"
  fi
}
