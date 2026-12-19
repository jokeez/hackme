#!/usr/bin/env bash
# Live pool coordinator→campaign E2E with a long Owner-Ref.
# Funds the distinct long on-chain account, confirms with the long form,
# waits for coordinator pickup, cancels, and checks the prepaid refund.
# A prefix-only long Owner-Ref must be refused. Short and long chain balances
# stay separate. Secrets are never printed.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"
STAMP="$(date -u +%Y%m%dT%H%M%SZ)"
OUT="${OUT:-/tmp/hackme-pool-long-e2e-$STAMP}"
mkdir -p "$OUT" && chmod 700 "$OUT"
HUB="${HACKME_ORDERS_HUB_URL:-https://hackme.tech}"
BASE="${HACKME_CHAIN_BASE:-https://hackme.tech}"
PUB_FILE="${HACKME_ORDERS_PUBLISH_TOKEN_FILE:-$ROOT/.secrets/hackme_coordinator_orders_publish_token}"
TREASURY_SEED="${TREASURY_FUND_SEED_HEX:-$ROOT/.secrets/hackme_treasury_ed25519_seed.hex}"
TREASURY=HMC-719006d93916ad52
DEVFEE=HMC-719006d93916ad52
FUND_HMC="${FUND_HMC:-15}"
BUDGET_HMC="${BUDGET_HMC:-1}"
WAIT_RUNS_SEC="${WAIT_RUNS_SEC:-240}"

log() { echo "[pool-long-e2e $(date -u +%H:%M:%S)] $*" | tee -a "$OUT/run.log"; }
die() { log "FAIL: $*"; printf '{"ok":false,"error":%s}\n' "$(printf '%s' "$*" | python3 -c 'import json,sys; print(json.dumps(sys.stdin.read()))')" >"$OUT/VERDICT.json"; exit 1; }

[[ -r "$PUB_FILE" ]] || die "publish token file missing"
[[ -r "$TREASURY_SEED" ]] || die "treasury seed missing"
unset ALLOW_SOFT_PICKUP || true

go build -o "$OUT/show_node_addr" ./tools/show_node_addr
go build -o "$OUT/sendtransfer" ./cmd/sendtransfer
go build -o "$OUT/rc20_pool_client" ./tools/rc20_pool_client

CUST="$OUT/customer"
mkdir -p "$CUST" && chmod 700 "$CUST"
python3 - <<PY
import os, secrets
p="$CUST/node_ed25519.seed"
open(p,"w").write(secrets.token_hex(32))
os.chmod(p, 0o600)
PY
mapfile -t ADDRS < <("$OUT/show_node_addr" -long "$CUST")
SHORT="${ADDRS[0]}"
LONG="${ADDRS[1]}"
[[ "$SHORT" =~ ^HMC-[0-9a-f]{16}$ ]] || die "short address missing"
[[ "$LONG" =~ ^HMC-[0-9a-f]{64}$ ]] || die "long address missing"
[[ "$LONG" != "$SHORT" ]] || die "long address collapsed to short"
log "customer_short=$SHORT"
log "customer_long=$LONG"
printf '%s\n' "$SHORT" >"$OUT/customer_short.txt"
printf '%s\n' "$LONG" >"$OUT/customer_long.txt"

addr_units() {
  curl -fsS --max-time 20 "$BASE/api/address/$1" | python3 -c 'import json,sys; print(int(json.load(sys.stdin).get("balance_units") or 0))'
}

TMP_T=$(mktemp -d) && chmod 700 "$TMP_T"
cleanup() { rm -rf "$TMP_T"; }
trap cleanup EXIT
tr -d '\r\n' <"$TREASURY_SEED" >"$TMP_T/node_ed25519.seed"
chmod 600 "$TMP_T/node_ed25519.seed"
FROM="$("$OUT/show_node_addr" "$TMP_T")"
[[ "$FROM" == "$TREASURY" ]] || die "treasury addr mismatch"

SHORT_BEFORE=$(addr_units "$SHORT")
LONG_BEFORE=$(addr_units "$LONG")
log "before short_units=$SHORT_BEFORE long_units=$LONG_BEFORE"

TOPUP=$(python3 -c "print($FUND_HMC + 0.02)")
log "treasury topup long account $TOPUP HMC"
HACKME_DATA_DIR="$TMP_T" "$OUT/sendtransfer" -base "$BASE" -to "$LONG" -amount-hmc "$TOPUP" -memo "pool_long_e2e_topup" \
  >"$OUT/topup.raw" 2>"$OUT/topup.err" || die "topup failed"
python3 -c 'import pathlib,re; t=pathlib.Path("'"$OUT/topup.raw"'").read_text(); m=re.search(r"\{.*\}",t,re.S); pathlib.Path("'"$OUT/topup.json"'").write_text(m.group(0)+"\n")' \
  || die "topup output not JSON"
TOP_TX=$(python3 -c 'import json; print(json.load(open("'"$OUT/topup.json"'")).get("tx_hash",""))')
[[ -n "$TOP_TX" ]] || die "topup missing tx_hash"
TOP_OK=0
for i in $(seq 1 90); do
  st=$(curl -fsS --max-time 20 "$BASE/api/tx/$TOP_TX" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("status",""))' 2>/dev/null || true)
  log "topup status=$st"
  if [[ "$st" == "included" || "$st" == "applied" || "$st" == "confirmed" ]]; then TOP_OK=1; break; fi
  if [[ "$st" == "rejected" || "$st" == "failed" ]]; then die "topup $st"; fi
  sleep 3
done
[[ "$TOP_OK" == "1" ]] || die "topup not included"

SHORT_AFTER_TOPUP=$(addr_units "$SHORT")
LONG_AFTER_TOPUP=$(addr_units "$LONG")
log "after topup short_units=$SHORT_AFTER_TOPUP long_units=$LONG_AFTER_TOPUP"
[[ "$SHORT_AFTER_TOPUP" == "$SHORT_BEFORE" ]] || die "long topup changed the short account balance"
[[ "$LONG_AFTER_TOPUP" -gt "$LONG_BEFORE" ]] || die "long account was not credited"

MEMO="orders_fund_v1:${LONG}"
log "customer fund DevFee from long account $FUND_HMC"
HACKME_DATA_DIR="$CUST" "$OUT/sendtransfer" -from-long -base "$BASE" -to "$DEVFEE" -amount-hmc "$FUND_HMC" -memo "$MEMO" \
  >"$OUT/fund.raw" 2>"$OUT/fund.err" || die "long fund failed ($(tail -c 400 "$OUT/fund.err" 2>/dev/null || true))"
python3 -c 'import pathlib,re; t=pathlib.Path("'"$OUT/fund.raw"'").read_text(); m=re.search(r"\{.*\}",t,re.S); pathlib.Path("'"$OUT/fund.json"'").write_text(m.group(0)+"\n")' \
  || die "fund output not JSON"
TX=$(python3 -c 'import json; print(json.load(open("'"$OUT/fund.json"'")).get("tx_hash",""))')
[[ -n "$TX" ]] || die "fund missing tx_hash"
FROM_SEEN=$(python3 -c 'import json; print(json.load(open("'"$OUT/fund.json"'")).get("from") or json.load(open("'"$OUT/fund.json"'")).get("from_address") or "")')
# Inclusion is authoritative; the send response may omit from.
FUND_OK=0
for i in $(seq 1 90); do
  st=$(curl -fsS --max-time 20 "$BASE/api/tx/$TX" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("status",""))' 2>/dev/null || true)
  log "fund status=$st"
  if [[ "$st" == "included" || "$st" == "applied" || "$st" == "confirmed" ]]; then FUND_OK=1; break; fi
  if [[ "$st" == "rejected" || "$st" == "failed" ]]; then die "fund $st"; fi
  sleep 3
done
[[ "$FUND_OK" == "1" ]] || die "fund not included"
TX_FROM=$(curl -fsS --max-time 20 "$BASE/api/tx/$TX" | python3 -c 'import json,sys; d=json.load(sys.stdin); print(d.get("from_address") or d.get("from") or (d.get("tx") or {}).get("from") or "")')
log "fund from=$TX_FROM"
[[ "$TX_FROM" == "$LONG" ]] || die "fund tx from $TX_FROM want long $LONG"

export HACKME_ORDERS_HUB_URL="$HUB"
export HACKME_POOL_ORDERS_PUBLISH_TOKEN
HACKME_POOL_ORDERS_PUBLISH_TOKEN="$(tr -d '\r\n' <"$PUB_FILE")"
export HACKME_DATA_DIR="$CUST"
export HACKME_ORDERS_OWNER_FORM=long

log "hub fund confirm with long Owner-Ref"
"$OUT/rc20_pool_client" fund-confirm --tx "$TX" --amount-hmc "$FUND_HMC" >"$OUT/fund_confirm.json" 2>"$OUT/fund_confirm.err" \
  || die "fund confirm failed ($(tail -c 300 "$OUT/fund_confirm.err" 2>/dev/null || true) $(tail -c 300 "$OUT/fund_confirm.json" 2>/dev/null || true))"
PRE_BEFORE=$(python3 -c 'import json; j=json.load(open("'"$OUT/fund_confirm.json"'")); print((j.get("funded") or {}).get("spendable_after_hmc") or j.get("spendable_hmc") or "")')
log "prepaid_after_fund=$PRE_BEFORE"

# Prefix-only long Owner-Ref must not spend this prepaid.
FLIP=0
[[ "${LONG: -1}" == "0" ]] && FLIP=1
FORGED="${LONG:0:${#LONG}-1}${FLIP}"
log "forged prefix Owner-Ref must fail"
if HACKME_ORDERS_OWNER_REF="$FORGED" "$OUT/rc20_pool_client" prepaid >"$OUT/forged.json" 2>"$OUT/forged.err"; then
  die "forged long Owner-Ref was accepted"
fi
log "forged Owner-Ref refused"

log "hub dig budget=$BUDGET_HMC with long Owner-Ref"
"$OUT/rc20_pool_client" dig --budget-hmc "$BUDGET_HMC" --title "pool-long-e2e-$STAMP" >"$OUT/dig.json" 2>"$OUT/dig.err" \
  || die "dig failed ($(tail -c 500 "$OUT/dig.err" 2>/dev/null || true) $(tail -c 500 "$OUT/dig.json" 2>/dev/null || true))"
CID=$(python3 -c 'import json; j=json.load(open("'"$OUT/dig.json"'")); print(j.get("campaign_id") or (j.get("campaign") or {}).get("id") or "")')
[[ -n "$CID" ]] || die "no campaign_id"
HUB_POOL=$(python3 -c 'import json; print(json.load(open("'"$OUT/dig.json"'")).get("hub_pool"))')
log "campaign_id=$CID hub_pool=$HUB_POOL"
REPORT_TOK=$(python3 -c 'import json; print(json.load(open("'"$OUT/dig.json"'")).get("customer_report_token") or "")')

RUNS=0
DEADLINE=$((SECONDS + WAIT_RUNS_SEC))
while (( SECONDS < DEADLINE )); do
  if [[ -n "$REPORT_TOK" ]]; then
    PROG=$(curl -fsS --max-time 12 -H "X-Hackme-Report-Token: $REPORT_TOK" \
      "${HUB}/api/fuzz/campaigns/${CID}/pulse" 2>/dev/null || true)
  else
    PROG=""
  fi
  if [[ -n "$PROG" ]]; then
    printf '%s' "$PROG" >"$OUT/progress.json"
    RUNS=$(python3 - <<'PY' "$OUT/progress.json" 2>/dev/null || echo 0
import json,sys
j=json.load(open(sys.argv[1]))
def pick(o):
  if not isinstance(o,dict): return 0
  for k in ("runs_done","runs","shards_done","progress_runs"):
    if k in o:
      try: return int(o[k] or 0)
      except Exception: return 0
  return 0
n=pick(j) or pick(j.get("campaign") or {}) or pick(j.get("progress") or {}) or pick(j.get("summary") or {})
esc=j.get("escrow") or {}
if not n: n=pick(esc)
print(n)
PY
)
  fi
  log "runs_done=$RUNS"
  (( RUNS >= 1 )) && break
  sleep 5
done
REG=$(curl -fsS --max-time 15 -H "X-Hackme-Report-Token: $REPORT_TOK" \
  "${HUB}/api/fuzz/campaigns/${CID}" 2>/dev/null || true)
printf '%s' "$REG" >"$OUT/campaign.json"
POOL_REG=$(python3 -c 'import json; d=json.load(open("'"$OUT/campaign.json"'")); print(d.get("pool_register_status") or (d.get("campaign") or {}).get("summary",{}).get("pool_register_status") or "")' 2>/dev/null || true)
log "pool_register_status=$POOL_REG hub_pool=$HUB_POOL"
if [[ "$POOL_REG" != "ok" && "$HUB_POOL" != "True" && "$HUB_POOL" != "true" ]]; then
  die "campaign was not registered on the pool coordinator"
fi

log "hub cancel with long Owner-Ref"
"$OUT/rc20_pool_client" cancel --campaign-id "$CID" >"$OUT/cancel.json" 2>"$OUT/cancel.err" \
  || die "cancel failed ($(tail -c 400 "$OUT/cancel.err" 2>/dev/null || true) $(tail -c 400 "$OUT/cancel.json" 2>/dev/null || true))"
for i in $(seq 1 40); do
  PRE_AFTER=$(python3 -c 'import json; print(json.load(open("'"$OUT/cancel.json"'")).get("spendable_hmc",""))')
  ESC_STATUS=$(python3 -c 'import json; print((json.load(open("'"$OUT/cancel.json"'")).get("escrow") or {}).get("status",""))')
  log "prepaid_after_cancel=$PRE_AFTER escrow=$ESC_STATUS"
  [[ "$ESC_STATUS" == "closed" ]] && break
  sleep 3
  "$OUT/rc20_pool_client" cancel --campaign-id "$CID" >"$OUT/cancel.json" 2>"$OUT/cancel.err" \
    || die "cancel retry failed"
done
[[ "$ESC_STATUS" == "closed" ]] || die "escrow still $ESC_STATUS after cancel"

# Same key, short Owner-Ref, must see the same prepaid ledger — not a second balance.
PRE_SHORT=$(HACKME_ORDERS_OWNER_FORM=short "$OUT/rc20_pool_client" prepaid | python3 -c 'import json,sys; print(json.load(sys.stdin).get("spendable_hmc",""))')
PRE_LONG=$("$OUT/rc20_pool_client" prepaid | python3 -c 'import json,sys; print(json.load(sys.stdin).get("spendable_hmc",""))')
log "prepaid short_form=$PRE_SHORT long_form=$PRE_LONG"
python3 -c "import sys; a=float('$PRE_SHORT' or 0); b=float('$PRE_LONG' or 0); sys.exit(0 if abs(a-b)<1e-9 else 1)" \
  || die "short and long Owner-Ref saw different prepaid balances"

SHORT_END=$(addr_units "$SHORT")
[[ "$SHORT_END" == "$SHORT_BEFORE" ]] || die "short on-chain balance changed during long campaign path"

python3 - <<PY >"$OUT/VERDICT.json"
import json
v={
  "ok": True,
  "stamp": "$STAMP",
  "owner_short": "$SHORT",
  "owner_long": "$LONG",
  "fund_tx": "$TX",
  "campaign_id": "$CID",
  "runs_done": int("$RUNS" or 0),
  "prepaid_after_fund": "$PRE_BEFORE",
  "prepaid_after_cancel": "$PRE_AFTER",
  "escrow_status": "$ESC_STATUS",
  "pickup": int("$RUNS" or 0) >= 1,
  "hub_pool": True,
  "path": "treasury->long account->DevFee fund->long Owner-Ref confirm->coordinator dig->cancel",
  "forged_long_refused": True,
  "short_balance_unchanged": True,
}
try:
  before=float("$PRE_BEFORE" or 0)
  after=float("$PRE_AFTER" or 0)
  budget=float("$BUDGET_HMC")
  v["refund_ok"]= after + 1e-6 >= (before - budget) and "$ESC_STATUS"=="closed"
except Exception as e:
  v["refund_ok"]=False
  v["refund_err"]=str(e)
print(json.dumps(v, indent=2))
PY
cat "$OUT/VERDICT.json"
python3 - <<PY
import importlib.util, json, pathlib, sys
v=json.load(open("$OUT/VERDICT.json"))
if not v.get("refund_ok"):
  print("FAIL: refund/escrow not closed", flush=True); sys.exit(2)
spec=importlib.util.spec_from_file_location(
  "soft_pickup_gate", pathlib.Path("$ROOT")/"scripts/tests/lib/soft_pickup_gate.py")
mod=importlib.util.module_from_spec(spec); spec.loader.exec_module(mod)
mod.exit_on_missing_pickup(bool(v.get("pickup")), "miner pickup")
print("PASS pool coordinator long-address path", flush=True)
PY
chmod +x "$ROOT/scripts/tests/pool_coordinator_long_address_e2e.sh"
