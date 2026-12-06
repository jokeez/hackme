#!/usr/bin/env bash
# Fail while a worker payout has been sitting unpaid for too long.
#
# settlement_healthcheck.sh watched this loop from the start and never looked at
# the outbox: it checks unpaid totals and sweep ETA, and a stranded row is far
# too small to move either. On 2026-12-06 the oldest pending row was 44 days
# old, 0.22632555 HMC was owed across 11 workers, and nothing had ever said so.
# Age was the signal that was missing.
#
# The stranded-intent resolver cannot clear these: once the payer's nonce has
# moved far past the intent's own slot it bails with "nonce range N..M too
# wide". They need an operator.
#
# Daily, not every five minutes, and deliberately so. A row 44 days old does not
# become newsworthy again on a five-minute timer — failing a unit that often
# would put ~288 error lines a day in the journal, and a journal drowned in a
# known error is exactly how the last silent failure stayed hidden for four
# days. systemd keeps a oneshot's failed state between runs, so one run a day
# still leaves the unit sitting in `systemctl --failed` for failed_units_watch.sh
# to page on, once.
#
# Read-only: opens each database with sqlite3 -readonly. Paying is an operator's
# job, and must not be automated — see the warning this prints.
set -euo pipefail

MAX_OUTBOX_PENDING_AGE_DAYS="${MAX_OUTBOX_PENDING_AGE_DAYS:-7}"
OUTBOX_DBS="${OUTBOX_DBS:-/opt/hackme/data/worker_settlement.db /opt/hackme/data/worker_settlement_state.db}"

if ! command -v sqlite3 >/dev/null 2>&1; then
  echo "[outbox-staleness] sqlite3 not installed — skipped"
  exit 0
fi

seen=0
bad=0
for odb in $OUTBOX_DBS; do
  [[ -f "$odb" ]] || continue
  row="$(sqlite3 -readonly "$odb" \
    "SELECT COUNT(*)||'|'||COALESCE(MAX((strftime('%s','now')-created_at)/86400),0)||'|'||COALESCE(ROUND(SUM(delta_hmc),8),0)
       FROM settle_outbox WHERE status='pending';" 2>/dev/null || echo "")"
  [[ -n "$row" ]] || continue
  seen=1
  n="${row%%|*}"; rest="${row#*|}"; age="${rest%%|*}"; amt="${rest##*|}"
  echo "[outbox-staleness] $(basename "$odb"): pending=${n} oldest=${age}d total=${amt} HMC"
  if (( n > 0 && age > MAX_OUTBOX_PENDING_AGE_DAYS )); then
    echo "[outbox-staleness] ERROR: $(basename "$odb") has a pending payout ${age} days old (limit ${MAX_OUTBOX_PENDING_AGE_DAYS})." >&2
    bad=1
  fi
done

if (( ! seen )); then
  echo "[outbox-staleness] no settlement database on this host — skipped"
  exit 0
fi

if (( bad )); then
  # Four of the fourteen rows found on 2026-12-06 had already been paid on
  # chain while still reading as pending. Check each row's own nonce slot with
  # /api/tx/by-nonce?from=<payer>&nonce=<n> before paying anything: rows can
  # share a nonce, and a blind "recover" would have double-paid ~0.58 HMC.
  echo "[outbox-staleness]        Verify each row's nonce slot via /api/tx/by-nonce before paying," >&2
  echo "[outbox-staleness]        row by row — some pending rows are already paid, and paying" >&2
  echo "[outbox-staleness]        them again is a double pay. Do not script this." >&2
  exit 7
fi

echo "[outbox-staleness] OK"
