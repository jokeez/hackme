#!/usr/bin/env bash
# Fullscreen local dashboard for HackMe OS.
set -uo pipefail

GATE="/opt/hackme/scripts/release/iso/hackme-os-kiosk-gate.py"
SHELL_BIN="/opt/hackme/scripts/release/iso/hackme-os-shell.py"
mkdir -p /opt/hackme/os-ui /run/hackme-os /var/log/hackme
exec >>/var/log/hackme/kiosk.log 2>&1
echo "[hackme-os-kiosk] start $(date -u +%Y-%m-%dT%H:%M:%SZ)"
[[ -w /dev/ttyS0 ]] && echo "[hackme-os] kiosk start" >/dev/ttyS0 || true

if [[ -x /usr/bin/xsetroot ]]; then
  xsetroot -solid "#030306" || true
fi
if [[ -x /usr/bin/xset ]]; then
  xset s off -dpms || true
fi
chvt 7 2>/dev/null || true

umask 077
python3 -c 'import secrets; print(secrets.token_hex(16))' > /run/hackme-os/gate.token
chmod 600 /run/hackme-os/gate.token
python3 "$GATE" &
gate_pid=$!
cleanup() {
  kill "$gate_pid" 2>/dev/null || true
}
trap cleanup EXIT

for _ in $(seq 1 40); do
  if curl -fsS --max-time 1 http://127.0.0.1:18090/health >/dev/null 2>&1; then
    break
  fi
  sleep 0.25
done

url="http://127.0.0.1:18090/?k=$(tr -d '\r\n' </run/hackme-os/gate.token)"
if [[ -f "$SHELL_BIN" ]] && python3 -c 'import gi; gi.require_version("Gtk","3.0"); gi.require_version("WebKit2","4.1")' >/dev/null 2>&1; then
  python3 "$SHELL_BIN" "$url" &
  shell_pid=$!
  shown=0
  for _ in $(seq 1 80); do
    if ! kill -0 "$shell_pid" 2>/dev/null; then
      echo "[hackme-os-kiosk] shell exited before a window appeared" >&2
      break
    fi
    if [[ -f /run/hackme-os/ui-ready ]] || { command -v xwininfo >/dev/null 2>&1 && xwininfo -root -tree 2>/dev/null | grep -qi 'HackMe'; }; then
      shown=1
      break
    fi
    sleep 0.25
  done
  if [[ "$shown" == 1 ]]; then
    touch /run/hackme-os/ui-ready
    [[ -w /dev/ttyS0 ]] && echo "[hackme-os] kiosk ui ready" >/dev/ttyS0 || true
    dash_code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 2 http://127.0.0.1:8080/ || true)"
    gate_code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 2 http://127.0.0.1:18090/health || true)"
    [[ -w /dev/ttyS0 ]] && echo "[hackme-os] dashboard http ${dash_code:-000} gate ${gate_code:-000}" >/dev/ttyS0 || true
    if pgrep -x firefox >/dev/null 2>&1 || pgrep -f /opt/firefox >/dev/null 2>&1; then
      [[ -w /dev/ttyS0 ]] && echo "[hackme-os] firefox process present" >/dev/ttyS0 || true
    else
      [[ -w /dev/ttyS0 ]] && echo "[hackme-os] firefox absent" >/dev/ttyS0 || true
    fi
    for _ in $(seq 1 30); do
      [[ -f /var/lib/hackme/miner.env ]] && break
      sleep 1
    done
    if grep -q '^HACKME_MINER_ADDRESS_FORM=long$' /var/lib/hackme/miner.env 2>/dev/null; then
      [[ -w /dev/ttyS0 ]] && echo "[hackme-os] payout form long" >/dev/ttyS0 || true
    elif [[ -f /var/lib/hackme/miner.env ]]; then
      [[ -w /dev/ttyS0 ]] && echo "[hackme-os] payout form short" >/dev/ttyS0 || true
    fi
    if command -v plymouth >/dev/null 2>&1; then
      plymouth quit >/dev/null 2>&1 || true
    fi
  fi
  wait "$shell_pid"
  exit $?
fi
echo "[hackme-os-kiosk] HackMe shell is not available" >&2
exit 1
