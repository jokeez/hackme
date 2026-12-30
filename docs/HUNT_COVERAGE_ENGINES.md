# Coverage-guided Hunt engines (libFuzzer + AFL++)

Distributed **coverage-guided Hunt** — not an OSS-Fuzz replacement, and **not** “better than OSS-Fuzz.” Dig stays WASM + own mutator; AFL++/libFuzzer never enter Dig. Default Hunt is ASAN. MSAN is a separate triage lane and is **not** a coverage-prove path; `afl-showmap` remains the coverage deliverable.

**Inventory / Heavywire:** catalog fleet leases, and local-lab inventory leases, use **libFuzzer** + published ASAN stdin harness by default. A product Orders Start path is catalog Hunt, or a public https pin for `hunt_harness` / two-commit `hunt_diff`. Hub pool create still rejects a customer `repo.path` and `inventory.path` for Lite/Standard/Heavy. **Deep/Standard package = longer lease profile**, not automatic AFL++. AFL++ only when `hunt_engine=aflpp` is stamped **or** hub/miner sets `HACKME_HUNT_ENGINE_DEEP_AFL=1` (default **OFF** — published harnesses are LF/ASAN; bare `afl-fuzz` on them soft-skips).

## Engines

| Engine | Role | Claim `hunt_engine` |
|--------|------|---------------------|
| **libFuzzer** | Fleet default (Lite/Standard/Heavy/inventory) | `libfuzzer` |
| **AFL++** | Controlled mix only: explicit `hunt_engine=aflpp` **or** `HACKME_HUNT_ENGINE_DEEP_AFL=1` + afl-cc harness | `aflpp` |
| **byte** | Explicit opt-in fallback only (`HACKME_HUNT_ENGINE_BYTE_FALLBACK`) | `byte` |

## Claim / submit contract

**Claim** (Hunt):

- `hunt_engine` / `engine`: `libfuzzer` \| `aflpp` \| `byte`
- `engine_lease_sec`: wall seconds for coverage engines. Live hub `8415a880` stays lite **300** · standard **360** · heavy **600** until a new deploy (cap 600). A campaign that already stored `engine_lease_sec` keeps that value.
- `engine_profile`: `fleet` \| `deep`
- `exec_per_unit`: `1` for coverage engines (one engine window)
- Worker advertises `hunt_engines` (CSV)

**Submit**:

- `hunt_engine` / `engine`, `engine_version` (report)
- `segment_exec_done=1` for coverage engines
- `edges_touched` may be sent but is **untrusted for Hunt pay**
- Corpus novelty + crashes via `POST /api/fuzz/work/corpus_delta` while lease held
- On engine submit, coordinator **stamps** `hunt_proven_edges/seeds/crashes/engine/engine_ver` on the work item (audit kept after lease clear — not zeroed)

## Pay model (coordinator-proven)

1. Worker runs LF/AFL for `engine_lease_sec`, uploads **session-new** corpus_delta + crash artifacts.
2. Coordinator **ASAN-oneshots** each new seed under the campaign harness (`content_sha256`-bound). Crashes are ASAN-replayed separately.
3. After a CLEAN harness exec, coordinator runs **`afl-showmap -b`** on an **afl-cc + ASAN** instrumented catalog harness when available; for **custom inventory** Hunt it materializes the published harness by `harness_hash` / `content_sha256` (non-instrumented ASAN → empty showmap is an honest floor). Structural/fingerprint buckets alone **never** unlock PayRun. Hunt coordinator prove replays native seeds up to 64KiB. Dig/WASM `max_input_bytes` (≤4096) is not applied to those Hunt seeds; oversized prove inputs fail closed instead of being truncated. Hunt L2 guided claim/replay uses the same native ceiling so a stored corpus seed is not clamped to the Dig 1024 default before coordinator ASAN prove.
4. Inventory create stamps `showmap_instrumented` / `hunt_edge_pay` (`showmap` \| `floor_only`) so customers see when edge PayRun needs afl-cc (ASAN crashes still pay).
5. Settle:
   - **Full PayRun** — a coordinator showmap bitmap this campaign has not stored yet, and/or an ASAN crash. The 257-slot scheduling fingerprint is not the pay key.
   - **Floor** — CLEAN without a new coordinator bitmap

Cap: `HACKME_HUNT_ENGINE_PROVE_MAX` default **32** seeds per delta window (extra seeds store, may not all count toward edges).

## Soft-skip / byte fallback

- Missing runner / unknown catalog target without published harness / STRICT cage failure → `hunt_engine_soft_skip` (release lease — **not** 1ms CLEAN success). Userns/`RTM_NEWADDR` → bare retry only when `HACKME_HUNT_ISOLATE_STRICT=0`; with default STRICT ON those launches fail closed (soft_skip).
- Inventory fleet uses **libFuzzer subprocess + published ASAN stdin harness** (package lease wall); never silent byte dilution.
- Coordinator rejects coverage-engine submits with `duration_ms` ≪ lease wall (`hunt_engine_wall_too_short`; escape `HACKME_HUNT_ENGINE_MIN_WALL_MS=0`).
- Empty corpus after a finished LF wall → CLEAN floor (not soft-skip).
- `HACKME_HUNT_ENGINE_BYTE_FALLBACK` default **OFF**. Deep/Heavy never fall back unless `HACKME_HUNT_ENGINE_BYTE_FALLBACK_DEEP=1`.

## Install (no git clone required)

```bash
bash scripts/ops/install_hunt_engines.sh --desktop
sudo bash scripts/ops/install_hunt_engines.sh --system --prefix /opt/hackme
```

Ships clang + AFL++ (`afl-fuzz`, `afl-clang-fast`, `afl-showmap`) + bubblewrap from apt / release tarball. Sets `HACKME_AFL_FUZZ`.

**Auto on miner download/update (Linux):** `install_hackme.sh`, `update_hackme_miner.sh`, `start_hackme_miner.sh`, firstboot, and `desktop_mode_up.sh` call `install_hunt_engines.sh` best-effort on **0.1.1**. Opt out: `HACKME_SKIP_HUNT_ENGINES=1`. Windows Hunt engines remain soft-skip (Linux-only AFL++/LF path).

**Windows Orders / custom inventory:** local ASAN harness build needs Linux `bwrap`+clang — not available on the Windows bundle. Hunt engines stay Linux-only. A product Orders Start path is catalog Hunt, or `hunt_harness` / two-commit `hunt_diff` with a public https pin. Hub pool create still rejects a customer `repo.path` and `inventory.path` for Lite/Standard/Heavy. Compiled-binary attach (`POST /api/fuzz/pool/hunt/harness` then `harness_hash`) is not an Orders Start path.

**Disk:** `prune_hunt_miner_caches.sh` caps harness/AFL workdirs and persistent corpora (default 4096 files, ~3d age). Also runs from daily-rotate + engine install. Dig WASM / wallets are never touched.

## Env knobs

| Env | Default | Meaning |
|-----|---------|---------|
| `HACKME_HUNT_COVERAGE_ENGINE` | ON | Master switch |
| `HACKME_HUNT_ENGINE` | (auto) | Force `libfuzzer`/`aflpp`/`byte` |
| `HACKME_HUNT_ENGINE_DEEP_AFL` | OFF | Opt-in Heavy/standard → aflpp (default libfuzzer) |
| `HACKME_HUNT_ENGINE_LEASE_SEC` | — | Override wall |
| `HACKME_HUNT_ENGINE_BYTE_FALLBACK` | **OFF** | Soft-skip → byte |
| `HACKME_HUNT_ENGINE_BYTE_FALLBACK_DEEP` | OFF | Allow byte on Deep |
| `HACKME_HUNT_ISOLATE_REQUIRE` | **ON** | Prefer bwrap; missing/failed cage → bare only if STRICT off |
| `HACKME_HUNT_ISOLATE_STRICT` | **ON** (code default; ISO/firstboot + coordinator unit also set `=1`) | Fail closed on missing bwrap / userns/`RTM_NEWADDR` (no bare fallback). Desk unpaid opt-out: `=0`. Minting hub, coordinator, and paid/CI/customer Hunt ignore `=0`. |
| `HACKME_HUNT_BUILD_SANDBOX` | **ON** | Harness builds (clang / cargo fuzz / afl-cc) under bwrap + scrubbed env (no admin/settlement tokens). Desk unpaid opt-out: `=0` (env still scrubbed). Minting hub, coordinator, and paid/CI/customer Hunt ignore `=0` and keep the cage on. |
| `HACKME_HUNT_ENGINE_PROVE_MAX` | 16 | Max seeds proven per delta |
| `HACKME_POOL_SEED_FROM_RESEARCH` | OFF | Dig seed feed — **do not enable** |

## Isolation

Native LF/AFL/showmap prefer **`bwrap --unshare-net --new-session --unshare-ipc --unshare-uts --cap-drop ALL`**. Code default is **STRICT ON** (`IsolateStrict()` empty env → true; covered by `TestIsolateStrictDefaultOn`). If bwrap is missing or the cage fails (`RTM_NEWADDR` / userns / Operation not permitted), bare exec retry only when `HACKME_HUNT_ISOLATE_STRICT=0`. Operators who hit soft_skip starvation on broken userns may opt out locally — do not weaken hub prove.

systemd `ProtectKernelTunables=yes` overmounts `/proc/sys` (and related `/proc` nodes). The kernel then refuses bwrap's `--proc` mount in the new PID namespace (`Can't mount proc on /newroot/proc: Operation not permitted`). Hub `hackme-node.service` must leave that flag off so the existing Hunt cage can mount proc. Do not disable `HACKME_HUNT_ISOLATE_STRICT` to work around it.

**Harness builds on the hub** also use the isolate cage (`RunBuildIsolated`) so customer `build.rs` / proc-macros cannot see coordinator tokens. Local desk: `HACKME_HUNT_BUILD_SANDBOX=0` if userns breaks cargo/clang (tokens remain scrubbed). Paid and customer Hunt create (`POST /api/hunt/campaigns`) ignores that desk opt-out and fail-closes if the cage cannot run. Hunt CI rebuild (`ResolveRegressionHarness` on `POST /api/ci/hunt`) ignores that desk opt-out and fail-closes if the cage cannot run.

OSS research Hunt (`tools/oss_cve_hunt`) uses the same isolate runner on the minting hub and whenever isolate STRICT is on. A local desk CLI may keep the historic bare exec only with `HACKME_HUNT_ISOLATE_STRICT=0` and only when it is not the minting hub. Hub APIs do not expose that CLI.

Miners do **not** `git clone` AFL++. Install engines via `install_hunt_engines.sh` (release tarball / bundle).

## Related

- [POOL_WORKER_RESEARCH_SLOT.md](internal/POOL_WORKER_RESEARCH_SLOT.md)
- [HUNT_ECONOMICS.md](HUNT_ECONOMICS.md)
- [HUNT_VS_LIBFUZZER.md](HUNT_VS_LIBFUZZER.md)
- [FUZZ_PRODUCT_GUIDE.md](FUZZ_PRODUCT_GUIDE.md)
