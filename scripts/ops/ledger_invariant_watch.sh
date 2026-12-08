#!/usr/bin/env bash
# Hourly guard on the one quantity a coin cannot afford to have drift:
#
#   K = balances + order escrow + open campaign escrow + hms market escrow - (minted - burned)
#
# K is constant on a healthy ledger — every mint and every burn is matched in the accounts,
# and opening an order only moves HMC between an account and the escrow counter. If K moves,
# coin entered or left the accounts without the supply counters following, and that is worth
# knowing within the hour rather than at the next audit.
#
# Read-only: it opens the node DB with sqlite3 -readonly and touches nothing else.
#
# Baseline: LEDGER_K_EXPECTED_UNITS in the env file below (6148985163 units = 61.48985163 HMC
# on hackme-mainnet-1 as of 2026-12-02). Almost all of it is explained: the pre-Economics-v2
# order path booked counter-only burns that debited no balance, so the burn counter
# over-reports by exactly that sum. 0.56 HMC of it is still unattributed to single events and
# needs the per-event journal. When that is closed and corrected, update the baseline here in
# the same change that corrects it.
#
# K counts both escrow pools. Campaign escrow was missing from the formula until 2026-12-04,
# which made funding an 18 HMC campaign read as 18 HMC vanishing and failed this check hourly
# for eleven hours over money that was never missing.
#
# Telegram is optional. Without credentials the unit still fails, which `systemctl --failed`
# and the existing health checks pick up.
set -euo pipefail

ENV_FILE="${LEDGER_WATCH_ENV:-/opt/hackme/.secrets/ledger_invariant.env}"
# shellcheck disable=SC1090
[[ -r "$ENV_FILE" ]] && source "$ENV_FILE"

REPO="${HACKME_REPO:-/opt/hackme}"
export HACKME_DB="${HACKME_DB:-$REPO/data/hackme.db}"
export LEDGER_ONLY=1
export LEDGER_K_EXPECTED_UNITS="${LEDGER_K_EXPECTED_UNITS:-6148985163}"
export LEDGER_K_TOLERANCE_UNITS="${LEDGER_K_TOLERANCE_UNITS:-0}"

STATE_DIR="${LEDGER_WATCH_STATE_DIR:-/opt/hackme/data/ledger-watch}"
STATE_FILE="$STATE_DIR/last_state"
mkdir -p "$STATE_DIR" 2>/dev/null || true

notify() {
  local text="$1"
  local token="${OPS_ALERT_TG_TOKEN:-}" chat="${OPS_ALERT_TG_CHAT:-}"
  if [[ -z "$token" || -z "$chat" ]]; then
    # Neither is set on the hub (checked 2026-12-06), so this guard has never
    # actually paged anyone. Log the message instead of dropping it silently.
    echo "[ledger-watch] NOTE: no OPS_ALERT_TG_TOKEN/OPS_ALERT_TG_CHAT — alert not sent:" >&2
    echo "[ledger-watch]       ${text}" >&2
    return 0
  fi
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

out="$(bash "$REPO/scripts/check_invariants.sh" 2>&1)" && rc=0 || rc=$?
kline="$(grep -o 'K [-0-9.]* HMC ([-0-9]* units)' <<<"$out" | tail -1)"

# A silent pass is the one answer this must never give. An older check_invariants.sh —
# a deploy from a branch without the ledger section, say — ignores LEDGER_ONLY, reports
# nothing about K and exits 0. Treat "no K line" as a failure of the check itself.
if [[ -z "$kline" ]]; then
  kline="K not reported"
  rc=1
  out="$out
check_invariants.sh reported no K line: the ledger invariant did not run (stale copy at $REPO/scripts/check_invariants.sh?)"
fi

prev="$(cat "$STATE_FILE" 2>/dev/null || echo ok)"
if [[ "$rc" -eq 0 ]]; then
  echo "ledger-invariant: OK — $kline"
  if [[ "$prev" != "ok" ]]; then
    notify "HackMe ledger: K is back to the baseline. $kline"
    printf 'ok\n' >"$STATE_FILE" 2>/dev/null || true
  fi
  exit 0
fi

# One message per incident, not one per hour.
echo "ledger-invariant: FAILED" >&2
printf '%s\n' "$out" >&2
if [[ "$prev" != "bad" ]]; then
  notify "HackMe ledger invariant FAILED on $(hostname -s). $kline — coin moved without the mint or burn counter following it. Check: journalctl -u hackme-ledger-invariant -n 50"
  printf 'bad\n' >"$STATE_FILE" 2>/dev/null || true
fi
exit 1
