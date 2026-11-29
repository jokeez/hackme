# Source from ops scripts. A secret header is handed to curl on stdin
# (--config -) so the value never appears in process argv.
# Usage: hackme_curl_token "X-Hackme-Admin-Token" "$TOKEN" <curl args...>
# An empty token sends no secret header.

hackme_curl_token() {
  local name="$1" value="$2"
  shift 2
  if [[ -z "${value}" ]]; then
    curl "$@"
    return
  fi
  local esc="${value//\\/\\\\}"
  esc="${esc//\"/\\\"}"
  printf 'header = "%s: %s"\n' "$name" "$esc" | curl --config - "$@"
}

# Chain admin calls that send both the header and Authorization: Bearer.
hackme_curl_admin() {
  local value="$1"
  shift
  if [[ -z "${value}" ]]; then
    curl "$@"
    return
  fi
  local esc="${value//\\/\\\\}"
  esc="${esc//\"/\\\"}"
  printf 'header = "X-Hackme-Admin-Token: %s"\nheader = "Authorization: Bearer %s"\n' "$esc" "$esc" \
    | curl --config - "$@"
}
