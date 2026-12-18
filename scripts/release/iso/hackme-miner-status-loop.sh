#!/usr/bin/env bash
# Refresh status on tty1 without grabbing the controlling terminal (avoids black screen).
set -uo pipefail

STATUS="/opt/hackme/scripts/release/iso/hackme-miner-status.sh"
TTY="/dev/tty1"

# Dashboard boots stay on the graphical session. The tty status loop is
# only for the text-console fallback image path.
if [[ -e /etc/hackme/dashboard-ui ]] && ! grep -q 'hackme.console=1' /proc/cmdline 2>/dev/null; then
  exit 0
fi

# Wait for getty / boot banner before first paint.
for _ in $(seq 1 30); do
  [[ -w "$TTY" ]] && break
  sleep 1
done

while true; do
  if [[ -x "$STATUS" && -w "$TTY" ]]; then
    {
      printf '\033[H\033[2J'
      bash "$STATUS" 2>&1 || echo "[hackme-os] status script error"
      echo ""
      echo "— refresh in 30s · Alt+F2 tty2 · login root / hackme —"
    } >"$TTY" 2>/dev/null || true
  fi
  sleep 30
done
