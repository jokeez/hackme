#!/usr/bin/env bash
# Report systemd units that are in the failed state.
#
# Why this exists: hackme-hms-epoch-settle — the on-chain HMS payout mint — failed
# every ~20 minutes from 2026-12-02 to 2026-12-06 and nothing said so. Nobody
# watches `systemctl --failed` on a schedule, and the journal was drowned by an
# unrelated zram generator producing 746 of the day's 830 error lines, so the 17
# real failures were invisible in it. A unit that cannot start is the cheapest
# possible signal and it was the one being thrown away.
#
# Read-only: it inspects unit state and sends a message. It never starts, stops
# or restarts anything — deciding what to do about a failed unit is an operator's
# call, and a watchdog that restarts a failing payout service is worse than one
# that stays quiet.
#
# Telegram is optional. Without credentials the unit still exits non-zero, which
# `systemctl --failed` and the other health checks pick up.
set -euo pipefail

ENV_FILE="${FAILED_UNITS_WATCH_ENV:-/opt/hackme/.secrets/ledger_invariant.env}"
# shellcheck disable=SC1090
[[ -r "$ENV_FILE" ]] && source "$ENV_FILE"

STATE_DIR="${FAILED_UNITS_STATE_DIR:-/opt/hackme/data/failed-units-watch}"
STATE_FILE="$STATE_DIR/last_state"
UNITS_FILE="$STATE_DIR/last_units"
mkdir -p "$STATE_DIR" 2>/dev/null || true

# Units allowed to sit failed, newline- or space-separated, matched exactly.
IGNORE="${FAILED_UNITS_IGNORE:-}"

notify() {
  local text="$1"
  local token="${OPS_ALERT_TG_TOKEN:-}" chat="${OPS_ALERT_TG_CHAT:-}"
  if [[ -z "$token" || -z "$chat" ]]; then
    # Say so rather than returning quietly. Checked 2026-12-06: neither variable
    # is set on the hub, so every notify() in this repo has always been a no-op
    # and local mail does not work either — the only signal this host can give
    # is its own failed state. An operator reading "page sent" into silence is
    # how that stayed unnoticed.
    echo "[failed-units] NOTE: no OPS_ALERT_TG_TOKEN/OPS_ALERT_TG_CHAT — alert not sent:" >&2
    echo "[failed-units]       ${text}" >&2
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

mapfile -t failed < <(systemctl list-units --state=failed --no-legend --plain 2>/dev/null \
  | awk '{print $1}' | grep -v '^$' || true)

kept=()
for u in "${failed[@]}"; do
  skip=0
  for ig in $IGNORE; do
    [[ "$u" == "$ig" ]] && skip=1 && break
  done
  (( skip )) || kept+=("$u")
done

prev=""
[[ -r "$STATE_FILE" ]] && prev="$(cat "$STATE_FILE" 2>/dev/null || true)"

if (( ${#kept[@]} == 0 )); then
  echo "[failed-units] none"
  if [[ "$prev" == "bad" || "$prev" == "bad2" ]]; then
    notify "HackMe $(hostname -s): no failed systemd units left."
  fi
  echo "ok" >"$STATE_FILE" 2>/dev/null || true
  : >"$UNITS_FILE" 2>/dev/null || true
  exit 0
fi

list="$(printf '%s ' "${kept[@]}")"
echo "[failed-units] FAILED: ${list}" >&2
for u in "${kept[@]}"; do
  echo "[failed-units]   $u: $(systemctl show "$u" -p Result --value 2>/dev/null)" >&2
done

# Only page when a unit newly fails, so a unit nobody intends to fix does not
# alert hourly. Tracking the set matters: with a bare ok/bad flag, one unit left
# failed silenced the alert for every later failure, including node watchdog.
added=()
if [[ "$prev" != "bad" && "$prev" != "bad2" ]]; then
  added=("${kept[@]}")
elif [[ -r "$UNITS_FILE" ]]; then
  for u in "${kept[@]}"; do
    grep -qxF -- "$u" "$UNITS_FILE" || added+=("$u")
  done
elif [[ "$prev" == "bad2" ]]; then
  added=("${kept[@]}")
fi
# prev=bad is state from the older script, which kept no set: adopt it quietly.
if (( ${#added[@]} > 0 )); then
  notify "HackMe $(hostname -s): systemd units failed — ${list}(new: ${added[*]}). Check: systemctl --failed; journalctl -u <unit> -n 50"
fi
printf '%s\n' "${kept[@]}" >"$UNITS_FILE" 2>/dev/null || true
echo "bad2" >"$STATE_FILE" 2>/dev/null || true
exit 1
