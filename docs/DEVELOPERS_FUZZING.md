# Developers & fuzzing orders (localhost model)

## Summary

| Need | Where |
|------|--------|
| Pay for useful-PoW orders | **Local node** `http://127.0.0.1:8080/#orders` + developer or admin token |
| Create a paid Dig/Hunt campaign | Live hub Dig/Hunt create requires `Idempotency-Key` or a client-stable campaign id. Published 0.1.1 dashboard/CLI/proxy omit that header. The current hub UI is the live hub dashboard and catalog Hunt. A developer token opens orders, not campaign create. |
| Wallet / escrow | **Local node** `#wallet` (your `hackme.db`) |
| Automation | **hackme-fuzzing CLI** → `--base http://127.0.0.1:8080` only (wizard **blocks** hackme.tech) |
| Watch network | [fuzzing-console.html](https://hackme.tech/fuzzing-console.html) (read-only) |
| Product guide | [fuzz-guide.html](https://hackme.tech/fuzz-guide.html) · [FUZZ_PRODUCT_GUIDE.md](FUZZ_PRODUCT_GUIDE.md) |
| Hunt (coverage-guided ASAN) | [HUNT_COVERAGE_ENGINES.md](HUNT_COVERAGE_ENGINES.md) · [HUNT_ECONOMICS.md](HUNT_ECONOMICS.md) · CLI `hackme-fuzzing hunt` · [API.md](API.md)#hunt-campaigns-phase-2 |
| Downloads | [downloads.html#local-node](https://hackme.tech/downloads.html#local-node) |

There is **no** order-creation UI on hackme.tech (removed `/pool/developer`).

---

## Quick start

1. Published 0.1.1 can still install a local `hackme-node` on `http://127.0.0.1:8080`. Installing published 0.1.1 and pressing Start / `hunt create` is not the live pool Dig/Hunt customer path. A later allowed installer channel is not shipped here.
2. Ensure **local spendable HMC** (`GET /api/wallet` → `balance_orders_spendable_hmc`). On-chain display alone is not enough for escrow. Fresh installs get a local wallet via genesis; follower desktops must fund the local wallet row.
3. Open dashboard → **Developer token** → **Issue**, or (when `HACKME_INTEGRATOR_SELF_REGISTER=1`):

```bash
hackme-fuzzing register --base http://127.0.0.1:8080 --save
```

4. **Recommended (B2B final):**

```bash
export HACKME_ADMIN_TOKEN=…   # paid Dig/Hunt create requires the local admin token
# Windows Orders: the CLI does not read .env.orders.windows unless HACKME_ORDERS_ENV_FILE points at it.
hackme-fuzzing wizard --pack secrets --package audit --title "Secrets scan"
hackme-fuzzing wizard --pack filter_utf8 --package audit --title "FluxTap-class filter preflight"
hackme-fuzzing wizard --wasm ./guard.wasm --package deep --public-proof
```

5. Wizard prints `report_url`, `gate_url`, `pulse_url` on **your node** (`http://127.0.0.1:8080/...`), plus one-time `customer_report_token`. Override host only with `HACKME_PUBLIC_REPORT_BASE` if you mirror reports.
6. Pool miners pick up `pool_distributed` campaigns; hybrid rigs run fuzz in PoH backpressure windows.

### Hunt (separate from Dig wizard)

```bash
export HACKME_ADMIN_TOKEN=…
hackme-fuzzing hunt packages
hackme-fuzzing hunt create --package hunt_lite --target jsmn
# Inventory Hunt is a local-lab path: hunt inventory --path ./my-repo
# then template / build / create with --pool=false — see HUNT_ECONOMICS.md
# The minting hub itself, and a product Orders node that forwards to it,
# reject a customer inventory path, repo.path, and git_url for Lite/Standard/Heavy.
# Compiled one-shot attach is not a Start path. Catalog Hunt remains the pool Start path.
```

Hunt uses **50/50** escrow (Dig smoke 20/80 · Dig Deep 40/60). Hunt engines are Linux-only. Packages: Lite ~20 HMC · Standard ~60 · Heavy ~150. Live hub walls stay Lite 300s/96, Standard 360s/288, Heavy 600s/384. Fleet engine: **libFuzzer** (default) · **AFL++** Deep when AFL present · byte fallback **OFF**. Pool workers do not run `hunt_diff`. The minting hub itself, and a product Orders node that forwards to it, reject a customer inventory path, `repo.path`, and `git_url` for Lite/Standard/Heavy. Hub rejects a customer `repo.path` and `inventory.path` for Lite/Standard/Heavy. Compiled one-shot attach is not a Start path. Catalog Hunt remains the pool Start path. Unused escrow refunds to Orders prepaid. CLEAN is not a CVE proof. MSAN is triage-only and pool MSAN is off.

```bash
# Hunt engines on the worker/node (no AFL git clone)
bash scripts/ops/install_hunt_engines.sh --desktop
```

---

## Packages

### Dig (WASM · `wizard`)

| Package | HMC | Runs | exec/unit | Pool |
|---------|-----|------|-----------|------|
| **scan** | ~1 | 64 | 1 | local |
| **audit** | ~5 | 256 | 64 | yes |
| **deep** | ~40 · **40/60** | 2048 | 512 local · **hub cap 256** (`HACKME_POOL_EXEC_PER_UNIT_CAP`) | yes |

**Packs:** `secrets` · `script_bounds` · `filter_utf8` · `parser_expat` — `hackme-fuzzing packs`  
Dig stays WASM + hygiene prove; `HACKME_POOL_SEED_FROM_RESEARCH` default **OFF**.

### Hunt (coverage-guided ASAN · `hunt` CLI)

| Package | HMC | Engine (default) | Escrow |
|---------|-----|------------------|--------|
| **hunt_lite** | ~20 | libFuzzer fleet wall | 50/50 |
| **hunt_standard** | ~60 | libFuzzer fleet wall | 50/50 |
| **hunt_heavy** | ~150 | AFL++ when present · else LF | 50/50 |

Pay: coordinator-proven **showmap edges** and/or **ASAN crash** = full PayRun; CLEAN without delta = floor. Not better than OSS-Fuzz. Full economics: [HUNT_ECONOMICS.md](HUNT_ECONOMICS.md) · engines: [HUNT_COVERAGE_ENGINES.md](HUNT_COVERAGE_ENGINES.md).

---

## Coverage (do not oversell)

- **Dig `wasm_edge_bitmap`** on instrumented detector packs — 256-byte bitmap at WASM memory offset **8192** for guided scheduling. **Not** AFL/libFuzzer edge coverage; Dig does not run AFL/LF.
- **Hunt pay edges** come from coordinator **`afl-showmap`** on proven seeds — worker `edges_touched` is untrusted for Hunt pay.
- **`input_fingerprint`** on Dig parser packs; `parser_expat` adds native ASAN repro on pinned upstream.

---

## Auth

| Token | Scope |
|-------|--------|
| **Developer** | `GET/POST /api/tasks` on the node that issued it |
| **Admin** | Full node incl. `from_code`, fuzz campaigns, `POST /api/security-audit` |

```bash
export HACKME_FUZZING_BASE=http://127.0.0.1:8080
hackme-fuzzing register --save
hackme-fuzzing build -lang rust -source check.rs -out ./fuzzing-out
hackme-fuzzing create ./fuzzing-out/my-order.manifest.json

# CI gate (primary deliverable):
curl -sS -H "X-Hackme-Report-Token: $TOKEN" \
  "http://127.0.0.1:8080/api/fuzz/campaigns/$CAMPAIGN_ID/gate?max_critical=0&max_high=0"

hackme-fuzzing status --campaign "$CAMPAIGN_ID" --report-token "$TOKEN"
```

Classic manifest path remains for integrators; **wizard + packs** is the supported product layer.

---

## Public site limits (by design)

- `POST /api/tasks` on hackme.tech — only with developer token (integrator testing); **customers use localhost**.
- `POST /api/tasks/from_code` — **403** on hackme.tech.
- `/api/fuzz/*` admin — **403** on hub; report paths gated by report token.
- Unauthenticated `POST /api/ci/dig`, `/api/ci/hunt`, and `/api/ci/hunt/baseline` on the live hub return **401**. GET on those CI paths is nginx **403**.
- Public `GET /api/fuzz/campaigns/{id}/escrow` on live hub `f3e40802` is proxied by nginx. Without a valid report token or admin header the node answers **401**. Admin `/api/fuzz/escrow/v2/*` inventory stays off the public allowlist. The previous live hub binaries `0aceee5b`, `1ef599d5`, `ae8e1cba`, `f6947483`, `739947ed`, `b041ee16`, `b2aac534`, `42ed7a96`, and `9ead406b` are historical.
- Action `v1.2.1` is the hub payer path. `v1.2.0` is the node CI-token path only.

---

## Real-project example: FluxTap-class filter

Pack **`filter_utf8`** ships seeds including `\xc7=` — the same malformed expression class that panics in [FluxTap](https://github.com/FounderB/FluxTap) `filter.go` (invalid UTF-8 + `ToLower` index skew). Run locally before shipping a display-filter parser:

```bash
hackme-fuzzing wizard --pack filter_utf8 --package audit --title "Filter parser preflight"
```

Repo test: `go test ./tools/fluxtap_wasm_compare/ -v`

---

## Related

- [FUZZING_B2B_SECURITY_VERDICT.md](archive/verdicts/FUZZING_B2B_SECURITY_VERDICT.md)
- [FUZZ_PRODUCT_GUIDE.md](FUZZ_PRODUCT_GUIDE.md)
- [HUNT_COVERAGE_ENGINES.md](HUNT_COVERAGE_ENGINES.md)
- [POOL_FUZZ_DISTRIBUTED.md](POOL_FUZZ_DISTRIBUTED.md)
- [CUSTOMER_FUZZ_DELIVERABLES.md](CUSTOMER_FUZZ_DELIVERABLES.md)
