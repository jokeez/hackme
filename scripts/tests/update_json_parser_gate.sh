#!/usr/bin/env bash
# Linux updater must parse latest.json when jq is absent. python3 is the fallback.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
UPD="$ROOT/scripts/ops/update_hackme_miner.sh"
command -v python3 >/dev/null || { echo "[json-parser] python3 required for this gate" >&2; exit 2; }

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
mkdir -p "$TMP/bin" "$TMP/install"
# PATH with the updater's tools, and without jq.
for c in bash python3 curl tar sha256sum mktemp date grep awk sed head cat cp mv rm mkdir chmod find openssl uname dirname basename tr cut wc sort tail ls; do
  src="$(command -v "$c" || true)"
  [[ -n "$src" ]] && ln -sf "$src" "$TMP/bin/$c"
done
[[ ! -e "$TMP/bin/jq" ]]

cat >"$TMP/latest.json" <<'EOF'
{
  "schema": "hackme.release.latest.v1",
  "version": "0.0.0-parser",
  "min_updater": 1,
  "platforms": [
    {"id":"linux","file":"hackme_0.0.0-parser_linux.tar.gz","sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","url":"https://dl.hackme.tech/dist/hackme_0.0.0-parser_linux.tar.gz","mirror_url":"https://hackme.tech/dist/hackme_0.0.0-parser_linux.tar.gz"}
  ]
}
EOF
echo "version=0.0.0-parser" >"$TMP/install/BUILD_INFO.txt"
printf '#!/bin/sh\necho HackMe 0.0.0-parser\n' >"$TMP/install/hackme"
chmod +x "$TMP/install/hackme"

# Same version exits before download. That still parses schema, version, and platform.
out="$(PATH="$TMP/bin" HACKME_UPDATE_SIG_MODE=off HACKME_LATEST_URL="file://${TMP}/latest.json" \
  bash "$UPD" --install-dir "$TMP/install" --dry-run 2>&1)" || {
  echo "$out" >&2
  echo "[json-parser] FAIL updater died without jq" >&2
  exit 1
}
echo "$out" | grep -q 'already up to date' || {
  echo "$out" >&2
  echo "[json-parser] FAIL parser did not read version without jq" >&2
  exit 1
}
echo "[json-parser] PASS updater parses latest.json without jq"
