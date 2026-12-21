#!/usr/bin/env bash
# Safe first hop off published rc20.
# The rc20 updater does not verify latest.json.sig and, on other platforms, can
# stop unrelated miners. This script verifies the feed with the release public
# key, stops only this install, then runs the updater from the verified payload.
#
#   bash scripts/ops/hop_hackme_from_rc20.sh --install-dir /path/to/install
set -euo pipefail

log() { echo "[hackme-hop $(date -u +%H:%M:%S)] $*"; }
die() { echo "[hackme-hop] ERROR: $*" >&2; exit 1; }

INSTALL_DIR="${HACKME_INSTALL_DIR:-}"
DRY_RUN=0
while [[ $# -gt 0 ]]; do
  case "$1" in
    --install-dir|-d) INSTALL_DIR="${2:-}"; shift 2 ;;
    --dry-run) DRY_RUN=1; shift ;;
    *) die "unknown arg: $1" ;;
  esac
done

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
if [[ -z "$INSTALL_DIR" ]]; then
  if [[ -x "${HERE}/hackme" ]]; then
    INSTALL_DIR="$HERE"
  else
    die "pass --install-dir"
  fi
fi
INSTALL_DIR="$(cd "$INSTALL_DIR" && pwd)" || die "install-dir not found"
[[ -x "${INSTALL_DIR}/hackme" ]] || die "no hackme binary in $INSTALL_DIR"

# Release public key. Do not fetch the key from the download host.
PUBKEY_PEM="${HACKME_UPDATE_PUBKEY:-}"
if [[ -z "$PUBKEY_PEM" ]]; then
  for cand in \
    "${HERE}/hackme_update_ed25519.pub.pem" \
    "${HERE}/../release/keys/hackme_update_ed25519.pub.pem" \
    "${HERE}/../../scripts/release/keys/hackme_update_ed25519.pub.pem"
  do
    if [[ -f "$cand" ]]; then PUBKEY_PEM="$cand"; break; fi
  done
fi
[[ -n "$PUBKEY_PEM" && -f "$PUBKEY_PEM" ]] || die "missing hackme_update_ed25519.pub.pem beside the hop script"

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
LATEST="${TMP}/latest.json"
SIG="${TMP}/latest.json.sig"

host_allowed() {
  case "$1" in
    hackme.tech|www.hackme.tech|dl.hackme.tech|github.com|objects.githubusercontent.com|release-assets.githubusercontent.com) return 0 ;;
    *) return 1 ;;
  esac
}

fetch_https() {
  local url="$1" out="$2" timeout="${3:-30}" effective host
  effective="$(curl -fsSL --proto '=https' --proto-redir '=https' --connect-timeout 8 --max-time "$timeout" -o "$out" -w '%{url_effective}' "$url")" || return 1
  [[ "$effective" == https://* ]] || return 1
  host="${effective#https://}"; host="${host%%/*}"; host="${host%%:*}"
  host_allowed "$host"
}

URLS=()
if [[ -n "${HACKME_LATEST_URL:-}" ]]; then URLS+=("$HACKME_LATEST_URL"); fi
# Prefer the DNS-only host. Apex HTTPS from some networks stalls after the handshake.
URLS+=(
  "https://dl.hackme.tech/dist/latest.json"
  "https://hackme.tech/dist/latest.json"
  "https://github.com/jokeez/hackme/releases/latest/download/latest.json"
)

fetched=""
for u in "${URLS[@]}"; do
  log "fetch $u"
  if [[ "$u" == file://* ]]; then
    cp "${u#file://}" "$LATEST" && fetched="$u" && break
  elif [[ "$u" == https://* ]] && fetch_https "$u" "$LATEST"; then
    fetched="$u"
    break
  fi
done
[[ -n "$fetched" ]] || die "could not fetch latest.json"

if [[ "$fetched" == file://* ]]; then
  cp "${fetched#file://}.sig" "$SIG" || die "latest.json.sig missing"
else
  fetch_https "${fetched}.sig" "$SIG" || die "latest.json.sig missing"
fi
[[ -s "$SIG" ]] || die "latest.json.sig missing"

verified=0
if [[ -x "${HERE}/hackme-update-verify" ]] && "${HERE}/hackme-update-verify" -pubkey "$PUBKEY_PEM" -in "$LATEST" -sig "$SIG" >/dev/null 2>&1; then
  verified=1
elif command -v openssl >/dev/null 2>&1 && openssl pkeyutl -verify -pubin -inkey "$PUBKEY_PEM" -rawin -in "$LATEST" -sigfile "$SIG" >/dev/null 2>&1; then
  verified=1
elif [[ -x "${INSTALL_DIR}/hackme-update-verify" ]] && "${INSTALL_DIR}/hackme-update-verify" -pubkey "$PUBKEY_PEM" -in "$LATEST" -sig "$SIG" >/dev/null 2>&1; then
  verified=1
elif [[ -x "${INSTALL_DIR}/hackme" ]] && "${INSTALL_DIR}/hackme" -verify-update-sig -pubkey "$PUBKEY_PEM" -in "$LATEST" -sig "$SIG" >/dev/null 2>&1; then
  verified=1
fi
[[ "$verified" == "1" ]] || die "ed25519 latest.json.sig verify failed"
log "ed25519 latest.json.sig ok"

if ! command -v jq >/dev/null 2>&1 && ! command -v python3 >/dev/null 2>&1; then
  die "jq or python3 required"
fi
linux_field() {
  local field="$1"
  if command -v jq >/dev/null 2>&1; then
    jq -r --arg field "$field" '.platforms[] | select(.id=="linux") | .[$field] // empty' "$LATEST"
    return
  fi
  python3 - "$LATEST" "$field" <<'PY'
import json, sys
doc = json.load(open(sys.argv[1], encoding="utf-8"))
for plat in doc.get("platforms") or []:
    if plat.get("id") == "linux":
        val = plat.get(sys.argv[2])
        print("" if val is None else val)
        break
PY
}
file="$(linux_field file)"
sha="$(linux_field sha256)"
url="$(linux_field url)"
[[ "$file" =~ ^[A-Za-z0-9._+-]+$ && "$file" != .* ]] || die "bad file name"
ARCHIVE="${TMP}/${file}"
if [[ "$url" == file://* && "${HACKME_LATEST_URL:-}" == file://* ]]; then
  cp "${url#file://}" "$ARCHIVE"
elif [[ "$url" == https://* ]]; then
  fetch_https "$url" "$ARCHIVE" 600 || fetch_https "https://dl.hackme.tech/dist/${url#https://*/dist/}" "$ARCHIVE" 600 || die "download failed"
else
  die "download URL refused"
fi
got="$(sha256sum "$ARCHIVE" | awk '{print $1}')"
[[ "$got" == "$sha" ]] || die "SHA256 mismatch"
log "sha256 ok"

EXTRACT="${TMP}/extract"
mkdir -p "$EXTRACT"
tar -xzf "$ARCHIVE" -C "$EXTRACT"
PAYLOAD="$(find "$EXTRACT" -maxdepth 2 -type d -name linux | head -1)"
[[ -x "${PAYLOAD}/update_hackme_miner.sh" ]] || die "payload updater missing"
grep -q 'ed25519 latest.json.sig' "${PAYLOAD}/update_hackme_miner.sh" || die "payload updater does not verify the feed"

if [[ "$DRY_RUN" == "1" ]]; then
  log "DRY-RUN would hop $INSTALL_DIR with the payload updater"
  exit 0
fi

# Stop only processes whose executable lives in this install.
install_root="$(cd "$INSTALL_DIR" && pwd)"
for pid in /proc/[0-9]*; do
  exe="$(readlink -f "${pid}/exe" 2>/dev/null || true)"
  case "$exe" in
    "${install_root}/hackme"|"${install_root}/workerpoh"|"${install_root}/workerpoh-opencl"|"${install_root}/workerpoh-cuda"|"${install_root}/workerfuzz")
      kill "${pid##*/}" 2>/dev/null || true
      ;;
  esac
done

# Run the verified payload updater, never the installed rc20 updater.
HACKME_LATEST_URL="file://${LATEST}" \
HACKME_UPDATE_PUBKEY="$PUBKEY_PEM" \
HACKME_UPDATE_SIG_MODE=require \
HACKME_SKIP_HUNT_ENGINES="${HACKME_SKIP_HUNT_ENGINES:-1}" \
  bash "${PAYLOAD}/update_hackme_miner.sh" --install-dir "$INSTALL_DIR" --force

log "hop finished"
