# Customer deliverables — fuzz / security-audit campaigns

What an audit customer should receive after a campaign completes.

## Standard package

| Item | How |
|------|-----|
| **Human summary** | `GET …/report` HTML/JSON — `human_summary`: N runs · coverage · crash-class bugs · “no critical”. Detector spam is **not** in the top. |
| **CI gate (primary)** | `GET …/gate?max_critical=0&max_high=0&min_runs_done=…` — pass/fail + short reasons. Thresholds use **crash-class** counts only (`triage_policy=crash_first`). |
| **Verdict card** | Report field `verdict_card`: runs · crashes · critical · gate PASS/FAIL · money spent. |
| **Crash-first triage** | `top_issues[]` = crash/hang/ASan/memory only; detector/property → `coverage_noise[]` appendix. |
| **Assurance note** | Honest: not proven secure; none found of X at N runs. |
| **Findings, explained** | Per finding: what ran and through which entry point · **the customer's own rule, quoted from their guard's source** · the input in whichever form reads (text, scalar, or hex) · what `check` returned · what that means · one next step. Facts that could not be established are listed as limits, never filled in. |
| **Semantics check** | A finding states the semantics it was produced under (`detector` = a match is the event; `property` = a rejection is). Where the pack's declared semantics and the campaign's disagree, the report says so — **a finding under the wrong semantics is inverted**, and a correct accept would otherwise be reported as a violation. |
| **Triage vs label** | Where the severity label and the triage class disagree, both are shown and the report states that **the triage class is the verdict**. |
| **1-click repro** | Crash-class issues include `repro{input_sha256,input_hex,command,ready}` (gap flagged if incomplete). |
| **Target fingerprint** | `target_fingerprint.wasm_sha256` / `binary_sha256` so the artifact cannot be swapped post-pay. |
| **Baseline diff** | `baseline_diff.available=true` when `config.base_campaign_id`, `baseline_campaign_id`, or `prior_campaign_id` names another campaign, or when an earlier campaign of the same owner and target can be matched. Otherwise, or when that baseline cannot be loaded, the report returns `stub=true` and `available=false`. A stub is not a completed comparison. |
| **Progress pulse** | `GET …/pulse` — ETA + crash vs coverage-noise counts. |
| **Executive CSV** | `GET …/report.csv` with same token. |
| **Proof of Fuzz** (opt-in) | `wizard --public-proof` → `/proof/{id}` + badge (crash-gate only; secrets redacted). |

## Wizard / packs (B2B final)

| Item | Detail |
|------|--------|
| **CLI** | `hackme-fuzzing wizard --pack secrets\|script_bounds\|filter_utf8\|… --package scan\|audit\|deep` |
| **Packages** | scan ~1 HMC/64 · audit ~5/256 · deep ~40/2048 (40/60 escrow) |
| **Pool Deep** | 512 exec/unit local; hub **`HACKME_POOL_EXEC_PER_UNIT_CAP=256`** (code default 64) — sampled + crash-first replay anticheat |
| **coverage_kind** | `wasm_edge_bitmap` @ mem **8192** on instrumented guards (scheduling, not AFL) |

### What the explanation is derived from

Nothing is written by hand per campaign. The rule is read out of the guard's own Rust
source at report time, the semantics is recorded **with the finding** (the campaign config
is gone by the time a report renders), and the input comes from the finding's own detail.

Two things a reader should know about the input:

- It is shown **exactly**. Bytes outside printable ASCII are escaped as `\xNN` rather than
  substituted, so an input copied out of the report reproduces. (Before 2026-12-06 a
  half-binary input could reach the report with invalid bytes replaced by U+FFFD and would
  **not** reproduce; `input_sha256` and the stored artifact were always authoritative.)
- The repro command shows `./guard.wasm`, not the coordinator's artifact path.

Auth: **`X-Hackme-Report-Token`** (issued once at create / `POST …/token`) or admin token.

**Hunt** (separate product): coverage-guided ASAN (libFuzzer fleet · AFL++ Deep) with **50/50** escrow and Hunt reports — not this Dig gate URL shape. Hunt engines are Linux-only. Pay = coordinator-proven showmap edges and/or ASAN crash (CLEAN without delta = floor). CLEAN is not a CVE proof. After a Hunt, the payer token can also fetch `GET /api/fuzz/campaigns/{id}/deliverable`: unique corpus (minimized only after showmap proof), coordinator-rechecked coverage, portable repro, recaptured stack, and crash-class dedup. `portable=true` is refused when proof did not complete. The portable command still needs the campaign `harness.bin`; the payer cannot download harness bytes without the documented lease/admin rule. Worker edges stay untrusted. Private-repo stacks are withheld. Unused escrow refunds to Orders prepaid. Not better than OSS-Fuzz. See [HUNT_COVERAGE_ENGINES.md](HUNT_COVERAGE_ENGINES.md) · [HUNT_ECONOMICS.md](HUNT_ECONOMICS.md) · [FUZZ_PRODUCT_GUIDE.md](FUZZ_PRODUCT_GUIDE.md).

## SLA-style norms (operator-facing)

- Deliver **`customer_report_token`** through a secure channel; treat like a password.
- Rotate token after accidental disclosure (`POST …/token`).
- Align acceptance with **`gate`** (crash-class) before marking **`completed`**.
- Prefer **`min_runs_done`** over finding-count alone.
- Attach **`reports/tests/*/fuzz_*`** directories from internal gates when responding to enterprise diligence requests.
