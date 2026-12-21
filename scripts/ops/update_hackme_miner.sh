#!/usr/bin/env bash
# HackMe miner/node self-update (L1) — Linux desktop + /opt/hackme (+ HackMe OS O1).
#
# Reads latest.json, downloads linux tar.gz, verifies SHA256, replaces binaries,
# never touches .env / data / logs / wallet seeds. Keeps one previous/ backup.
#
# Usage:
#   bash scripts/ops/update_hackme_miner.sh
#   bash scripts/ops/update_hackme_miner.sh --install-dir /opt/hackme
#   bash scripts/ops/update_hackme_miner.sh --dry-run
#   HACKME_LATEST_URL=file:///tmp/latest.json bash scripts/ops/update_hackme_miner.sh --install-dir ./myinstall
#
# Env:
#   HACKME_LATEST_URL   default: https://hackme.tech/dist/latest.json
#                       fallbacks tried automatically (GitHub release latest.json)
#   HACKME_INSTALL_DIR  default: script's parent if it looks like an install, else /opt/hackme
#   HACKME_UPDATE_RESTART=1  stop/start via stop_hackme_miner.sh + start_hackme_miner.sh when present
#   HACKME_UPDATE_SIG_MODE  require (default) | warn | off — ed25519 latest.json.sig verify
#   HACKME_UPDATE_PUBKEY    path to hackme_update_ed25519.pub.pem (optional override)
set -euo pipefail

UPDATER_VERSION=1
log() { echo "[hackme-update $(date -u +%H:%M:%S)] $*"; }
die() { echo "[hackme-update] ERROR: $*" >&2; exit 1; }

# SEC-STABLE-01: detached ed25519 signature over latest.json (OpenSSL rawin).
# Default warn for rc; set require (or claim stable with require default) for fail-closed.
# SEC-STABLE-01: fail closed. An unverified latest.json is how a compromised
# download host pushes a binary to every miner, and "warn" installed it anyway.
# Verified before flipping: hackme.tech/dist and the GitHub release fallback both
# serve a 64-byte latest.json.sig that validates against the shipped pubkey.
SIG_MODE="${HACKME_UPDATE_SIG_MODE:-require}"
case "$SIG_MODE" in warn|require|off) ;; *) die "HACKME_UPDATE_SIG_MODE must be warn|require|off" ;; esac

DRY_RUN=0
INSTALL_DIR="${HACKME_INSTALL_DIR:-}"
FORCE=0
RESTART="${HACKME_UPDATE_RESTART:-0}"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --install-dir|-d) INSTALL_DIR="${2:-}"; shift 2 ;;
    --dry-run) DRY_RUN=1; shift ;;
    --force) FORCE=1; shift ;;
    --restart) RESTART=1; shift ;;
    --help|-h)
      sed -n '2,20p' "$0"
      exit 0
      ;;
    *) die "unknown arg: $1" ;;
  esac
done

require_cmd() {
  command -v "$1" >/dev/null 2>&1 || die "missing command: $1"
}
require_cmd curl
require_cmd tar
require_cmd sha256sum
require_cmd mktemp
# Fresh deb/rpm/Arch installs ship curl, not jq. Prefer jq, then python3.
if ! command -v jq >/dev/null 2>&1 && ! command -v python3 >/dev/null 2>&1; then
  die "missing command: jq or python3"
fi

json_get() {
  local file="$1" query="$2"
  if command -v jq >/dev/null 2>&1; then
    jq -r "$query" "$file"
    return
  fi
  python3 - "$file" "$query" <<'PY'
import json, sys
doc = json.load(open(sys.argv[1], encoding="utf-8"))
query = sys.argv[2]
if query == ".schema // empty":
    print(doc.get("schema") or "")
elif query == ".min_updater // 1":
    print(doc.get("min_updater") if doc.get("min_updater") is not None else 1)
elif query == ".version":
    print(doc.get("version") or "")
else:
    raise SystemExit("unsupported latest.json query: " + query)
PY
}

json_linux_platform() {
  local file="$1"
  if command -v jq >/dev/null 2>&1; then
    jq -c '.platforms[] | select(.id=="linux")' "$file" | head -1
    return
  fi
  python3 - "$file" <<'PY'
import json, sys
doc = json.load(open(sys.argv[1], encoding="utf-8"))
for plat in doc.get("platforms") or []:
    if plat.get("id") == "linux":
        print(json.dumps(plat, separators=(",", ":")))
        break
PY
}

json_plat_field() {
  local plat="$1" field="$2"
  if command -v jq >/dev/null 2>&1; then
    if [[ "$field" == "mirror_url" ]]; then
      jq -r '.mirror_url // empty' <<<"$plat"
    else
      jq -r --arg field "$field" '.[$field] // empty' <<<"$plat"
    fi
    return
  fi
  python3 - "$plat" "$field" <<'PY'
import json, sys
plat = json.loads(sys.argv[1])
val = plat.get(sys.argv[2])
print("" if val is None else val)
PY
}

# Resolve install dir
if [[ -z "$INSTALL_DIR" ]]; then
  HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
  if [[ -x "${HERE}/hackme" || -x "${HERE}/bin/hackme" ]]; then
    INSTALL_DIR="$HERE"
  elif [[ -x /opt/hackme/hackme ]]; then
    INSTALL_DIR=/opt/hackme
  else
    INSTALL_DIR="$HERE"
  fi
fi
INSTALL_DIR="$(cd "$INSTALL_DIR" 2>/dev/null && pwd)" || die "install-dir not found: $INSTALL_DIR"
log "install_dir=$INSTALL_DIR dry_run=$DRY_RUN"

# Binaries / layout to refresh (never .env / data / logs)
replace_list=(
  hackme
  minersign
  workerpoh
  workerfuzz
  workerpoh-opencl
  workerpoh-cuda
  fleetplan
  install_hackme.sh
  setup_hackme_miner.sh
  start_hackme_miner.sh
  stop_hackme_miner.sh
  update_hackme_miner.sh
  update_hackme_os_binaries.sh
  install_hunt_engines.sh
  prune_hunt_miner_caches.sh
  install_from_code_toolchains.sh
  install_menu_entry.sh
  hackme.desktop.template
  hackme-dashboard.desktop.template
  hackme-update-verify
  hackme-wasm-check
  hackme_update_ed25519.pub.pem
  RELEASE_QUICKSTART.md
  README.md
)

restore_interrupted_update() {
  local marker="${INSTALL_DIR}/.hackme-update-in-progress"
  [[ -f "$marker" ]] || return 0
  local backup name
  backup="$(tr -d '\r\n' <"$marker")"
  if [[ -z "$backup" || ! -d "$backup" ]]; then
    log "ERROR: interrupted update marker has no backup"
    return 1
  fi
  log "restoring interrupted update from $backup"
  for name in "${replace_list[@]}"; do
    if [[ -e "${backup}/${name}" ]]; then
      cp -a "${backup}/${name}" "${INSTALL_DIR}/${name}"
    fi
  done
  if [[ -d "${backup}/bin" ]]; then
    mkdir -p "${INSTALL_DIR}/bin"
    cp -a "${backup}/bin/." "${INSTALL_DIR}/bin/"
  fi
  if [[ -d "${backup}/lib" ]]; then
    mkdir -p "${INSTALL_DIR}/lib"
    cp -a "${backup}/lib/." "${INSTALL_DIR}/lib/"
  fi
  rm -f "$marker"
  log "interrupted update restored"
}
restore_interrupted_update

# Refuse if apt/dpkg owns this prefix (L3 later) — optional soft warn
if command -v dpkg >/dev/null 2>&1; then
  if dpkg -S "${INSTALL_DIR}/hackme" >/dev/null 2>&1; then
    log "WARN: ${INSTALL_DIR}/hackme is owned by dpkg — prefer: sudo apt upgrade hackme-node (when apt repo is live)"
    [[ "$FORCE" == "1" ]] || die "refusing to fight dpkg (pass --force to override)"
  fi
fi

LATEST_URLS=()
if [[ -n "${HACKME_LATEST_URL:-}" ]]; then
  LATEST_URLS+=("$HACKME_LATEST_URL")
fi
LATEST_URLS+=(
  "https://hackme.tech/dist/latest.json"
  "https://dl.hackme.tech/dist/latest.json"
  "https://github.com/jokeez/hackme/releases/latest/download/latest.json"
)

TMP="$(mktemp -d)"
trap 'rc=$?; if [[ $rc -ne 0 ]]; then restore_interrupted_update || true; fi; rm -rf "$TMP"' EXIT
LATEST_FILE="${TMP}/latest.json"

# Resolve ed25519 pubkey: env → next to this script → install dir → repo keys/
resolve_update_pubkey() {
  if [[ -n "${HACKME_UPDATE_PUBKEY:-}" && -f "${HACKME_UPDATE_PUBKEY}" ]]; then
    echo "${HACKME_UPDATE_PUBKEY}"
    return 0
  fi
  local here cand
  here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
  for cand in \
    "${here}/hackme_update_ed25519.pub.pem" \
    "${INSTALL_DIR}/hackme_update_ed25519.pub.pem" \
    "${here}/lib/hackme_update_ed25519.pub.pem" \
    "${INSTALL_DIR}/lib/hackme_update_ed25519.pub.pem" \
    "${here}/../release/keys/hackme_update_ed25519.pub.pem" \
    "${here}/../../scripts/release/keys/hackme_update_ed25519.pub.pem"
  do
    if [[ -f "$cand" ]]; then
      # rc20 leaves the key only under lib/. Promote it beside the updater.
      if [[ "$cand" == */lib/hackme_update_ed25519.pub.pem && ! -s "${INSTALL_DIR}/hackme_update_ed25519.pub.pem" ]]; then
        install -m 0644 "$cand" "${INSTALL_DIR}/hackme_update_ed25519.pub.pem" 2>/dev/null || true
        if [[ -s "${INSTALL_DIR}/hackme_update_ed25519.pub.pem" ]]; then
          echo "${INSTALL_DIR}/hackme_update_ed25519.pub.pem"
          return 0
        fi
      fi
      echo "$cand"
      return 0
    fi
  done
  return 1
}

verify_latest_ed25519_sig() {
  local json="$1" base_url="$2"
  local sig="${TMP}/latest.json.sig" pub=""
  if [[ "$SIG_MODE" == "off" ]]; then
    log "ed25519 sig verify off (HACKME_UPDATE_SIG_MODE=off)"
    return 0
  fi
  # rc20 self-update replaces this script and copies linux/lib, but it does not
  # install hackme-update-verify. The new binary can still verify the feed.
  local helper="" node="" script_dir
  script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
  for cand in \
    "${INSTALL_DIR}/hackme-update-verify" \
    "${script_dir}/hackme-update-verify"
  do
    if [[ -x "$cand" ]]; then helper="$cand"; break; fi
  done
  for cand in \
    "${INSTALL_DIR}/hackme" \
    "${script_dir}/hackme"
  do
    if [[ -x "$cand" ]]; then node="$cand"; break; fi
  done
  if [[ -z "$helper" && -z "$node" ]] && ! command -v openssl >/dev/null 2>&1; then
    if [[ "$SIG_MODE" == "require" ]]; then
      die "hackme-update-verify, hackme, or openssl required to verify ed25519 latest.json.sig"
    fi
    log "WARN: no signature verifier — cannot verify ed25519 latest.json.sig"
    return 0
  fi
  if ! pub="$(resolve_update_pubkey)"; then
    if [[ "$SIG_MODE" == "require" ]]; then
      die "ed25519 pubkey missing (ship hackme_update_ed25519.pub.pem or set HACKME_UPDATE_PUBKEY)"
    fi
    log "WARN: ed25519 pubkey missing — skipping latest.json.sig verify"
    return 0
  fi
  local sig_ok=0
  if [[ "$base_url" == file://* ]]; then
    local src="${base_url#file://}.sig"
    [[ -f "$src" ]] && cp "$src" "$sig" && sig_ok=1
  else
    local sig_url="${base_url}.sig"
    if fetch_https "$sig_url" "$sig" 30; then
      sig_ok=1
    fi
  fi
  if [[ "$sig_ok" != "1" || ! -s "$sig" ]]; then
    if [[ "$SIG_MODE" == "require" ]]; then
      die "latest.json.sig missing (HACKME_UPDATE_SIG_MODE=require)"
    fi
    log "WARN: latest.json.sig missing — L1 feed unsigned (sha256 still enforced)"
    return 0
  fi
  local verified=0
  if [[ -n "$helper" ]] && "$helper" -pubkey "$pub" -in "$json" -sig "$sig" >/dev/null 2>&1; then
    verified=1
  elif [[ -n "$node" ]] && "$node" -verify-update-sig -pubkey "$pub" -in "$json" -sig "$sig" >/dev/null 2>&1; then
    verified=1
  elif command -v openssl >/dev/null 2>&1 && openssl pkeyutl -verify -pubin -inkey "$pub" -rawin -in "$json" -sigfile "$sig" >/dev/null 2>&1; then
    verified=1
  fi
  if [[ "$verified" == "1" ]]; then
    log "ed25519 latest.json.sig ok"
    return 0
  fi
  if [[ "$SIG_MODE" == "require" ]]; then
    die "ed25519 latest.json.sig verify failed (fail-closed)"
  fi
  log "WARN: ed25519 latest.json.sig verify failed — continuing (HACKME_UPDATE_SIG_MODE=warn)"
  return 0
}

update_host_allowed() {
  local host="$1"
  case "$host" in
    hackme.tech|www.hackme.tech|dl.hackme.tech|github.com|objects.githubusercontent.com|release-assets.githubusercontent.com) return 0 ;;
    *) return 1 ;;
  esac
}

https_host() {
  local u="$1" host
  host="${u#https://}"
  host="${host%%/*}"
  host="${host%%:*}"
  printf '%s' "$host"
}

fetch_https() {
  local url="$1" out="$2" timeout="$3" effective
  effective="$(curl -fsSL --proto '=https' --proto-redir '=https' --connect-timeout 8 --max-time "$timeout" -o "$out" -w '%{url_effective}' "$url")" || return 1
  [[ "$effective" == https://* ]] || return 1
  update_host_allowed "$(https_host "$effective")" || return 1
}

fetch_ok=0
fetched_from=""
for u in "${LATEST_URLS[@]}"; do
  log "fetch latest.json ← $u"
  if [[ "$u" == file://* ]]; then
    if cp "${u#file://}" "$LATEST_FILE"; then
      fetch_ok=1
      fetched_from="$u"
      break
    fi
  elif [[ "$u" == https://* ]] && update_host_allowed "$(https_host "$u")" && fetch_https "$u" "$LATEST_FILE" 15; then
    fetch_ok=1
    fetched_from="$u"
    break
  else
    log "miss: $u"
  fi
done
[[ "$fetch_ok" == "1" ]] || die "could not fetch latest.json from any URL"

verify_latest_ed25519_sig "$LATEST_FILE" "$fetched_from"

schema="$(json_get "$LATEST_FILE" '.schema // empty')"
[[ "$schema" == "hackme.release.latest.v1" ]] || die "unsupported latest.json schema: ${schema:-empty}"
min_up="$(json_get "$LATEST_FILE" '.min_updater // 1')"
if [[ "$min_up" =~ ^[0-9]+$ ]] && [[ "$UPDATER_VERSION" -lt "$min_up" ]]; then
  die "updater protocol too old (local=$UPDATER_VERSION need>=$min_up) — re-download update_hackme_miner.sh from the release"
fi
remote_ver="$(json_get "$LATEST_FILE" '.version')"
[[ -n "$remote_ver" && "$remote_ver" != null ]] || die "latest.json missing version"

local_ver=""
if [[ -x "${INSTALL_DIR}/hackme" ]]; then
  local_ver="$("${INSTALL_DIR}/hackme" --version 2>/dev/null | head -1 || true)"
  # tolerate "HackMe 0.1.0-rc15" or bare version
  local_ver="$(echo "$local_ver" | grep -Eo '[0-9]+\.[0-9]+\.[0-9]+[^[:space:]]*' | head -1 || true)"
fi
if [[ -z "$local_ver" && -f "${INSTALL_DIR}/BUILD_INFO.txt" ]]; then
  local_ver="$(awk -F= '/^version=/{print $2; exit}' "${INSTALL_DIR}/BUILD_INFO.txt" | tr -d '\r')"
fi
log "local=${local_ver:-unknown} remote=$remote_ver"

if [[ -n "$local_ver" && "$local_ver" == "$remote_ver" && "$FORCE" != "1" ]]; then
  log "already up to date ($local_ver) — nothing to do"
  exit 0
fi
# Never downgrade: a pre-release (-rcN) sorts before its final release ("~" in sort -V).
if [[ -n "$local_ver" && "$FORCE" != "1" ]]; then
  newest="$(printf '%s\n%s\n' "${local_ver//-/\~}" "${remote_ver//-/\~}" | sort -V | tail -1)"
  if [[ "$newest" == "${local_ver//-/\~}" ]]; then
    log "local $local_ver is newer than latest.json $remote_ver — nothing to do (FORCE=1 to reinstall)"
    exit 0
  fi
fi

plat="$(json_linux_platform "$LATEST_FILE")"
[[ -n "$plat" ]] || die "latest.json has no linux platform"
file="$(json_plat_field "$plat" file)"
sha="$(json_plat_field "$plat" sha256)"
url="$(json_plat_field "$plat" url)"
mirror="$(json_plat_field "$plat" mirror_url)"
[[ -n "$file" && -n "$sha" && -n "$url" ]] || die "linux platform incomplete"
# Published mirrors still name hackme.tech. If that body stalls, the same path
# on the direct host is the signed feed this updater already trusts.
dl_url=""
dl_mirror=""
case "$url" in
  https://hackme.tech/*) dl_url="https://dl.hackme.tech/${url#https://hackme.tech/}" ;;
  https://www.hackme.tech/*) dl_url="https://dl.hackme.tech/${url#https://www.hackme.tech/}" ;;
esac
case "$mirror" in
  https://hackme.tech/*) dl_mirror="https://dl.hackme.tech/${mirror#https://hackme.tech/}" ;;
  https://www.hackme.tech/*) dl_mirror="https://dl.hackme.tech/${mirror#https://www.hackme.tech/}" ;;
esac

# file comes from remote JSON: a bare archive name only (no path), or curl could write anywhere.
[[ "$file" =~ ^[A-Za-z0-9._+-]+$ && "$file" != .* ]] || die "latest.json: bad file name"
ARCHIVE="${TMP}/${file}"
download_ok=0
for u in "$url" "$mirror" "$dl_url" "$dl_mirror"; do
  [[ -n "$u" && "$u" != null ]] || continue
  # Only https from a remote feed; file:// only when the feed itself is a local file (tests).
  if [[ "$u" == file://* && "${HACKME_LATEST_URL:-}" != file://* ]] || [[ "$u" != file://* && "$u" != https://* ]]; then
    log "skip non-https download URL: $u"
    continue
  fi
  # Host allowlist: a tampered latest.json must not point the updater at an arbitrary host
  # (sha256 still required; this narrows publisher-confusion / open-redirect class).
  if [[ "$u" == https://* ]]; then
    host="${u#https://}"
    host="${host%%/*}"
    host="${host%%:*}"
    case "$host" in
      hackme.tech|www.hackme.tech|dl.hackme.tech|github.com|objects.githubusercontent.com|release-assets.githubusercontent.com) ;;
      *)
        log "skip non-allowlisted download host: $host"
        continue
        ;;
    esac
  fi
  log "download $u"
  if [[ "$u" == file://* ]]; then
    cp "${u#file://}" "$ARCHIVE" && download_ok=1 && break
  elif fetch_https "$u" "$ARCHIVE" 600; then
    download_ok=1
    break
  fi
  log "download miss: $u"
done
[[ "$download_ok" == "1" ]] || die "failed to download $file"

got="$(sha256sum "$ARCHIVE" | awk '{print $1}')"
[[ "$got" == "$sha" ]] || die "SHA256 mismatch (got $got want $sha)"
# L1: sha256 required; ed25519 latest.json.sig via HACKME_UPDATE_SIG_MODE (warn|require|off).
# Prefer signed apt (L3 GPG) when available: sudo apt upgrade hackme-node
log "sha256 ok (L1; ed25519 feed mode=${SIG_MODE})"

EXTRACT="${TMP}/extract"
mkdir -p "$EXTRACT"
tar -xzf "$ARCHIVE" -C "$EXTRACT"
PAYLOAD="$(find "$EXTRACT" -maxdepth 2 -type d -name linux | head -1)"
[[ -n "$PAYLOAD" && -f "${PAYLOAD}/hackme" ]] || die "linux/hackme not found in archive"

if [[ "$DRY_RUN" == "1" ]]; then
  log "DRY-RUN would install binaries from $PAYLOAD → $INSTALL_DIR (preserve .env data logs)"
  ls -la "$PAYLOAD" | head -20
  exit 0
fi

# Optional stop
if [[ "$RESTART" == "1" && -x "${INSTALL_DIR}/stop_hackme_miner.sh" ]]; then
  log "stopping miner via stop_hackme_miner.sh"
  bash "${INSTALL_DIR}/stop_hackme_miner.sh" || true
fi

PREV="${INSTALL_DIR}/previous"
mkdir -p "$PREV"
stamp="$(date -u +%Y%m%dT%H%M%SZ)"
BACKUP="${PREV}/${stamp}"
mkdir -p "$BACKUP"

log "backing up → $BACKUP"
for name in "${replace_list[@]}"; do
  if [[ -e "${INSTALL_DIR}/${name}" ]]; then
    cp -a "${INSTALL_DIR}/${name}" "${BACKUP}/" 2>/dev/null || true
  fi
done
if [[ -d "${INSTALL_DIR}/bin" ]]; then
  mkdir -p "${BACKUP}/bin"
  cp -a "${INSTALL_DIR}/bin/." "${BACKUP}/bin/" 2>/dev/null || true
fi
if [[ -d "${INSTALL_DIR}/lib" ]]; then
  mkdir -p "${BACKUP}/lib"
  cp -a "${INSTALL_DIR}/lib/." "${BACKUP}/lib/" 2>/dev/null || true
fi

# Refuse a require-mode payload with no key before any binary is replaced.
if [[ -f "${PAYLOAD}/update_hackme_miner.sh" ]] \
  && grep -q 'HACKME_UPDATE_SIG_MODE:-require' "${PAYLOAD}/update_hackme_miner.sh" \
  && [[ ! -f "${PAYLOAD}/hackme_update_ed25519.pub.pem" ]] \
  && [[ ! -s "${INSTALL_DIR}/hackme_update_ed25519.pub.pem" ]]; then
  die "release payload is missing hackme_update_ed25519.pub.pem"
fi

printf '%s\n' "$BACKUP" >"${INSTALL_DIR}/.hackme-update-in-progress"
log "installing binaries"
install -m 0755 "${PAYLOAD}/hackme" "${INSTALL_DIR}/hackme"
if [[ "${HACKME_UPDATE_TEST_FAIL_AFTER_REPLACE:-}" == "1" ]]; then
  die "test interrupt after replace"
fi
for name in minersign workerpoh workerfuzz workerpoh-opencl workerpoh-cuda fleetplan; do
  if [[ -f "${PAYLOAD}/${name}" ]]; then
    install -m 0755 "${PAYLOAD}/${name}" "${INSTALL_DIR}/${name}"
  fi
done
if [[ -d "${PAYLOAD}/bin" ]]; then
  mkdir -p "${INSTALL_DIR}/bin"
  cp -a "${PAYLOAD}/bin/." "${INSTALL_DIR}/bin/"
  chmod -R a+rX "${INSTALL_DIR}/bin" || true
  find "${INSTALL_DIR}/bin" -type f -exec chmod a+x {} + 2>/dev/null || true
fi
if [[ -d "${PAYLOAD}/lib" ]]; then
  mkdir -p "${INSTALL_DIR}/lib"
  cp -a "${PAYLOAD}/lib/." "${INSTALL_DIR}/lib/"
fi
if [[ -f "${PAYLOAD}/hackme-update-verify" ]]; then
  install -m 0755 "${PAYLOAD}/hackme-update-verify" "${INSTALL_DIR}/hackme-update-verify"
fi
if [[ -f "${PAYLOAD}/hackme-wasm-check" ]]; then
  install -m 0755 "${PAYLOAD}/hackme-wasm-check" "${INSTALL_DIR}/hackme-wasm-check"
fi
# require-mode updates need the public key beside the updater. rc20 payloads omit it.
if [[ -f "${PAYLOAD}/hackme_update_ed25519.pub.pem" ]]; then
  install -m 0644 "${PAYLOAD}/hackme_update_ed25519.pub.pem" "${INSTALL_DIR}/hackme_update_ed25519.pub.pem"
fi
# Keep updater script current when shipped in payload
if [[ -f "${PAYLOAD}/update_hackme_miner.sh" ]]; then
  install -m 0755 "${PAYLOAD}/update_hackme_miner.sh" "${INSTALL_DIR}/update_hackme_miner.sh"
fi
for helper in install_hackme.sh setup_hackme_miner.sh start_hackme_miner.sh stop_hackme_miner.sh RELEASE_QUICKSTART.md; do
  if [[ -f "${PAYLOAD}/${helper}" ]]; then
    install -m 0644 "${PAYLOAD}/${helper}" "${INSTALL_DIR}/${helper}" 2>/dev/null || \
      install -m 0755 "${PAYLOAD}/${helper}" "${INSTALL_DIR}/${helper}"
  fi
done
[[ -f "${PAYLOAD}/start_hackme_miner.sh" ]] && chmod +x "${INSTALL_DIR}/start_hackme_miner.sh" || true
[[ -f "${PAYLOAD}/stop_hackme_miner.sh" ]] && chmod +x "${INSTALL_DIR}/stop_hackme_miner.sh" || true

if [[ -d "${PAYLOAD}/icons" ]]; then
  mkdir -p "${INSTALL_DIR}/icons"
  cp -a "${PAYLOAD}/icons/." "${INSTALL_DIR}/icons/"
fi
for helper in install_menu_entry.sh hackme.desktop.template hackme-dashboard.desktop.template; do
  if [[ -f "${PAYLOAD}/${helper}" ]]; then
    install -m 0755 "${PAYLOAD}/${helper}" "${INSTALL_DIR}/${helper}" 2>/dev/null || \
      install -m 0644 "${PAYLOAD}/${helper}" "${INSTALL_DIR}/${helper}"
  fi
done
[[ -f "${INSTALL_DIR}/install_menu_entry.sh" ]] && chmod +x "${INSTALL_DIR}/install_menu_entry.sh" || true
# Refresh branded menu entry when running as root (system install)
if [[ -x "${INSTALL_DIR}/install_menu_entry.sh" && "$(id -u)" == "0" ]]; then
  INSTALL_DIR="${INSTALL_DIR}" bash "${INSTALL_DIR}/install_menu_entry.sh" \
    --install-dir "${INSTALL_DIR}" --payload-dir "${INSTALL_DIR}" 2>/dev/null || true
fi

# Version stamp for next compare
{
  echo "version=${remote_ver}"
  echo "updated_utc=${stamp}"
  echo "source_sha256=${sha}"
} >"${INSTALL_DIR}/BUILD_INFO.txt"

# Hunt engines (clang + AFL++ + bubblewrap) — best-effort; Dig works without them.
for helper in install_hunt_engines.sh prune_hunt_miner_caches.sh install_from_code_toolchains.sh; do
  if [[ -f "${PAYLOAD}/${helper}" ]]; then
    install -m 0755 "${PAYLOAD}/${helper}" "${INSTALL_DIR}/${helper}"
  fi
done
if [[ "${HACKME_SKIP_HUNT_ENGINES:-0}" != "1" ]]; then
  eng=""
  for cand in "${INSTALL_DIR}/install_hunt_engines.sh" "${PAYLOAD}/install_hunt_engines.sh"; do
    [[ -f "$cand" ]] && { eng="$cand"; break; }
  done
  if [[ -n "$eng" ]]; then
    log "ensuring Hunt engines (clang/AFL++/bwrap) → $INSTALL_DIR"
    if [[ "$(id -u)" == "0" ]]; then
      HACKME_PREFIX="${INSTALL_DIR}" bash "$eng" --system --prefix "${INSTALL_DIR}" \
        || log "WARN: Hunt engine install incomplete (Hunt soft-skips; Dig unchanged)"
    else
      HACKME_PREFIX="${INSTALL_DIR}" bash "$eng" --prefix "${INSTALL_DIR}" \
        || log "WARN: Hunt engine install incomplete (need sudo for apt clang/bwrap)"
    fi
  fi
  if [[ -x "${INSTALL_DIR}/prune_hunt_miner_caches.sh" ]]; then
    bash "${INSTALL_DIR}/prune_hunt_miner_caches.sh" --repo "${INSTALL_DIR}" || true
  fi
fi

# Preserve markers — assert we did not wipe env
for keep in .env .env.desktop .env.vps data logs .env.hunt-engines; do
  if [[ -e "${INSTALL_DIR}/${keep}" ]]; then
    log "preserved: $keep"
  fi
done

if [[ "$RESTART" == "1" && -x "${INSTALL_DIR}/start_hackme_miner.sh" ]]; then
  log "starting miner via start_hackme_miner.sh"
  bash "${INSTALL_DIR}/start_hackme_miner.sh" || log "WARN: start returned non-zero"
fi

rm -f "${INSTALL_DIR}/.hackme-update-in-progress"
log "OK updated → $remote_ver (backup $BACKUP)"
