# Fuzz campaigns — product & operator guide

HackMe **B2B security fuzz** live pool Dig/Hunt create requires `Idempotency-Key` or a client-stable campaign id. Published 0.1.1 dashboard/CLI/proxy omit that header, so installing published 0.1.1 and pressing Start / `hunt create` is not the live pool customer path. The current hub UI is the live hub dashboard and catalog Hunt. A later allowed installer channel is not shipped here. This is not a claim that 0.1.1 is stable-ready.

**Customer entry:** live hub dashboard / catalog Hunt · **Site guide:** [fuzz-guide.html](https://hackme.tech/fuzz-guide.html) · **HTTP tables:** [API.md](API.md) (Fuzz Campaigns)

**Pay path:** dashboard Dig Start and `hackme-fuzzing hunt create` debit Orders prepaid. CLI `wizard --where pool` (audit/deep default) pays the hub on chain via `/api/orders/pool-order`; unused escrow refunds on chain. Local `--where local` is free on this machine.

---

## 1) Product SKUs (Scan · Dig)

CLI/API keys stay `scan` | `audit` | `deep`. Customer-facing names:

| SKU | CLI `--package` | Mode | HMC | Runs | Pool | Best for |
|-----|-----------------|------|-----|------|------|----------|
| **Scan** | `scan` | smoke | ~1 | 64 | local only | CI smoke, nightly guard |
| **Dig · Audit** | `audit` | smoke | ~5 | 256 | yes | Distributed smoke + attested report |
| **Dig · Deep** | `deep` | deep | ~40 (40/60 escrow) | 2048 | yes* | Paid depth, seed merge, miners paid more per run |

**Honest promise:** smoke = distributed smoke + attested report (20/80 escrow); deep = paid depth with 40/60 escrow + seed merge + higher replay sample. **Not** an OSS-Fuzz/CVE replacement. Reports expose `product_mode`, `dig_billing`, `replay_policy`, `seeds_merged`, hub exec cap.

**Dig depth v2:** richer pack `mutator_dict` profiles, tier power scheduling (Audit **mut_cap≥8** · Deep **≥14**), **Deep-only** external seeds in `.cache/dig-seeds/{pack}/`, cross-campaign corpus persist `pack:{id}`, CLEAN floor + canary anticheat, and customer report `dig_depth` / SKU honesty card.

**Hunt** (repo + ASAN on the Linux pool, 50/50 escrow) — **coverage-guided**. Hunt engines are Linux-only. This is not a claim that Hunt/Dig, escrow v2, or long-address E2E is complete:

| Engine | When |
|--------|------|
| **libFuzzer** | Fleet default (Lite / Standard / inventory) |
| **AFL++** | Deep / long profile when AFL present |
| **byte** | Explicit fallback only — **`HACKME_HUNT_ENGINE_BYTE_FALLBACK` default OFF** (soft-skip instead) |

**Pay (coordinator-proven):** full PayRun for **ASAN crash** and/or **`afl-showmap` bitmap edge delta**; structural/fingerprint buckets alone never unlock pay; CLEAN without proven map delta = **floor**. Worker-reported `edges_touched` is **untrusted for Hunt pay**. Spec: [HUNT_COVERAGE_ENGINES.md](HUNT_COVERAGE_ENGINES.md). Promise: distributed coverage-guided Hunt — **not** better than OSS-Fuzz.

Install engines (no miner AFL git clone): `bash scripts/ops/install_hunt_engines.sh --desktop`. Isolation: **bwrap** preferred; hub may run `HACKME_HUNT_ISOLATE_REQUIRE=0` if userns broken.

**Inventory languages (Phase 2.5):** **C, C++, and Rust (Phase A)** — scan `LLVMFuzzerTestOneInput` in `.c/.cpp` and `fuzz_target!` / `libfuzzer_sys` in `.rs`. C/C++ auto-compile sibling helpers with `clang`/`clang++` + ASAN. Rust **catalog** targets build with `cargo +nightly` AddressSanitizer stdin drivers (`serde_json` pipeline pilot; **`memchr`** / **`quick_xml`** unsafe-shaped). Customer Rust inventory **detect** works; auto-harness compile for arbitrary crates is catalog-only — see [HUNT_RUST_PHASE_A.md](HUNT_RUST_PHASE_A.md). **C#:** not in Hunt MVP.

| API | Purpose |
|-----|---------|
| `GET /api/hunt/packages` | Hunt Lite / Standard / Heavy ASAN presets, paid Differential (`hunt_diff`), and paid Harness for hire (`hunt_harness`). Admin token also lists explicit Hunt MSAN (`hunt_msan`). |
| `GET /api/hunt/targets` | Curated OSS catalog (`upstream/oss_cve_targets.json`). Disclaimer: catalog Hunt remains the pool Start path; inventory is local-lab; hub rejects inventory path, `repo.path`, `git_url`, and compiled `harness_hash` attach. |
| `POST /api/hunt/inventory` | Admin: scan local path for `LLVMFuzzerTestOneInput` / Rust `fuzz_target!` + **pack-map suggest** |
| `POST /api/hunt/pack-suggest` | Admin: Dig/Hunt pack hints for one path |
| `POST /api/hunt/repo/pin` | Admin: pin local path or shallow git clone |
| `POST /api/hunt/template/preview` | Admin: check if template Accept is required |
| `POST /api/hunt/harness/build` | Admin: ASAN build inventory harness → `.cache/hunt-harness/{hash}.bin` |
| `POST /api/hunt/harness/publish` | Admin: publish harness blob to node + coordinator pool (preflight size ≤36MiB; codes `harness_too_large` / `publish_rate_limited` / `harness_sync_failed`) |
| `POST /api/hunt/campaigns/one-shot` | Admin local-lab publish+create (`binary_path` → sync → escrow). A product Orders node that forwards to the hub, and the minting hub itself, reject this path; compiled-binary attach is not an Orders Start button. |
| `POST /api/hunt/campaigns` + `harness_hash` | Attach a local-lab inventory Hunt to an already-published pool harness. Hub pool create still rejects a customer `inventory.path`, so this is not a product Orders Start path. |
| `GET /api/fuzz/pool/hunt/harness/{hash}` | Workers: fetch published ASAN harness only with an active lease for that campaign and hash. Admin may read without a lease. Not a public download. Private-repo Hunt reports and corpus stay payer-token only. |
| `POST /api/hunt/campaigns` | Create Hunt campaign + 50/50 escrow (catalog or local-lab inventory). On the minting hub, pool Hunt still rejects a customer `inventory.path` and `repo.path`. |
| `POST /api/hunt/campaigns/{id}/run-local` | Admin: node-local ASAN smoke |
| `POST /api/hunt/regression/baseline` | Admin: freeze corpus + known crash-class buckets for CI replay |
| `POST /api/ci/hunt/baseline` | Payer report token: freeze a completed Hunt corpus. Public hub pin is `https` git URL + 40-hex commit. Private trees stay on the customer node. Response omits corpus, harness, pin path, and git URL. |
| `POST /api/ci/hunt` | Replay a frozen baseline; gate fails only on a new crash-class. Customer baselines need the payer token and a commit pin. Admin baselines still use the CI token on a customer/operator node. Unauthenticated POST on the live hub is 401; GET is nginx 403. Action `mode: hunt-regress` stays opt-in. Pin `v1.2.1` for the hub payer path; `v1.2.0` is the node CI-token path only. Default Action mode stays Dig dry-run. CLEAN is not a CVE proof. |
| `GET /api/fuzz/campaigns/{id}/deliverable` | Payer-token Hunt bundle: corpus, coordinator showmap coverage, repro, recaptured stack, crash-class dedup. Portable only after proof completes. The repro command still needs the campaign `harness.bin`, which the payer cannot download. Private stacks withheld. |
| `POST /api/hunt/differential` | Admin: local unpaid differential smoke of the same frozen inputs on two catalog builds or two pinned harnesses. Coordinator rechecks crash/behavior divergence. Not equivalence. See [HUNT_DIFFERENTIAL.md](HUNT_DIFFERENTIAL.md). |
| `POST /api/orders/pool/hunt` + `package: hunt_diff` | Paid Hub Order, **20 HMC** (floor 15). Same frozen corpus on two catalog builds, two published harness hashes, or two commit pins plus a harness source or synth spec and `inputs_hex`. Coordinator rechecks differences. Not equivalence. Not a CVE claim. Pool workers do not execute this SKU. |
| `POST /api/orders/pool/hunt` + `package: hunt_harness` | Paid Hub Order, **20 HMC** (floor 15). Pin a commit, produce one C/C++ harness on the hub or customer node, run Hunt Lite, payer-only report. Not arbitrary crate compile. See [HUNT_HARNESS_FOR_HIRE.md](HUNT_HARNESS_FOR_HIRE.md). |
| `POST /api/orders/pool/hunt/harness` | Orders publish token: upload one compiled harness (≤36 MiB) for `hunt_harness` attach. Workers still fetch only with an active lease. |

CLI: `hackme-fuzzing hunt pin|inventory|template|build|create|pack-suggest|packages|targets`

**Ideal customer-repo path (one script):** inventory → ASAN build → Hunt Standard pool → token report:

```bash
# Local lab node with a coordinator. Inventory Hunt stays a local-lab path on a
# non-hub node. The minting hub itself, and a product Orders node that forwards
# to it, reject a customer inventory path, repo.path, and git_url for
# Lite/Standard/Heavy. Compiled one-shot attach is not a Start path. Catalog
# Hunt remains the pool Start path, or hunt_harness with a public https pin.
ADMIN_TOKEN=… NODE=http://127.0.0.1:8080 \
  bash scripts/ops/place_customer_hunt.sh /path/to/repo fuzzing/target.c 16
# E2E gate (local coordinator+node): bash scripts/tests/hunt_customer_repo_e2e.sh
```

Spec: [HUNT_ECONOMICS.md](HUNT_ECONOMICS.md) · engines: [HUNT_COVERAGE_ENGINES.md](HUNT_COVERAGE_ENGINES.md) · live bench + sales framing: [HUNT_VS_LIBFUZZER.md](HUNT_VS_LIBFUZZER.md) (**2026-10-11** coverage re-bench — old byte ~100-vs-700 charts are archive only). Live hub leases Lite **300s/96**, Standard **360s/288**, Heavy **600s/384**. Pool leases an **engine wall** (`engine_lease_sec`) with `exec_per_unit=1` for coverage engines; workers upload session-new corpus via `POST /api/fuzz/work/corpus_delta`; coordinator ASAN-oneshots + **afl-showmap** prove. Pool workers do not run `hunt_diff`. Linux miners **auto-install** clang/AFL++/bwrap on install/update in `main` (published **rc18** installers auto-run `install_hunt_engines.sh`). Opt out: `HACKME_SKIP_HUNT_ENGINES=1`. **Byte path (opt-in only):** L1 mutating shards remain for explicit `hunt_engine=byte` / fallback-on labs — not the fleet default. **L2 corpus:** campaign corpus grows across shards (`hunt:{target_id}` namespace persist). **Optional research seed import:** `.cache/hunt-lf-seeds/{target}` — better starting corpus, not guaranteed faster first hit. **Dig** seed-from-research stays **OFF** by default (`HACKME_POOL_SEED_FROM_RESEARCH`). **Overnight local:** `hunt_local_runner` autorunner (no pool). Local-lab inventory uses harness publish — workers download the ASAN binary from the coordinator only with an active lease. Hub pool create still rejects a customer `repo.path` and `inventory.path` for Lite/Standard/Heavy. Compiled-binary attach is not an Orders Start path. Missing harness → soft-skip / auto-cancel (~15m), not fake CLEAN pay. Unused escrow refunds to Orders prepaid. The payer cannot download `harness.bin` without the documented lease/admin rule. CLEAN is not a CVE proof.

**Hunt packages (budgets):** Lite **20 HMC** · Standard **60** · Heavy **150+** · Differential **20 HMC** (floor **15**, package `hunt_diff`, coordinator recheck of ≤32 frozen inputs; two-commit orders require `inputs_hex`) · MSAN **40** (floor **30**, explicit `hunt_msan` / `sanitizer=msan`) · Regression **0 HMC**, local frozen-corpus replay. Admin smoke `POST /api/hunt/differential` stays budget **0**. `no_divergence_on_inputs` is not equivalence. Default Hunt stays ASAN. MSAN hits are triage-only (confirm before any claim; uninstrumented libc false positives are common). MSAN is not coverage proof — ASAN showmap stays the coverage deliverable. MSAN pool scheduling is off. CLEAN on regression means no new crash-class on those inputs, not that the repository is safe. CI regression stays ASAN unless a baseline was frozen as MSAN. Coverage fleet depth = engine wall + proven edges/crashes, not brochure exec/shard counts. **C pilot catalog:** `spl` — `bash scripts/ops/hunt_pilot_external_1h.sh`. **Rust catalog (Phase A):** `serde_json`, `memchr`, `quick_xml` — [HUNT_RUST_PHASE_A.md](HUNT_RUST_PHASE_A.md). Catalog size: **56** targets in `upstream/oss_cve_targets.json` (mostly C/C++ stdin ASAN + 3 Rust).

\* **Distributed pool cap:** code default `HACKME_POOL_EXEC_PER_UNIT_CAP=64`; **production hub uses 256**. Local Deep still **512**. Live Hunt pool shards stay Lite **96** · Standard **288** · Heavy **384**. Dig submit uses **sampled + crash-first replay** — clean multi-exec hygiene may skip full segment replay; crash/found/sanitizer claims always full-replay (cannot forge bounty).

**Hunt sanitizer profile (default):** `asan+ubsan+lsan` — LSan via `ASAN_OPTIONS=detect_leaks=1` (disable with `hunt_detect_leaks: false` or env `HACKME_HUNT_DETECT_LEAKS=0`). UBSan/LSan findings use `sanitizer_informational` with explicit subtypes (`shift-overflow`, `null-deref`, `direct-leak`, …) in report hygiene section — not bounty-eligible.

```bash
export HACKME_ADMIN_TOKEN=…   # local node; GET /api/desktop/local-auth no longer returns this to CLI
hackme-fuzzing wizard --pack filter_utf8 --package audit --title "FluxTap preflight"
hackme-fuzzing wizard --wasm ./guard.wasm --package deep --public-proof
hackme-fuzzing packs   # list ready packs
```

Wizard prints: `campaign_id`, `customer_report_token`, `report_url`, `gate_url`, optional `proof_url`.

---

## 2) Ready packs (detectors)

| Pack | What it catches |
|------|-----------------|
| **secrets** | AWS/API key patterns in byte inputs |
| **script_bounds** | Bitcoin-class script push bound violations |
| **filter_utf8** | Invalid UTF-8 + operator index skew (FluxTap-class display filter panic on `\xc7=`) |
| **parser_expat** | XML byte corpus; native ASAN on pinned libexpat (`native_repro_mode: oss_upstream`) |
| **bounds_smoke** | Scan-tier numeric range/stride guard smoke |
| **overflow_smoke** | Scan-tier wrapping-multiply overflow smoke |
| **state_smoke** | Scan-tier FSM transition guard smoke |
| **malformed_state** | Opt-in Dig invariant: well-formed u64 state word. Node/coordinator rechecks. Not the default Dig gate and not a Hub Order SKU. |

Pack-aware budgets override generic package defaults (see `hackme-fuzzing packs --json`).

**Dig invariant (first slice):** default Dig stays the cheap WASM guard gate. The `malformed_state` pack is opt-in. A property hit is rechecked by the node (local Dig) or coordinator (pool). Worker self-report is untrusted. Timeout, trap, or a return other than 0/1 fail-closes. CLEAN / no invariant break is a smoke of those inputs, not a proof the program is correct. This is not a full audit. Action default stays Dig dry-run.

---

## 3) Coverage semantics (honest)

| `coverage_kind` | Where | Meaning |
|-----------------|-------|---------|
| **wasm_edge_bitmap** | `secrets`, `filter_utf8`, `script_bounds` | Instrumented guard writes a **256-byte edge counter bitmap** at linear memory offset **8192** after each `check_bytes` — used for **guided scheduling**, not AFL path coverage |
| **input_fingerprint** | `parser_expat`, legacy guards | Hash/fingerprint buckets only |

OSS research (libFuzzer on nghttp2/expat) is a **separate lane** — do not conflate with customer `wasm_edge_bitmap`.

---

## 4) Guard ABI

- Legacy: `check(i64) -> i32`
- Bytes mode: `check_bytes(ptr, len) -> i32` with `input_mode=bytes`
- Template: `tasks/sources/security/rust_customer_bytes_guard_template.rs`

---

## 5) Deliverables

1. **HTML report** — `GET /api/fuzz/campaigns/{id}/report` + `X-Hackme-Report-Token`
2. **CI gate** — `GET /api/fuzz/campaigns/{id}/gate?max_critical=0&max_high=0`
3. **Pulse** — live progress for dashboards
4. **Proof of Fuzz** (opt-in) — `wizard --public-proof` → `/proof/{id}` + badge (crash-gate only; secrets redacted)

See [CUSTOMER_FUZZ_DELIVERABLES.md](CUSTOMER_FUZZ_DELIVERABLES.md).

---

## 6) Pool distributed fuzz

When `pool_distributed: true`, hub `workerfuzz` / hybrid `workerpoh` claims work via `/api/fuzz/work/claim`.

**Anticheat (rc17 / Dig + Hunt pool):**

- Guided campaigns freeze `corpus_seeds` + anchor input at **claim**
- Tier defaults: `power_mut_cap` scan **2** · audit **6** · deep **12** (pool segment mutation depth)
- Wizard sends `mutation_rounds`, `coverage_guided`, `guided_scheduling`, `power_mut_cap`, `corpus_persist` for Dig tiers
- Pack `mutator_dict` splices domain tokens (secrets, XML, UTF-8 skew)
- **Cross-campaign corpus persist** (`fuzz_corpus_namespace`): audit/deep guided campaigns import prior seeds for the same `guard_pack` namespace on new campaigns
- Submit requires matching `segment_exec_done`
- **Crash/found/sample:** coordinator full-segment replay; **clean Dig hygiene:** hybrid auth accept without full replay (no findings minted)
- Invalid WASM → reject; incomplete segment → reject
- Worker lease scales with segment wall time (not fixed 30s)
- Submit nonce reserved at signature validate (anti-replay)
- Optional: `claim_batch` / `submit_batch` (≤16), claim-light corpus sha, worker prefetch
- Coverage-guided Hunt engines (**libFuzzer** fleet default, **AFL++** Deep when AFL present): lease = engine wall; pay for coordinator-proven **showmap edges** + **ASAN crash** only ([HUNT_COVERAGE_ENGINES.md](HUNT_COVERAGE_ENGINES.md)); **`HACKME_HUNT_ENGINE_BYTE_FALLBACK` default OFF** → soft-skip (not silent byte dilution)
- Hybrid Hunt research slot (escape `HACKME_WORKER_RESEARCH_SLOT=0`): optional short LF persist → corpus-delta + ASAN-replayed crashes ([POOL_WORKER_RESEARCH_SLOT.md](internal/POOL_WORKER_RESEARCH_SLOT.md)); does **not** enable Dig `HACKME_POOL_SEED_FROM_RESEARCH` (stays OFF)

**Safe fleet tiers:** Scan (1) · Audit (64) · Deep hub **cap 256** (local 512). Fleet ~25–35 dig/hybrid workers typical.

Details: [POOL_FUZZ_DISTRIBUTED.md](POOL_FUZZ_DISTRIBUTED.md).

---

## 7) Hybrid mining (unchanged)

GPU rigs run PoH by default; fuzz fills idle/backpressure slots (`HACKME_WORKER_HYBRID_FUZZ=1`). PoH GH/s is primary; fuzz adds coordinator accrual on completed pool work — not a separate “mining algorithm.”

---

## 8) Release gate (operators)

```bash
ADMIN_TOKEN=… BASE=http://127.0.0.1:8080 bash scripts/ops/fuzz_release_gate.sh
bash scripts/ops/fuzz_b2b_final_gate.sh   # B2B wizard + packs smoke
MODE=lang_static bash scripts/tests/run_daily.sh
```

---

## 9) Autorunner & env

| Env | Role |
|-----|------|
| `HACKME_FUZZ_AUTORUN` | Dig/pool campaign ticking (default on). `0` stops Dig leases. |
| `HACKME_HUNT_LOCAL_AUTORUN` | Coordinator Hunt replay, including paid `hunt_diff` (default on, even when Dig autorun is off). Does not enable pool workers for `hunt_diff`. |
| `HACKME_FUZZ_AUTORUN_TICK_SEC` | Tick interval 1–60s |
| `HACKME_FUZZ_ARTIFACT_DIR` | Artifact root |
| Per-campaign `config.auto_runner=false` | Skip autorunner for one row |

---

## 10) Related docs

- [DEVELOPERS_FUZZING.md](DEVELOPERS_FUZZING.md) — localhost model, auth, CLI
- [FUZZ_ESCROW_20_80.md](FUZZ_ESCROW_20_80.md) — Dig/Scan 20/80 split
- [HUNT_ECONOMICS.md](HUNT_ECONOMICS.md) — Hunt 50/50 (Phase 1–2)
- [HUNT_COVERAGE_ENGINES.md](HUNT_COVERAGE_ENGINES.md) — libFuzzer/AFL++ fleet, pay prove, byte fallback OFF
- [HUNT_VS_LIBFUZZER.md](HUNT_VS_LIBFUZZER.md) — honest limits (not better than OSS-Fuzz)
- [FUZZING_B2B_SECURITY_VERDICT.md](archive/verdicts/FUZZING_B2B_SECURITY_VERDICT.md) — threat model
