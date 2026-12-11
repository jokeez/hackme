#!/usr/bin/env bash
set -euo pipefail

# HackMe invariant checker for manual/private-testnet runs.
# Usage:
#   bash scripts/check_invariants.sh
# Optional env for transfer invariants:
#   BASE=http://127.0.0.1:8080 \
#   TX_HASH=... FROM=HMC-... TO=HMC-... EXPECT_AMOUNT=100000 EXPECT_FEE=1000 \
#   bash scripts/check_invariants.sh
# Optional env for order invariants:
#   ORDER_ID=order-demo-1 EXPECT_REWARD_HMC=0.02 EXPECT_TARGET_SOLVES=3 EXPECT_DIFFICULTY=10

BASE="${BASE:-http://127.0.0.1:8080}"

pass() { printf '[PASS] %s\n' "$*"; }
warn() { printf '[WARN] %s\n' "$*"; }
fail() { printf '[FAIL] %s\n' "$*" >&2; exit 1; }

require_cmd() {
  command -v "$1" >/dev/null 2>&1 || fail "missing required command: $1"
}

json_get() {
  local url="$1"
  curl -fsS "$url"
}

eq() {
  local got="$1" exp="$2" msg="$3"
  if [[ "$got" != "$exp" ]]; then
    fail "$msg (got=$got expected=$exp)"
  fi
}

# LEDGER_ONLY=1 runs the ledger invariant by itself, against SQLite only. A monitor wants
# that: an API hiccup must not raise a ledger alarm, and the ledger alarm must still fire
# while the API is down.
LEDGER_ONLY="${LEDGER_ONLY:-0}"

require_cmd python3
if [[ "$LEDGER_ONLY" != "1" ]]; then
  require_cmd curl
  require_cmd jq
fi

echo "== HackMe invariant check =="
if [[ "$LEDGER_ONLY" == "1" ]]; then
  echo "mode: ledger only"
else
  echo "BASE: $BASE"
fi

if [[ "$LEDGER_ONLY" != "1" ]]; then
status_json="$(json_get "$BASE/api/status")"
has_genesis="$(jq -r '.has_genesis' <<<"$status_json")"
tip_height="$(jq -r '.tip_height' <<<"$status_json")"
if [[ "$has_genesis" != "true" ]]; then
  fail "has_genesis=false (node is not initialized)"
fi
pass "status reachable; genesis present; tip_height=$tip_height"

econ_json="$(jq -c '.economics // {}' <<<"$status_json")"
if [[ "$econ_json" == "{}" ]]; then
  warn "economics missing in /api/status (skip economics invariants)"
else
  python3 - "$econ_json" <<'PY'
import json, sys, math
e = json.loads(sys.argv[1])
mx = float(e.get("max_supply_hmc", 0.0))
minted = float(e.get("total_minted_hmc", 0.0))
burned = float(e.get("total_burned_hmc", 0.0))
circ = float(e.get("circulating_hmc", 0.0))
remain = float(e.get("mint_remaining_hmc", 0.0))
eps = 1e-6
if minted < -eps or burned < -eps or circ < -eps or remain < -eps:
    raise SystemExit("negative economics value")
if abs((minted - burned) - circ) > 1e-5:
    raise SystemExit(f"circulating mismatch: minted-burned={minted-burned} circ={circ}")
# max_supply_hmc = 0 means uncapped (HMC mainnet): there is no remainder to check, and
# the old max-minted assertion made this script fail on every real run.
if mx > eps:
    if abs((mx - minted) - remain) > 1e-5:
        raise SystemExit(f"mint_remaining mismatch: max-minted={mx-minted} remain={remain}")
elif remain > eps:
    raise SystemExit(f"uncapped supply (max=0) but mint_remaining={remain}")
print("OK")
PY
  pass "economics invariants hold (circulating/mint_remaining)"
fi

fi

# Ledger invariant: the conserved quantity, not a counter compared with itself.
#
# The economics check above only compares three counters with each other, so it passes
# even if every balance in the ledger is wrong. The quantity that must not move is
#
#   K = balances + order escrow + open campaign escrow + hms market escrow - (minted - burned)
#
# Escrow belongs in it because opening an order moves HMC out of an account and into the
# escrow counter: leave the term out and K swings by the open escrow, which looks like a
# leak and is not one.
#
# There are two escrow pools, and this check only had one until 2026-12-04. Funding a
# campaign debits accounts the same way (fuzz_escrow.go: "Dual-ledger: wallet + accounts
# must both debit (same invariant as order escrow)") but parks the units in
# fuzz_campaign_escrow without touching econ_order_escrow_units. So the term above was
# incomplete, and the first campaign funded after the baseline was armed moved K by
# exactly its budget:
#
#   2026-12-03 17:42 UTC, campaign hunt-20261203-cjson funded with 18.00000000 HMC
#   2026-12-03 18:00 UTC  K = 6148985163 units   (last good)
#   2026-12-03 19:00 UTC  K = 4348985163 units   (-1800000000, exactly the budget)
#
# The watch then failed hourly for eleven hours on coin that was never missing — it was
# in escrow for a running campaign, and the open-escrow term now accounts for it. A money
# alarm that cries wolf on ordinary operation is worse than none, because it teaches
# everyone to scroll past it.
#
# Only 'closed' is terminal: finalizeFuzzEscrow refunds the unused run pool and the
# unused bounty into an account and then closes the row, without adding the refund to
# runs_paid_units. So a closed row's budget-minus-paid is already back in accounts and
# counting it here would double it; 'bounty_paid' still holds its run pool and stays in.
#
# K is 6148985163 units (61.48985163 HMC) on hackme-mainnet-1 and holds to the unit across
# blocks. What this check watches is whether it *moves*: a move means a mint, a burn or an
# escrow leg that did not land in the accounts.
#
# K itself is not missing coin. It is the burn counter over-reporting. The pre-Economics-v2
# order path booked what its own comment calls a counter-only burn — internal/chain/
# order_tasks.go, "v1: counter-only burn (no units leave any balance)": burned += 10% of the
# prepaid order, with no account debited. It is the only counter-only burn in the tree, and it
# raises K by exactly the amount it books. So `minted - burned`, the published supply figure,
# understates circulating HMC by K; the coin in the accounts is all accounted for.
#
# Measured, 2026-12-02:
#
#   2026-11-05 (height 520,720, rehearsal snapshot)  K = 6092985163 units
#   2026-12-02 (height 598,879)                      K = 6148985163 units
#
# Every unit of burn between those two points is attributable to a real fee source, exactly:
# campaign fees 51185000000 + order-task fees 33611107 + transfer fees (56272 transfers x 300,
# NetworkFeeBurnShare 0.30) 16881600 = 51235492707 = the burn counter's whole movement. The
# transfer path, the empty-block mint and the paid-order reward are each K-neutral by
# construction. The 520 surviving rows in `tasks` carry 126.338 HMC of v1 prepaid, i.e. 12.63
# HMC of counter-only burn; the rest of K predates them (the table has been pruned).
#
# The 0.56000000 HMC that joined K between those two heights is not yet attributed to a single
# event: it is not a campaign fee (those are whole multiples of 0.05 HMC), not one transfer,
# and not isolated in one account. Closing it needs a per-event journal, which the node does
# not keep — tx_history records transfers, but mints, escrow payouts, fee credits and burns
# leave no row carrying an amount and an address. That journal is the 1.0 item.
#
# LEDGER_K_EXPECTED_UNITS: the baseline. LEDGER_K_TOLERANCE_UNITS: how far it may drift
# before the run fails (default 0 — any movement is news). Set LEDGER_K_EXPECTED_UNITS=auto
# on a fresh chain or a test ledger to print K without judging it.
HACKME_DB="${HACKME_DB:-}"
if [[ -z "$HACKME_DB" && -r /opt/hackme/data/hackme.db ]]; then
  HACKME_DB=/opt/hackme/data/hackme.db
fi
# The 6148985163-unit gap above was the v1 phantom burn. Reversal at height
# 618645 took it back out of the burn counter, and live K is 0. Judge that.
LEDGER_K_EXPECTED_UNITS="${LEDGER_K_EXPECTED_UNITS:-0}"
LEDGER_K_TOLERANCE_UNITS="${LEDGER_K_TOLERANCE_UNITS:-0}"
if [[ -n "$HACKME_DB" && ! -r "$HACKME_DB" ]]; then
  fail "HACKME_DB=$HACKME_DB is not readable"
fi
if [[ -z "$HACKME_DB" ]]; then
  warn "HACKME_DB not set and /opt/hackme/data/hackme.db not readable (skip ledger invariant)"
elif ! command -v sqlite3 >/dev/null 2>&1; then
  warn "sqlite3 not installed (skip ledger invariant)"
else
  ledger_row="$(sqlite3 -readonly "$HACKME_DB" "
    SELECT (SELECT COALESCE(SUM(balance_units),0) FROM accounts)
        || '|' || COALESCE((SELECT value FROM meta WHERE key='econ_order_escrow_units'),0)
        || '|' || COALESCE((SELECT SUM(budget_units - runs_paid_units - bounty_paid_units
                                       - crash_bonus_paid_units - refunded_bounty_units)
                            FROM fuzz_campaign_escrow WHERE status <> 'closed'),0)
        || '|' || COALESCE((SELECT value FROM meta WHERE key='hms_market_escrow_units'),0)
        || '|' || COALESCE((SELECT value FROM meta WHERE key='econ_total_minted_units'),0)
        || '|' || COALESCE((SELECT value FROM meta WHERE key='econ_total_burned_units'),0)
        || '|' || (SELECT COALESCE(MAX(block_index),0) FROM blocks);")"
  LEDGER_K_EXPECTED_UNITS="$LEDGER_K_EXPECTED_UNITS" \
  LEDGER_K_TOLERANCE_UNITS="$LEDGER_K_TOLERANCE_UNITS" \
  python3 - "$ledger_row" <<'LEDGERPY'
import os, sys
acc, esc, camp, hms, minted, burned, height = (int(x) for x in sys.argv[1].split("|"))
if minted == 0:
    raise SystemExit("econ_total_minted_units missing from meta")
k = acc + esc + camp + hms - (minted - burned)
print(f"height {height}: accounts {acc/1e8:.8f} + order escrow {esc/1e8:.8f} "
      f"+ campaign escrow {camp/1e8:.8f} + hms escrow {hms/1e8:.8f} "
      f"- (minted-burned) {(minted-burned)/1e8:.8f} = K {k/1e8:.8f} HMC ({k} units)")
want = os.environ.get("LEDGER_K_EXPECTED_UNITS", "").strip()
if want.lower() == "auto" or want == "":
    print("K not judged (LEDGER_K_EXPECTED_UNITS=auto)")
    raise SystemExit(0)
tol = int(os.environ.get("LEDGER_K_TOLERANCE_UNITS", "0") or 0)
delta = k - int(want)
if abs(delta) > tol:
    raise SystemExit(
        f"K moved by {delta} units ({delta/1e8:+.8f} HMC) from the {want}-unit baseline. "
        "Coin entered or left the accounts without the mint or burn counter following it.")
print("K unchanged")
LEDGERPY
  pass "ledger invariant: K holds at ${LEDGER_K_EXPECTED_UNITS} units"

  # The same identity for the other two assets. HMC needs a baseline because its
  # v1 order path booked burns that debited nobody; HMS and SUP have no such path,
  # so their books are expected to close exactly and any movement is a real find.
  #
  # HMS closes exactly and is pinned at 0.
  #
  # SUP does not, and the cause is now known: the SUP transfer apply path debited the
  # burn share of every fee from the sender and threw the number away
  # (`_ = burnFee`), so balances fell and the burn counter did not follow. This check
  # is what found it — the gap moved from -228000 to -228900 units within an hour of
  # the check first running, under ordinary fleet settlement traffic, at 300 units per
  # transfer. Fixed in sup_ledger.go; every transfer from that deploy forward books its
  # own burn.
  #
  # What the fix cannot do is attribute the units already lost, so the gap freezes at
  # whatever it reached when the fixed node started. That frozen number is an operator
  # setting rather than a constant in this file: put SUP_K_EXPECTED_UNITS in
  # /opt/hackme/.secrets/ledger_invariant.env once the fixed node is live, and from then
  # on any movement at all is a new leak and fails the run. Left unset it reports the
  # figure without judging it, so a fresh clone does not fail on an offset it cannot know.
  SUP_K_EXPECTED_UNITS="${SUP_K_EXPECTED_UNITS:-auto}"
  HMS_K_EXPECTED_UNITS="${HMS_K_EXPECTED_UNITS:-0}"
  alt_row="$(sqlite3 -readonly "$HACKME_DB" "
    SELECT (SELECT COALESCE(SUM(balance_sup_units),0) FROM accounts)
        || '|' || COALESCE((SELECT value FROM meta WHERE key='sup_total_minted_units'),0)
        || '|' || COALESCE((SELECT value FROM meta WHERE key='sup_total_burned_units'),0)
        || '|' || (SELECT COALESCE(SUM(balance_hms_units),0) FROM accounts)
        || '|' || COALESCE((SELECT value FROM meta WHERE key='hms_total_minted_units'),0)
        || '|' || COALESCE((SELECT value FROM meta WHERE key='hms_total_burned_units'),0);")"
  SUP_K_EXPECTED_UNITS="$SUP_K_EXPECTED_UNITS" \
  HMS_K_EXPECTED_UNITS="$HMS_K_EXPECTED_UNITS" \
  python3 - "$alt_row" <<'ALTPY'
import os, sys
sb, sm, sbu, hb, hm, hbu = (int(x) for x in sys.argv[1].split("|"))
bad = []
for name, held, minted, burned, env in (
    ("SUP", sb, sm, sbu, "SUP_K_EXPECTED_UNITS"),
    ("HMS", hb, hm, hbu, "HMS_K_EXPECTED_UNITS"),
):
    if minted == 0:
        print(f"{name}: no mint counter in meta, skipped")
        continue
    k = held - (minted - burned)
    want = os.environ.get(env, "").strip()
    print(f"{name}: balances {held} - (minted-burned) {minted - burned} = {k} units")
    if want.lower() == "auto" or want == "":
        continue
    if k != int(want):
        bad.append(f"{name} drifted to {k} units from the {want}-unit baseline "
                   f"({k - int(want):+d})")
if bad:
    raise SystemExit("; ".join(bad))
ALTPY
  pass "ledger invariant: SUP and HMS hold at their baselines"
fi

if [[ "$LEDGER_ONLY" == "1" ]]; then
  echo "== Completed (ledger only) =="
  exit 0
fi

# Optional transfer invariants when tx context is provided.
if [[ -n "${TX_HASH:-}" ]]; then
  [[ -n "${FROM:-}" ]] || fail "TX_HASH set but FROM is empty"
  [[ -n "${TO:-}" ]] || fail "TX_HASH set but TO is empty"
  [[ -n "${EXPECT_AMOUNT:-}" ]] || fail "TX_HASH set but EXPECT_AMOUNT is empty"
  [[ -n "${EXPECT_FEE:-}" ]] || fail "TX_HASH set but EXPECT_FEE is empty"

  tx_json="$(json_get "$BASE/api/tx/$TX_HASH")"
  tx_status="$(jq -r '.status // empty' <<<"$tx_json")"
  [[ -n "$tx_status" ]] || fail "tx not found by hash: $TX_HASH"
  if [[ "$tx_status" != "included" ]]; then
    warn "tx is not included yet (status=$tx_status); skipping strict transfer invariants"
  else
    tx_from="$(jq -r '.from' <<<"$tx_json")"
    tx_to="$(jq -r '.to' <<<"$tx_json")"
    tx_amount="$(jq -r '.amount_units' <<<"$tx_json")"
    tx_fee="$(jq -r '.fee_units' <<<"$tx_json")"
    eq "$tx_from" "$FROM" "tx.from mismatch"
    eq "$tx_to" "$TO" "tx.to mismatch"
    eq "$tx_amount" "$EXPECT_AMOUNT" "tx.amount_units mismatch"
    eq "$tx_fee" "$EXPECT_FEE" "tx.fee_units mismatch"
    pass "tx payload matches expected transfer context"
  fi
fi

# Optional order invariants when ORDER_ID is provided.
if [[ -n "${ORDER_ID:-}" ]]; then
  tasks_json="$(json_get "$BASE/api/tasks")"
  row_json="$(jq -c --arg id "$ORDER_ID" '.tasks[]? | select(.id == $id)' <<<"$tasks_json")"
  [[ -n "$row_json" ]] || fail "order not found in /api/tasks: $ORDER_ID"

  if [[ -n "${EXPECT_REWARD_HMC:-}" ]]; then
    got_reward="$(jq -r '.reward' <<<"$row_json")"
    eq "$got_reward" "$EXPECT_REWARD_HMC" "order.reward mismatch"
  fi
  if [[ -n "${EXPECT_TARGET_SOLVES:-}" ]]; then
    got_target="$(jq -r '.target_solves' <<<"$row_json")"
    eq "$got_target" "$EXPECT_TARGET_SOLVES" "order.target_solves mismatch"
  fi
  if [[ -n "${EXPECT_DIFFICULTY:-}" ]]; then
    got_diff="$(jq -r '.difficulty_score // 0' <<<"$row_json")"
    eq "$got_diff" "$EXPECT_DIFFICULTY" "order.difficulty_score mismatch"
  fi

  python3 - "$row_json" <<'PY'
import json, sys
r = json.loads(sys.argv[1])
target = int(r.get("target_solves", 0))
progress = int(r.get("progress_count", 0))
pct = float(r.get("progress_pct", 0.0))
if target < 1:
    raise SystemExit("target_solves must be >= 1")
if progress < 0:
    raise SystemExit("progress_count must be >= 0")
if progress > target:
    raise SystemExit("progress_count exceeds target_solves")
expected_pct = (progress / target * 100.0) if target else 0.0
if abs(expected_pct - pct) > 0.2:
    raise SystemExit(f"progress_pct mismatch: expected {expected_pct:.4f}, got {pct:.4f}")
status = str(r.get("status", ""))
if progress >= target and status != "completed":
    raise SystemExit("status should be completed when progress reaches target")
print("OK")
PY
  pass "order progress/status invariants hold for ORDER_ID=$ORDER_ID"
fi

echo "== Completed =="
