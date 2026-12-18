# Open pool — conditions for miners

<div align="center">

**HackMe Network** · release **0.1.0-rc20** LIVE (Win/Linux deb·rpm·Arch/Docker/fuzz/ISO + installers) · paid pool Dig/Hunt · Economics v2 since block 550,000

[hackme.tech](https://hackme.tech) · [Downloads](https://hackme.tech/downloads.html) · [Pool stats](https://hackme.tech/pool/coordinator/api/pool/stats) · [Telegram](https://t.me/hackme_tech) · [Bitcointalk](https://bitcointalk.org/index.php?topic=5583373.0)

</div>

Public coordinator: `https://hackme.tech/pool/coordinator`

## Fair pool (operator defaults on hackme.tech)

| Setting | Value | Why miners like it |
|---------|-------|-------------------|
| `HACKME_COORDINATOR_LEASE_SEC` | **90** | GPU batches finish without `lease_expired` |
| `HACKME_COORDINATOR_MAX_ACTIVE_LEASES_PER_WORKER` | **3** | No rig monopolizes all slots |
| `HACKME_COORDINATOR_CLAIM_PER_MIN` | **600** | Enough claims for many rigs |
| Canary monitor throttle | **1.5s** cooldown | Home miners get fair share |
| Settlement | timer ~2 min, min **0.0005 HMC** | Small accruals still pay out |

## Hybrid work (Dig + Hunt + mining)

Installer / desktop hybrid is **ON by default** (`HACKME_WORKER_HYBRID_FUZZ=1`): one `worker_id` mines PoH and also claims pool Dig/Hunt when orders exist.

| Order type | What the miner runs |
|------------|---------------------|
| **Dig** | WASM `check_bytes` segments (scan/audit/deep) — Dig never runs AFL/libFuzzer |
| **Hunt** | Coverage-guided engine lease: **libFuzzer** fleet default. **AFL++** only via explicit `hunt_engine=aflpp` or opt-in `HACKME_HUNT_ENGINE_DEEP_AFL=1` (default OFF). Byte fallback **OFF** (soft-skip without clang/LF). Optional research slot: escape `HACKME_WORKER_RESEARCH_SLOT=0` |

Catalog Hunt harness binaries are fetched from the pool (not the customer git tree). **Linux install / self-update / firstboot** best-effort runs **`install_hunt_engines.sh`** — **rc18+** installers auto-run (clang + AFL++ + bubblewrap — **do not** `git clone` AFL++). Opt-out: `HACKME_SKIP_HUNT_ENGINES=1`. Isolation prefers **bwrap**; missing engine → soft-skip, not fake CLEAN pay. Disk caps: `prune_hunt_miner_caches.sh`. PoH mining continues alongside fuzz work. Blake3 lane: **SHARE_STRICT share-PPS** (verified shares); empty finds can fund settlement via **D1 baseline relay** on the public hub. Dig/Hunt hybrid escrow unchanged. Speed honesty vs local LF: [HUNT_VS_LIBFUZZER.md](HUNT_VS_LIBFUZZER.md).

## New miner (Windows)

Windows OOTB = **Dig WASM + PoH mining** only. Hunt coverage engines (libFuzzer/AFL++/bwrap) are **not** installed and are **not** advertised — missing runner → soft-skip, Dig/PoH continue.

1. Download: https://hackme.tech/downloads.html → **HackMe-Setup.exe** (recommended) or portable zip.
2. Run the installer — pool token is **preconfigured**; Setup must include `workerfuzz.exe` (Dig).
3. Launch **HackMe Miner** from the Start menu or desktop shortcut.
4. Dashboard → verify worker connects to `https://hackme.tech/pool/coordinator`.
5. Register payout wallet (`HMC-…`) on the coordinator for your worker ID.

Payout addresses are `HMC-` plus 16 hex (legacy) or 64 hex (long). They are distinct accounts: a long address is never shortened to the first 16 hex. Workers keep sending the legacy form unless `HACKME_MINER_ADDRESS_FORM=long`. An existing short payout lock stays the settlement destination even if the same key later presents its long form.

Smoke checklist (no Hunt engines): `bash scripts/ops/windows_miner_ootb_checklist.sh`.

## New miner (Linux / second PC)

```bash
bash scripts/ops/linux_miner_journey_gate.sh
# WORKER_ID=worker-my-pc-02 WORKER_SMOKE_SEC=90 bash scripts/ops/linux_miner_journey_gate.sh
```

## Verify pool health

```bash
bash scripts/ops/miner_happiness_check.sh
```

## Check progress vs baseline (after 1–2 days)

```bash
bash scripts/ops/compare_baseline_2d.sh
```
