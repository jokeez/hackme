#!/usr/bin/env bash
# Guard on the pool's fuzz lane, which went down for nine hours on 2026-12-03
# without anything noticing.
#
# What happened: coordinator_fuzz.db developed real b-tree corruption confined to
# fuzz_work_items and its four indexes. Every scan of that table returned
# SQLITE_CORRUPT, so the coordinator could not see a single pending shard. PoH
# mining was unaffected and kept producing blocks, every HTTP health check stayed
# green, and the only outward sign was a Hunt campaign sitting at 0 of 1200 runs
# with 18 HMC escrowed against it. Nothing alarmed, because nothing was watching
# the lane itself.
#
# Three checks, because the failure had three visible faces and a check on only
# one of them would have missed it:
#
#   1. the fuzz database passes an integrity check
#   2. fuzz_work_items can actually be scanned (the corrupt table answered some
#      index-only queries while failing every full scan, so "the service is up"
#      proved nothing)
#   3. work is moving: a running campaign with no pending and no leased shards is
#      a stalled lane, whatever the service reports
#
# Read-only against the databases; opens them with sqlite3 -readonly.
set -euo pipefail

ENV_FILE="${FUZZ_WATCH_ENV:-/opt/hackme/.secrets/ledger_invariant.env}"
# shellcheck disable=SC1090
[[ -r "$ENV_FILE" ]] && source "$ENV_FILE"

REPO="${HACKME_REPO:-/opt/hackme}"
FUZZ_DB="${HACKME_FUZZ_DB:-$REPO/data/coordinator_fuzz.db}"
CHAIN_DB="${HACKME_DB:-$REPO/data/hackme.db}"
# A lane with work queued but nothing finishing is still broken; allow a grace
# window so an ordinary quiet minute between shards is not an incident.
STALL_GRACE_SEC="${FUZZ_STALL_GRACE_SEC:-3600}"

STATE_DIR="${FUZZ_WATCH_STATE_DIR:-$REPO/data/fuzz-lane-watch}"
STATE_FILE="$STATE_DIR/last_state"
mkdir -p "$STATE_DIR" 2>/dev/null || true

notify() {
  local text="$1"
  local token="${OPS_ALERT_TG_TOKEN:-}" chat="${OPS_ALERT_TG_CHAT:-}"
  [[ -z "$token" || -z "$chat" ]] && return 0
  # The URL carries the bot token, so it must not go in argv: any local user
  # running `ps` while the request is open would read it. curl takes the URL from
  # a config file on stdin instead, the same way fuzzweek_set_telegram.sh does.
  # This stopped being theoretical on 2026-12-06, when a real token was finally
  # set here.
  printf 'url = "https://api.telegram.org/bot%s/sendMessage"\n' "$token" \
    | curl -fsS -m 20 -o /dev/null --config - \
        --form-string "chat_id=${chat}" \
        --form-string "text=${text}" >/dev/null 2>&1 || true
}

problems=()
note() { problems+=("$1"); }

if [[ ! -r "$FUZZ_DB" ]]; then
  note "fuzz db not readable: $FUZZ_DB"
else
  # 1. Integrity. quick_check is the cheap form; it still reports the
  #    btreeInitPage failures that this incident produced.
  chk="$(timeout 300 sqlite3 -readonly "file:${FUZZ_DB}?mode=ro" 'PRAGMA quick_check(10);' 2>&1 | head -5 || true)"
  if [[ "$chk" != "ok" ]]; then
    note "integrity check on $(basename "$FUZZ_DB") did not return ok: ${chk//$'\n'/ | }"
  fi

  # 2. The work table must be scannable. This is the check that would have
  #    caught the incident first: the table answered nothing and the service
  #    reported itself healthy.
  if ! scan="$(timeout 120 sqlite3 -readonly "file:${FUZZ_DB}?mode=ro" \
        'SELECT COALESCE(SUM(status='"'"'pending'"'"'),0), COALESCE(SUM(status='"'"'leased'"'"'),0), COUNT(*) FROM fuzz_work_items;' 2>&1)"; then
    note "fuzz_work_items cannot be scanned: ${scan//$'\n'/ | }"
    scan=""
  elif [[ "$scan" == *"malformed"* || "$scan" == *"Error"* ]]; then
    note "fuzz_work_items scan returned an error: ${scan//$'\n'/ | }"
    scan=""
  fi

  # 3. A running campaign with nothing queued and nothing leased is a stalled
  #    lane. The campaign state lives on the node, the shards on the coordinator.
  if [[ -n "$scan" && -r "$CHAIN_DB" ]]; then
    pending="${scan%%|*}"
    rest="${scan#*|}"
    leased="${rest%%|*}"
    running="$(timeout 60 sqlite3 -readonly "file:${CHAIN_DB}?mode=ro" \
      "SELECT COUNT(*) FROM fuzz_campaigns WHERE status='running' AND started_at < strftime('%s','now') - ${STALL_GRACE_SEC};" 2>/dev/null || echo 0)"
    if [[ "${running:-0}" -gt 0 && "${pending:-0}" -eq 0 && "${leased:-0}" -eq 0 ]]; then
      note "${running} campaign(s) running for over ${STALL_GRACE_SEC}s with no pending and no leased shards: the lane is not dispatching"
    fi
  fi
fi

prev="$(cat "$STATE_FILE" 2>/dev/null || echo ok)"

if [[ "${#problems[@]}" -eq 0 ]]; then
  echo "fuzz-lane: OK — ${scan:-no work table reading} (pending|leased|total)"
  if [[ "$prev" != "ok" ]]; then
    notify "HackMe fuzz lane: recovered. ${scan:-}"
    printf 'ok\n' >"$STATE_FILE" 2>/dev/null || true
  fi
  exit 0
fi

echo "fuzz-lane: FAILED" >&2
for p in "${problems[@]}"; do echo "  - $p" >&2; done
if [[ "$prev" != "bad" ]]; then
  notify "HackMe fuzz lane FAILED on $(hostname -s). ${problems[0]} — Check: journalctl -u hackme-fuzz-lane -n 50"
  printf 'bad\n' >"$STATE_FILE" 2>/dev/null || true
fi
exit 1
