# Pick a public HackMe base whose status body actually finishes.
# hackme.tech stays the default. If that HTTPS body stalls, use the DNS-only
# host dl.hackme.tech. Coordinator falls back to pool-direct TLS on :18443
# when public health or the claim POST does not finish.
# Do not bake a bare origin IP here.
#
# Usage:
#   # shellcheck source=pick_hackme_public_endpoints.sh
#   source pick_hackme_public_endpoints.sh
#   hackme_pick_public_endpoints
#   echo "$HACKME_PICK_PUBLIC_BASE" "$HACKME_PICK_COORD_URL"

hackme_url_finishes() {
  local url="$1"
  command -v curl >/dev/null 2>&1 || return 1
  curl -fsS --connect-timeout 5 --max-time 8 "$url" -o /dev/null
}

# /health can finish on the public front while claim POST stalls. Any HTTP
# status, including 401, means the claim path answered.
hackme_claim_finishes() {
  local base="$1" code
  command -v curl >/dev/null 2>&1 || return 1
  code="$(curl -sS --connect-timeout 5 --max-time 8 -o /dev/null -w '%{http_code}' \
    -X POST -H 'Content-Type: application/json' \
    -d '{"worker_id":"path-probe"}' \
    "${base%/}/api/fuzz/work/claim_batch" || true)"
  [[ "$code" =~ ^[0-9]{3}$ && "$code" != "000" ]]
}

hackme_pick_public_endpoints() {
  local base="${1:-https://hackme.tech}"
  local coord="${2:-https://hackme.tech/pool/coordinator}"
  base="${base%/}"
  coord="${coord%/}"

  if ! hackme_url_finishes "${base}/api/status?lite=1"; then
    if hackme_url_finishes "https://dl.hackme.tech/api/status?lite=1"; then
      base="https://dl.hackme.tech"
      echo "[hackme] using ${base} (hackme.tech status did not finish)" >&2
    fi
  fi

  if ! hackme_url_finishes "${coord}/health" || ! hackme_claim_finishes "${coord}"; then
    if hackme_url_finishes "https://pool-direct.hackme.tech:18443/health"; then
      coord="https://pool-direct.hackme.tech:18443"
      echo "[hackme] using ${coord} (public coordinator claim path did not finish)" >&2
    fi
  fi

  HACKME_PICK_PUBLIC_BASE="$base"
  HACKME_PICK_COORD_URL="$coord"
}
