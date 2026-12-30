# Hunt economics — 50/50 split (spec)

**Status:** Hunt 50/50 economics are live on the **0.1.1** channel, first shipped in 0.1.0-rc20 (paid pool Dig/Hunt · Dig/Scan still 20/80) · coverage-guided Hunt engines live · Economics v2 order fees since #550,000. This is not a claim that Hunt/Dig, escrow v2, long-address E2E, or a rebuild-ready/stable gate is complete.
**Updated:** 2026-10-30  
**Related:** [FUZZ_ESCROW_20_80.md](FUZZ_ESCROW_20_80.md) · [HUNT_COVERAGE_ENGINES.md](HUNT_COVERAGE_ENGINES.md) · [ORDER_ECONOMICS.md](ORDER_ECONOMICS.md) · [FUZZ_PRODUCT_GUIDE.md](FUZZ_PRODUCT_GUIDE.md) · prior rc17 notes: [HACKME_RC17.md](archive/rc/HACKME_RC17.md)

---

## Why Hunt ≠ Dig split

| | Dig / Scan (20/80) | **Hunt (50/50)** |
|--|---------------------|------------------|
| Typical outcome | guard signals common | **CLEAN often** — new ASAN crash not guaranteed |
| Work unit | WASM segment / run | **Coverage-engine lease** (libFuzzer fleet · AFL++ Deep) |
| Customer buys | WASM smoke/depth + finding lane | **Distributed coverage-guided Hunt** + crash-if-lucky — **not** better than OSS-Fuzz |
| Miner income if CLEAN | 20% runs pool (hygiene prove) | **Floor** when CLEAN without showmap delta; **full PayRun** on proven edges and/or ASAN crash |
| Refund on CLEAN | up to 80% bounty | up to **50%** bounty (runs/floor pool still settles for verified work) |

**Dig prices unchanged.** Hunt uses its own split when `campaign_type=hunt` (or `depth_tier` hunt-native). Engine + prove contract: [HUNT_COVERAGE_ENGINES.md](HUNT_COVERAGE_ENGINES.md).

---

## Split (canonical)

| Pool | Share | Pays when |
|------|-------|-----------|
| **Runs / shards** | **50%** | Verified Hunt submit settle (`PayFuzzRun`): **full** on a new coordinator `afl-showmap` bitmap and/or ASAN crash; **floor** on CLEAN without a new coordinator bitmap. Structural/fingerprint ≠ pay. Worker `edges_touched` untrusted. |
| **Bounty** | **50%** | First **crash-class** finding with **native repro + challenge pass** |
| **Crash bonus** | **≤1% of bounty pool**, cap **0.05 HMC** | First **unique crash-class** input (`PayFuzzCrashBonus`) — does **not** close main bounty |

Unused bounty (no qualifying finding) **refunds** to Orders prepaid on finalize for hub pool Dig/Hunt. Local escrows still refund the primary wallet.  
Crash bonus already paid is not refunded. Empty CLEAN is **not** “full PayRun for free.”

Platform fee: orders opened **before block 550,000** pay **5%** from the **bounty payout only** (not from runs pool). **Economics v2** orders pay the 10% order fee (5% burn + 5% platform) once at open; the bounty is paid out **without** a further fee.

---

## Crash bonus (Hunt)

Formula (Hunt campaigns only):

```
crash_bonus = min(0.01 × bounty_pool_hmc, 0.05 HMC)
```

- Paid **once** per campaign to the miner who submitted the first **unique crash-class** finding.  
- Deducted from the **bounty pool**; main bounty (50% slice) remains unlockable on full qualifying finding.  
- **0** for detector noise, harness_runtime, UBSan/LSan informational (`sanitizer_informational` finding type — see report hygiene appendix with subtypes).  
- **Dig/Scan** keep existing cap **0.01 HMC** until explicitly migrated.

**Examples (50/50):**

| Package | Budget | Bounty pool (50%) | 1% | **Crash bonus paid** |
|---------|--------|-------------------|-----|----------------------|
| Hunt Lite | 20 HMC | 10 HMC | 0.10 | **0.05 HMC** (cap) |
| Hunt Standard | 60 HMC | 30 HMC | 0.30 | **0.05 HMC** (cap) |
| Hunt Heavy | 150 HMC | 75 HMC | 0.75 | **0.05 HMC** (cap) |

---

## Packages (initial)

| Tier | Budget HMC | Shards (target) | Iter/shard (pool) | Overnight local | Wall | Min / shard | Notes |
|------|------------|-----------------|-------------------|-----------------|------|-------------|-------|
| **Hunt Lite** | **20** | **1200** | **96** | **20k iter · 1h** | 6–24h | **≥ 0.002** | Catalog pool Hunt. Inventory stays on a local lab node. |
| **Hunt Standard** | **60** | **4000** | **288** | **200k iter · 8h** | 6–16h on the pool (measured Nov 2026) | **≥ 0.003** | + template harness after Accept |
| **Hunt Heavy** | **150+** | **12000** | **384** | **500k iter · 12h** | ~1 day on the pool | dynamic | Pool-scale depth |
| **Hunt MSAN** | **40** | **256** | **1** | **coordinator corpus replay · 1h** | minutes–1h | **≥ 0.002** | Explicit triage SKU · catalog C/C++ · coordinator MSAN rebuild/replay · hits need triage · not coverage proof · pool scheduling off |
| **Hunt Differential** | **20** | **8** | **1** | **coordinator replay of ≤32 frozen inputs** | seconds–minutes | — | Paid was/became SKU · coordinator rechecks both sides · pool workers off · `no_divergence_on_inputs` ≠ equivalence |
| **Harness for hire** | **20** | **1200** | **96** | **20k iter · 1h** | build then Hunt Lite 6–24h | **≥ 0.002** | Pin commit · one C/C++ harness on hub or customer node · Hunt Lite · not arbitrary crate compile |

Live hub `8415a880` pool numbers stay Lite **300s/96**, Standard **360s/288**, Heavy **600s/384** until a new deploy. Campaigns that already stored `engine_lease_sec` keep it. Hunt engines are Linux-only. Pool workers do not run `hunt_diff`.

**Minimum campaign budget (Hunt):** **15 HMC** (Lite floor in UI), **50 HMC** (Standard), **30 HMC** (MSAN), **15 HMC** (Differential floor; list price **20 HMC**), **15 HMC** (Harness-for-hire floor; list price **20 HMC**). MSAN list price is **40 HMC** and stays **50/50**. Differential stays **50/50** Hunt escrow and does not pay miners for worker-reported divergence. The 50% bounty slice does **not** auto-unlock on MSAN hits — those findings are triage-only. MSAN pool scheduling is off. Unused escrow refunds to Orders prepaid on hub pool finalize. CLEAN is not a CVE proof.

Compare Dig: Scan **1** · Audit **5** · Deep **40** HMC ([b2b_packages.go](../internal/fuzzingcli/b2b_packages.go)); smoke Dig **20/80**, Deep Dig **40/60**.

---

## Bounty gates (Hunt only)

Main bounty (50% pool) unlock requires **all**:

1. Finding class: **native_crash** / ASAN security sanitizer (heap overflow, UAF, double-free, etc.)  
2. **Repro** confirmed (coordinator replay / challenge)  
3. Severity ≥ **High** for MVP (Critical = full bounty; Medium = hold / partial — Phase 2)

**No bounty** (runs + crash bonus rules only):

- UBSan informational  
- MSAN uninitialized-use hits (`triage_only`; never `CVE_CANDIDATE` without confirmation)  
- detector / property / guard signals  
- harness_runtime noise  
- CLEAN budget exhausted  

---

## Severity → bounty share (50% pool)

| Severity | Signal | Share of bounty pool |
|----------|--------|----------------------|
| **Critical** | ASAN heap/UAF/double-free + repro | **100%** (pre-v2 orders: − 5% platform fee) |
| **High** | ASAN stack / confirmable crash + repro | **60%** (Phase 2; MVP can treat as Critical) |
| **Medium** | sanitizer, needs triage | **0%** auto — hold for operator |
| **Low / noise** | UBSan info, detectors | **0%** |

First **qualifying** finding wins the bounty slice (same idempotency model as Dig).

---

## PoH attach (optional)

Default Hunt: **fuzz escrow only** (`create_poh_order: false`).

Optional hybrid: `create_poh_order: true`, `reward_hmc: 0.02–0.05` — for rigs running PoH + Hunt shards.  
Coordinator attach uses the dedicated **order gate** WASM (not Hunt ASAN / Dig detectors). Override with `poh_wasm_check_hex` if needed.

---

## Customer copy (pre-pay)

```
Hunt Lite · 20 HMC · 50/50 split
· Coverage-guided (libFuzzer fleet; AFL++ on Deep when present)
· ~10 HMC → miners for verified engine work (full PayRun on proven edges/crash; floor on CLEAN w/o delta)
· ~10 HMC → bounty if ASAN crash + repro confirmed; else unused escrow refunds to Orders prepaid
· Up to 0.05 HMC crash bonus for first unique crash-class submit
· CLEAN = budget exhausted, not "fully secure" · not a CVE proof · not better than OSS-Fuzz
· Hunt engines are Linux-only
```

---

## Miner copy (marketplace)

- Badge **HUNT** · **per_shard_hmc** · live ETA · engines via `install_hunt_engines.sh` (no AFL git clone)  
- Full PayRun needs coordinator-proven **showmap edges** and/or **ASAN crash**; CLEAN without delta = floor  
- Prefer Hunt jobs when per_shard ≥ Dig per_run and clang/LF (or AFL for Deep) are installed

---

## Implementation checklist (code)

- [x] `fuzzescrow.ComputeHuntSplitUnits` — 50/50 + Hunt min shard units  
- [x] `campaign_type: hunt` in create API (`POST /api/hunt/campaigns`)  
- [x] `UniqueCrashBonusMaxUnits` override for Hunt: **5_000_000** (0.05 HMC) via `escrow_split`  
- [x] Node: `GET /api/hunt/targets`, `POST /api/hunt/inventory`, `POST /api/hunt/campaigns`  
- [x] Coordinator: CPU shard work kind `hunt_shard` — claim/submit + **coordinator ASAN replay** (`evalHuntSubmitCheck`) + coverage-engine **showmap prove**  
- [x] Worker: coverage engines (libFuzzer fleet · AFL++ Deep) + catalog/inventory harness (`.cache/hunt-harness/`); byte path only if fallback ON  
- [x] Coverage engines: [HUNT_COVERAGE_ENGINES.md](HUNT_COVERAGE_ENGINES.md) — `hunt_engine`, corpus_delta, byte fallback **OFF**  
- **L2 corpus:** pool corpus bootstrap/observe; namespace persist `hunt:{target_id}`  

- **Overnight local:** `hunt_local_runner` + autorunner ticks (`hunt.LocalAutorunTick`) — hours-scale without pool rewrite  
- **Domain mutator dict:** `ApplyHuntMutatorDict` per catalog target (JSON/XML/INI/TOML/msgpack)  
	- [x] **Sanitizer profile:** default `asan+ubsan+lsan` (`hunt_detect_leaks: true`); UBSan/LSan → `sanitizer_informational` hygiene appendix (not bounty)  
- [x] UI: Hunt card + **pre-pay scope block** `#hunt-scope-contract`  
- [x] Gate: `scripts/tests/hunt_pool_smoke_gate.sh` (fake crash reject + worker smoke)  
- [x] Benchmark: `scripts/tests/hunt_standard128_live_benchmark.sh` + [HUNT_VS_LIBFUZZER.md](HUNT_VS_LIBFUZZER.md)  
- [x] Inventory C/C++: multi-file `clang++` harness, companion sources, CMake `build_hints` — `scripts/tests/hunt_inventory_cpp_gate.sh`
- [x] Inventory Rust Phase A: `.rs` detect + catalog `language=rust` ASAN (`serde_json`, **`memchr`**, **`quick_xml`**) via cargo nightly — `scripts/tests/hunt_inventory_rust_gate.sh` · [HUNT_RUST_PHASE_A.md](HUNT_RUST_PHASE_A.md)
- [x] Hunt gates (also): `hunt_report_gate.sh`, `hunt_harness_publish_gate.sh`, `hunt_mutator_trim_gate.sh`, `hunt_l2_seeds_ab_gate.sh`, `hunt_corpus_import_gate.sh`, `hunt_async_swarm_gate.sh`, `hunt_replay_async_gate.sh`, `hunt_watch_honesty_gate.sh`
- [x] Customer repo pin → harness build (`POST /api/hunt/repo/pin`, `/harness/build`, `/template/preview`)  
- [x] Harness publish API + coordinator worker fetch (`/harness/publish`, `/api/fuzz/pool/hunt/harness/{hash}`)  
- [x] CLI: `hackme-fuzzing hunt pin|inventory|build|create`  
- [x] Dashboard: inventory mode + template Accept  
- [x] Docs cross-link from [FUZZ_ESCROW_20_80.md](FUZZ_ESCROW_20_80.md) · HTTP tables in [API.md](API.md)#hunt-campaigns-phase-2

---

## Honest limits

- 50/50 does **not** guarantee miners profit if pool is tiny or ETA is weeks — cap budgets + live ETA.  
- 50/50 does **not** promise CVE — only fair pay for proven compute + crash jackpot lane.  
- Hunt is **distributed coverage-guided** compute — **not** “better than OSS-Fuzz” — see [HUNT_VS_LIBFUZZER.md](HUNT_VS_LIBFUZZER.md) · [HUNT_COVERAGE_ENGINES.md](HUNT_COVERAGE_ENGINES.md).  
- Foreign CEX price of HMC does not change these **in-ecosystem** unit rules.
