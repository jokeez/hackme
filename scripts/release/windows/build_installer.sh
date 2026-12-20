#!/usr/bin/env bash
# Build HackMe-Setup-<version>.exe with Inno Setup 6.
#
# Usage (repo root):
#   bash scripts/release/windows/build_installer.sh [VERSION]
#   VERSION=0.1.0-rc11c bash scripts/release/make_release_bundle.sh  # builds installer if iscc/docker available

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
cd "${ROOT_DIR}"

VERSION="${1:-${VERSION:-}}"
if [[ -z "${VERSION}" ]]; then
  echo "usage: $0 <version>   (or set VERSION=)" >&2
  exit 2
fi

DIST_DIR="${ROOT_DIR}/dist/release_${VERSION}"
WIN_DIR="${DIST_DIR}/windows"
ISS="${ROOT_DIR}/scripts/release/windows/hackme.iss"

if [[ ! -f "${WIN_DIR}/hackme.exe" ]]; then
  echo "[inno] missing ${WIN_DIR}/hackme.exe — run: VERSION=${VERSION} bash scripts/release/make_release_bundle.sh" >&2
  exit 1
fi
if [[ ! -f "${WIN_DIR}/pool.miner.token" ]]; then
  echo "[inno] missing ${WIN_DIR}/pool.miner.token — rebuild release with .secrets/hackme_coordinator_worker_token" >&2
  exit 1
fi
if [[ ! -f "${ISS}" ]]; then
  echo "[inno] missing ${ISS}" >&2
  exit 1
fi

# Inno numeric metadata cannot carry a prerelease suffix. 0.1.0-rc20 -> 0.1.0.0.
VERSION_INFO="$(printf '%s' "${VERSION}" | sed -E 's/^([0-9]+)\.([0-9]+)\.([0-9]+).*/\1.\2.\3.0/')"
if [[ ! "${VERSION_INFO}" =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "[inno] cannot derive numeric version metadata from ${VERSION}" >&2
  exit 1
fi

run_iscc() {
  local iscc_bin="$1"
  echo "[inno] ${iscc_bin} /DMyAppVersion=${VERSION} /DMyAppVersionInfo=${VERSION_INFO} ${ISS}"
  "${iscc_bin}" "/DMyAppVersion=${VERSION}" "/DMyAppVersionInfo=${VERSION_INFO}" "/DMyAppPublisher=HackMe Network" "${ISS}"
}

built=0
if command -v iscc >/dev/null 2>&1; then
  run_iscc iscc
  built=1
elif [[ -x "/usr/bin/iscc" ]]; then
  run_iscc /usr/bin/iscc
  built=1
elif command -v docker >/dev/null 2>&1; then
  echo "[inno] trying Docker image amake/innosetup ..."
  docker run --rm -v "${ROOT_DIR}:/work" -w /work amake/innosetup \
    "/DMyAppVersion=${VERSION}" "/DMyAppVersionInfo=${VERSION_INFO}" "/DMyAppPublisher=HackMe Network" "scripts/release/windows/hackme.iss"
  built=1
fi

if [[ "${built}" -eq 0 ]]; then
  echo "[inno] SKIP: install Inno Setup 6 (iscc in PATH) or Docker, then re-run:" >&2
  echo "       bash scripts/release/windows/build_installer.sh ${VERSION}" >&2
  if [[ "${HACKME_REQUIRE_WINDOWS_INSTALLER:-0}" == "1" ]]; then
    exit 1
  fi
  exit 0
fi

OUT="${DIST_DIR}/HackMe-Setup-${VERSION}.exe"
ALT="${ROOT_DIR}/scripts/release/windows/dist/release_${VERSION}/HackMe-Setup-${VERSION}.exe"
if [[ ! -f "${OUT}" && -f "${ALT}" ]]; then
  mv -f "${ALT}" "${OUT}"
fi
if [[ ! -f "${OUT}" ]]; then
  echo "[inno] expected output missing: ${OUT}" >&2
  exit 1
fi

SIZE="$(stat -c%s "${OUT}")"
echo "[inno] OK: ${OUT} (${SIZE} bytes)"

# A later installer rebuild must not leave SHA256SUMS or latest.json pointing at the previous exe.
if [[ -f "${DIST_DIR}/SHA256SUMS.txt" ]]; then
  NEW_SHA="$(sha256sum "${OUT}" | awk '{print $1}')"
  tmp_sums="$(mktemp)"
  awk -v name="HackMe-Setup-${VERSION}.exe" -v sha="${NEW_SHA}" '
    $NF == name { print sha "  " name; next }
    { print }
  ' "${DIST_DIR}/SHA256SUMS.txt" > "${tmp_sums}"
  if ! grep -q "  HackMe-Setup-${VERSION}.exe$" "${tmp_sums}"; then
    printf '%s  %s\n' "${NEW_SHA}" "HackMe-Setup-${VERSION}.exe" >> "${tmp_sums}"
  fi
  mv "${tmp_sums}" "${DIST_DIR}/SHA256SUMS.txt"
  echo "[inno] refreshed SHA256SUMS.txt for HackMe-Setup-${VERSION}.exe"
  if [[ -f "${DIST_DIR}/latest.json" ]]; then
    VERSION="${VERSION}" bash "${ROOT_DIR}/scripts/release/generate_latest_json.sh" "${DIST_DIR}"
    if [[ -f "${DIST_DIR}/latest.json.sig" ]]; then
      if [[ -f "${ROOT_DIR}/.secrets/hackme_update_ed25519.pem" || -n "${HACKME_UPDATE_SIGN_KEY:-}" ]]; then
        bash "${ROOT_DIR}/scripts/release/sign_latest_json.sh" "${DIST_DIR}/latest.json"
      else
        echo "[inno] latest.json changed and latest.json.sig exists, but the signing key is missing" >&2
        exit 1
      fi
    fi
  fi
fi
