#!/usr/bin/env bash
# Root helper for Hardware tune. The node stays unprivileged and may call only
# these nvidia-smi operations through sudo. Anything else is rejected.
set -euo pipefail

if [[ $# -lt 3 || "$1" != "-i" ]]; then
  echo "usage: hackme-nvidia-tune -i <gpu> <-pl watts|-lgc mhz|-lmc mhz|-rgc|-rmc|-pm 1>" >&2
  exit 2
fi

gpu="$2"
if [[ ! "$gpu" =~ ^[0-9]+$ ]]; then
  echo "gpu index must be numeric" >&2
  exit 2
fi

shift 2
op="$1"
shift

need_root() {
  if [[ "${EUID}" -ne 0 ]]; then
    echo "hackme-nvidia-tune must run as root" >&2
    exit 1
  fi
}

mhz_ok() {
  [[ "$1" =~ ^[0-9]+$ ]] || return 1
  local n="$1"
  (( n >= 100 && n <= 10000 ))
}

case "$op" in
  -pl)
    [[ $# -eq 1 && "$1" =~ ^[0-9]+$ ]] || { echo "power limit must be watts" >&2; exit 2; }
    (( "$1" >= 50 && "$1" <= 1000 )) || { echo "power limit out of range" >&2; exit 2; }
    need_root
    exec nvidia-smi -i "$gpu" -pl "$1"
    ;;
  -lgc|-lmc)
    [[ $# -eq 1 ]] || { echo "clock lock needs one MHz value" >&2; exit 2; }
    val="$1"
    if [[ "$val" == *,* ]]; then
      left="${val%,*}"
      right="${val#*,}"
      mhz_ok "$left" && mhz_ok "$right" && [[ "$left" == "$right" ]] || { echo "clock lock out of range" >&2; exit 2; }
    else
      mhz_ok "$val" || { echo "clock lock out of range" >&2; exit 2; }
    fi
    need_root
    exec nvidia-smi -i "$gpu" "$op" "$val"
    ;;
  -rgc|-rmc)
    [[ $# -eq 0 ]] || { echo "clock reset takes no value" >&2; exit 2; }
    need_root
    exec nvidia-smi -i "$gpu" "$op"
    ;;
  -pm)
    [[ $# -eq 1 && "$1" == "1" ]] || { echo "persistence mode only accepts 1" >&2; exit 2; }
    need_root
    exec nvidia-smi -i "$gpu" -pm 1
    ;;
  *)
    echo "unsupported nvidia tune operation" >&2
    exit 2
    ;;
esac
