#!/usr/bin/env bash
# Early tty banner so rigs never show a blank screen during boot.
set -uo pipefail

msg() {
  local tty="$1"
  [[ -w "$tty" ]] || return 0
  {
    printf '\033[H\033[2J\033[1;32m'
    echo "╔══════════════════════════════════════════════════════════╗"
    echo "║  HackMe OS — booting the local dashboard                 ║"
    echo "║  http://127.0.0.1:8080                                   ║"
    echo "║  Pool: https://hackme.tech                               ║"
    echo "╚══════════════════════════════════════════════════════════╝"
    printf '\033[0m\n'
  } >"$tty" 2>/dev/null || true
}

# Dashboard boots keep the graphical splash. Do not clear tty1 or the
# serial console with a text banner.
if [[ -e /etc/hackme/dashboard-ui ]]; then
  exit 0
fi

for t in /dev/tty1 /dev/console; do
  msg "$t"
done
