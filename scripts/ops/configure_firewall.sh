#!/usr/bin/env bash
# Host firewall for the pool VPS: default-deny inbound, with only the ports the
# pool actually serves.
#
# Before 2026-12-06 the host ran with no firewall at all and twelve ports open,
# seven of them a mail stack (exim 25/465/587, dovecot 110/143/993/995) that the
# pool does not use. Checked before closing them:
#
#   - hackme.tech has no MX record, and neither does the VPS hostname
#   - 0 of the 503 messages in a week of exim logs came from a remote host;
#     every one was locally generated cron output, which uses local delivery
#     and needs no listening socket
#   - 30 days of dovecot logs contain no successful login by a real user — only
#     anonymous attempts, i.e. the brute force the open ports were attracting
#
# Outbound stays unrestricted: alerts, OpenTimestamps and upstream clones need it.
#
# READ THIS BEFORE RUNNING IT ANYWHERE: 18083 is the pool-direct coordinator and
# the fleet's lifeline — it had 37 established miner connections when this was
# first applied. Removing it from the list takes the pool offline.
#
#   NODE_SSH=hackme-vps bash scripts/ops/configure_firewall.sh
#   DRY_RUN=1 NODE_SSH=hackme-vps bash scripts/ops/configure_firewall.sh
set -euo pipefail

NODE_SSH="${NODE_SSH:-}"
DRY_RUN="${DRY_RUN:-0}"
ROLLBACK_MIN="${ROLLBACK_MIN:-10}"

# 22 ssh · 80/443 nginx (site + Let's Encrypt) · 18083 pool-direct coordinator
# (cleartext, the fleet default) · 18443 its TLS listener.
ALLOW_TCP="${ALLOW_TCP:-22 80 443 18083 18443}"

_sh() {
  if [[ -n "$NODE_SSH" ]]; then
    ssh -o BatchMode=yes -o ConnectTimeout=20 "$NODE_SSH" "$1"
  else
    bash -c "$1"
  fi
}

if [[ "$DRY_RUN" == "1" ]]; then
  echo "[firewall] DRY_RUN — would allow: ${ALLOW_TCP}"
  _sh 'sudo ufw status verbose 2>/dev/null | head -20' || true
  exit 0
fi

# A default-deny rule set applied over SSH can lock the operator out of the host
# it is being applied to. Disable the firewall unconditionally in ROLLBACK_MIN
# minutes; cancel it once access is confirmed.
echo "[firewall] arming rollback: ufw disable in ${ROLLBACK_MIN}m"
_sh "sudo systemd-run --unit=ufw-rollback --on-active=${ROLLBACK_MIN}min /usr/sbin/ufw --force disable" >/dev/null

echo "[firewall] staging rules"
_sh "sudo ufw --force reset >/dev/null && sudo ufw default deny incoming >/dev/null && sudo ufw default allow outgoing >/dev/null"
for p in $ALLOW_TCP; do
  _sh "sudo ufw allow ${p}/tcp >/dev/null"
  echo "[firewall]   allow ${p}/tcp"
done

echo "[firewall] enabling"
_sh "sudo ufw --force enable" | tail -1

# `ufw enable` prints "enabled on system startup" but does not necessarily
# enable the systemd unit: on this host ufw.service was still `disabled` after
# it, so the rules would not have come back after a reboot. A firewall that
# survives only until the next restart is worse than none, because it is
# believed.
_sh 'sudo systemctl enable ufw >/dev/null 2>&1' || true
echo "[firewall] boot persistence: $(_sh 'systemctl is-enabled ufw 2>&1' | tr -d '\r')"

echo "[firewall] verifying access before cancelling rollback"
if ! _sh 'echo ok' >/dev/null 2>&1; then
  echo "[firewall] ERROR: lost access — rollback will disable ufw in ${ROLLBACK_MIN}m" >&2
  exit 1
fi
_sh 'sudo systemctl stop ufw-rollback.timer 2>/dev/null; sudo systemctl reset-failed ufw-rollback.service 2>/dev/null' || true
echo "[firewall] rollback cancelled"

_sh 'sudo ufw status verbose 2>/dev/null | head -16'

# Do not test reachability with a TCP connect from outside: this provider answers
# the handshake for EVERY port, so a closed port reads as open and a scan proves
# nothing. Check that a filtered port returns no data instead.
cat <<'NOTE'
[firewall] note: the provider runs a SYN proxy — a TCP connect succeeds on any
[firewall] port, including ones nothing listens on. Verify by data, not by
[firewall] handshake: a filtered port stays silent, 443 returns a TLS record.
NOTE
