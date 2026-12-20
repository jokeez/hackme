#!/usr/bin/env bash
set -euo pipefail

# Generate Windows PE resources (icon + version metadata) for hackme.exe.
#
# Usage:
#   VERSION=1.0.0 bash scripts/release/windows/build_windows_resources.sh

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
cd "${ROOT_DIR}"

VERSION="${VERSION:-0.1.0-dev}"
ICON_PATH="${ICON_PATH:-scripts/release/windows/hackme.ico}"
TEMPLATE="${TEMPLATE:-scripts/release/windows/versioninfo.json.template}"
OUT_SYSO="${OUT_SYSO:-resource_windows_amd64.syso}"
# Keep the generated JSON out of the tracked tree. Rewriting the committed
# snapshot during the bundle marks later worker builds vcs.modified=true.
OUT_JSON="${OUT_JSON:-dist/windows-resources/versioninfo.generated.json}"

need_cmd() {
  command -v "$1" >/dev/null 2>&1 || {
    echo "[res] missing command: $1" >&2
    exit 1
  }
}

need_cmd go
need_cmd jq

if [[ ! -f "${ICON_PATH}" ]]; then
  echo "[res] icon not found: ${ICON_PATH}" >&2
  exit 1
fi
if [[ ! -f "${TEMPLATE}" ]]; then
  echo "[res] template not found: ${TEMPLATE}" >&2
  exit 1
fi

if ! command -v goversioninfo >/dev/null 2>&1; then
  echo "[res] installing goversioninfo..."
  go install github.com/josephspurrier/goversioninfo/cmd/goversioninfo@latest
  export PATH="${PATH}:$(go env GOPATH)/bin"
fi

icon_norm="${ICON_PATH//\\//}"
# Windows numeric version cannot carry "-rcN". Use the dotted prefix, and the
# rc number as the build field: 0.1.0 -> 0.1.0.0, 0.1.0-rc20 -> 0.1.0.20.
ver_core="${VERSION%%-*}"
IFS=. read -r ver_major ver_minor ver_patch ver_build <<<"${ver_core}"
ver_major="${ver_major:-0}"
ver_minor="${ver_minor:-0}"
ver_patch="${ver_patch:-0}"
ver_build="${ver_build:-0}"
if [[ "${VERSION}" =~ -rc([0-9]+)$ ]]; then
  ver_build="${BASH_REMATCH[1]}"
fi
mkdir -p "$(dirname "${OUT_JSON}")"
jq \
  --arg version "${VERSION}" \
  --arg icon "${icon_norm}" \
  --argjson major "${ver_major}" \
  --argjson minor "${ver_minor}" \
  --argjson patch "${ver_patch}" \
  --argjson build "${ver_build}" \
  '
  .FixedFileInfo.FileVersion.Major=$major
  | .FixedFileInfo.FileVersion.Minor=$minor
  | .FixedFileInfo.FileVersion.Patch=$patch
  | .FixedFileInfo.FileVersion.Build=$build
  | .FixedFileInfo.ProductVersion.Major=$major
  | .FixedFileInfo.ProductVersion.Minor=$minor
  | .FixedFileInfo.ProductVersion.Patch=$patch
  | .FixedFileInfo.ProductVersion.Build=$build
  | .StringFileInfo.FileVersion=$version
  | .StringFileInfo.ProductVersion=$version
  | .IconPath=$icon
  ' "${TEMPLATE}" > "${OUT_JSON}"

echo "[res] generating ${OUT_SYSO}"
goversioninfo -64 -o "${OUT_SYSO}" "${OUT_JSON}"
echo "[res] done: ${OUT_SYSO}"
