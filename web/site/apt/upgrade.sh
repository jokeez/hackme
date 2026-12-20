#!/usr/bin/env bash
# Fast upgrade for hackme-node — same multi-mirror download as install.sh
# (does not use slow `apt upgrade` Cloudflare fetch for the .deb blob).
#
#   curl -fsSL https://hackme.tech/apt/upgrade.sh | sudo bash
set -euo pipefail

if [[ "${EUID:-$(id -u)}" -ne 0 ]]; then
  echo "[hackme-apt] run as root: curl -fsSL https://hackme.tech/apt/upgrade.sh | sudo bash" >&2
  exit 1
fi

APT_BASE_EXPLICIT=0
[[ -n "${HACKME_APT_BASE:-}" ]] && APT_BASE_EXPLICIT=1
APT_BASE="${HACKME_APT_BASE:-https://hackme.tech/apt}"
APT_BASE="${APT_BASE%/}"
TMP="$(mktemp)"
trap 'rm -f "$TMP"' EXIT
if ! curl -fsSL --connect-timeout 5 --max-time 12 "${APT_BASE}/install.sh" -o "$TMP"; then
  if [[ "$APT_BASE_EXPLICIT" -eq 0 ]] && curl -fsSL --connect-timeout 5 --max-time 20 \
      "https://dl.hackme.tech/apt/install.sh" -o "$TMP"; then
    APT_BASE="https://dl.hackme.tech/apt"
    export HACKME_APT_BASE="$APT_BASE"
    export HACKME_SITE="${HACKME_SITE:-https://dl.hackme.tech}"
    echo "[hackme-apt] ${APT_BASE} (direct mirror; hackme.tech install.sh did not finish)"
  else
    echo "[hackme-apt] FAIL: could not download ${APT_BASE}/install.sh" >&2
    exit 1
  fi
fi
chmod +x "$TMP"
echo "[hackme-apt] upgrade via install.sh mirrors…"
bash "$TMP"
