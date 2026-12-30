# OSS CVE Hunt — real upstream ASAN fuzz

## OSS CVE Watch status (August 2026)

**Closed public series:**
- **nghttp2** — 14/14 CLEAN · ledger: https://hackme.tech/reports/oss-cve-watch/
- **libheif** — 14/14 CLEAN · ledger: https://hackme.tech/reports/oss-cve-watch-libheif/

Day runners below remain for **repro / archive export**, not a live social cadence. Feature freeze: do not restart a daily Watch unless there is a new research plan.

## OSS CVE Watch (14-day spotlight · archive runners)

Daily single-repo hunt with public ledger pages (historical workflow):

- Hub: https://hackme.tech/reports/oss-cve-watch/
- Run: `bash scripts/ops/run_oss_cve_watch_day.sh` (see `TARGET=nghttp2` in script)
- Export: `scripts/ops/export_oss_cve_watch_html.py`

Use this for **repro** of a closed ledger day. The wave hunt below is the **batch matrix** across many parsers.

### libFuzzer depth (nghttp2 focus · Days 2–14)

Coverage-guided local hunt — corpus persists between sessions. Day 1 Watch stays mutation; Day 2+ uses libFuzzer.

```bash
# Build once
TARGET=nghttp2 bash scripts/ops/build_oss_libfuzzer.sh

# Night session (8h default, corpus grows)
bash scripts/ops/run_oss_libfuzzer_session.sh
MAX_TIME=3600 bash scripts/ops/run_oss_libfuzzer_session.sh   # 1h test

# Background
setsid bash scripts/ops/run_oss_libfuzzer_session.sh >>logs/nghttp2-libfuzzer.nohup.log 2>&1 &

# OSS CVE Watch Day 2+ publish (optional)
DAY=2 MAX_TIME=7200 bash scripts/ops/run_oss_cve_watch_libfuzzer_day.sh
DAY=2 SKIP_PUBLISH=1 bash scripts/ops/run_oss_cve_watch_libfuzzer_day.sh
```

Corpus: `reports/oss-cve-libfuzzer/nghttp2/corpus/` · Sessions: `.../sessions/` · Latest: `LATEST_SESSION`.

---

| Rule | Why |
|------|-----|
| **One public watch day at a time** | Hub shows Day N only after you export + deploy |
| **Background runs use `SKIP_PUBLISH=1`** | `bash scripts/ops/run_oss_cve_watch_background.sh` keeps reports in `reports/` only |
| **Per day: go deeper OR switch repo** | Day 1–3 nghttp2 depth ramp *or* Day 2 = md4c — pick one story per publish |
| **Manual publish** | `python3 scripts/ops/export_oss_cve_watch_html.py DAY REPORT_DIR` then `deploy_hackme_site.sh` |

Do **not** chain `export_oss_cve_watch_html.py` for multiple days in one night — that defeats the 14-day ledger narrative.

**Deep matrix hunts (day+night, no watch publish):**

```bash
setsid bash scripts/ops/run_oss_cve_deep_daynight.sh >>logs/oss-cve-deep-daynight.nohup.log 2>&1 &
tail -f logs/oss-cve-deep-daynight.nohup.log
```

Queue: duktape → compression → regex → libxml2 → md4c → ranked wave — reports land in `reports/oss-cve/deep-*` only.

---

Tier **oss_cve** runs mutation fuzz on **cloned upstream repos** with stdin ASAN drivers — not WASM excerpt guards.

## Targets

Canonical catalog: `upstream/oss_cve_targets.json` (**68** targets as of **2026-12-06**). Count it from the file rather than trusting this line — it is the number that drifts first.

| Class | Examples |
|-------|----------|
| **Priority 1 (C)** | md4c, cJSON, centijson, … (~28 prio-1 total) |
| **Priority 2–3 (C)** | jsmn, expat, libucl, nghttp2, sheredom, spl, … |
| **Rust Phase A** | `serde_json` (pipeline), **`memchr`** (unsafe SIMD), **`quick_xml`** (unsafe parser) — see [HUNT_RUST_PHASE_A.md](HUNT_RUST_PHASE_A.md) |

Hunt product (escrow / pool / inventory) uses the same catalog via `GET /api/hunt/targets` — [FUZZ_PRODUCT_GUIDE.md](FUZZ_PRODUCT_GUIDE.md) · [HUNT_ECONOMICS.md](HUNT_ECONOMICS.md).

Drivers: `tasks/sources/fuzz/oss/<id>_stdin.c` or `*_stdin.rs` for `language=rust`.

## Run

```bash
# Full hunt (priority 1 parsers, ~60k iter each)
bash scripts/ops/run_oss_cve_hunt.sh

# Fast subset (C)
TARGETS=md4c,cjson BUDGET=10000 TIME_LIMIT=120 bash scripts/ops/run_oss_cve_hunt.sh

# Rust unsafe-shaped (needs rustc +nightly)
TARGETS=memchr,quick_xml BUDGET=5000 TIME_LIMIT=120 bash scripts/ops/run_oss_cve_hunt.sh

# CI gate
bash scripts/ops/oss_cve_gate.sh

# Nightly rotation (2 targets/day)
bash scripts/ops/run_oss_cve_nightly.sh

# Priority-2 sweep
TARGETS=jsmn,mjson,yyjson,parson,jansson,tomlc99,expat BUDGET=50000 TIME_LIMIT=300 bash scripts/ops/run_oss_cve_hunt.sh
```

## Disclosure state (2026-12-06)

The embargo list lives in `scripts/ops/export_oss_cve_html.py` (`hold_disclosure`), not here;
this is a snapshot of it. A hold ends when a **fix lands**, not when a report is closed.

| Target | State |
|--------|-------|
| **cfgpack** | Fixed upstream · report published — [case](https://hackme.tech/reports/oss-cve/cases/cfgpack.html) |
| **centijson** | Fixed upstream · report published, embargo lifted — [case](https://hackme.tech/reports/oss-cve/cases/centijson.html) |
| **libucl** | Closed by maintainer as declined · still reproduces on re-check · held |
| **csonh** | **Held** — unfixed, do not disclose |
| lua, quickjs | Closed, disclosed |

## Verdicts

| Verdict | Meaning |
|---------|---------|
| `CLEAN` | No ASAN crash in budget, and every selected target finished. Publish as a methodology case study only then. CLEAN is not a CVE proof and not a claim that the repository is safe. |
| `INFORMATIONAL` | UBSan-only findings, not CVE-class. |
| `CVE_CANDIDATE` | Crash on real upstream — **HOLD**, responsible disclosure |
| `ERROR` | A selected target failed build or exec. CLEAN is not claimed, even if another target finished with no ASAN crash. |

## Disclosure workflow

1. Minimize crash input in `reports/oss-cve/*/crashes/`
2. Repro with built binary + `echo -ne ... | ./fuzz.bin`
3. Email maintainer (security@ or GitHub advisory)
4. Publish case study only after fix or timeout

# After fix: set status → `fixed`, then `published`, fill `cve_id`, `fix_url`, `show_repro: true` in `upstream/oss_cve_cases.json`, run:

```bash
python3 scripts/ops/export_oss_cve_cases.py
```

Public hub: `web/site/reports/oss-cve/` — case cards without repro until published.

## Depth tier

Campaign config: `"depth_tier": "oss_cve"` — triggers post-WASM upstream hunt on matching `wasm_guard`.
