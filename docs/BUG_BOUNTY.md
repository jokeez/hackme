# Security rewards (bug bounty) — HackMe Network

**Language:** English (public policy)  
**Version:** channel `0.1.1` official downloads, plus the live hub commit on https://hackme.tech  
**Payout asset:** on-chain **HMC** (discretionary, not a token sale or investment)  
**Policy date:** 2026-12-29

---

## Summary

We welcome **private** reports of security issues, exploitable bugs, and high-quality UI/UX problems.  
Rewards are paid in **HMC** after we verify and ship a fix (or document a mitigation).  
Amounts below are **maximum guidelines** for a _single_ accepted report — the team may pay less or decline.

**Report here (do not post 0-days publicly):** email `support@hackme.tech` with subject `Security report`.  
There is no web contact form. Channel list: https://hackme.tech/contacts.html  
**GitHub security policy:** [SECURITY.md](../SECURITY.md)

This page is the standing HackMe program. OSS / season programs (Frost Hash '27, OSS-CVE watches, and similar) have their own pages and budgets. This policy does **not** claim that escrow v2 or long-address end-to-end migration is complete.

---

## Reward tiers (HMC guidelines)

Amounts are **maxima** for one accepted root cause.

| Severity | Examples | Maximum (HMC) |
|----------|----------|----------------|
| **Informational** | Typos in docs, cosmetic CSS, duplicate of a known issue | **0** (thanks / credit only) |
| **Low — UI/UX** | Broken layout, misleading label, wrong link on site (non-phishing) | **5** |
| **Low — functional** | Minor API error message, non-exploitable validation gap | **10** |
| **Medium** | Auth bypass on non-critical route, coordinator leak without fund loss, DoS with clear PoC | **40** |
| **High** | Steal operator token from misconfig PoC, settlement logic bug with fund impact, WASM sandbox escape PoC | **100** |
| **Critical** | Remote drain of treasury/coordinator accrual, consensus break, forge settlement to arbitrary wallet | **200** |

**Monthly program budget (operator discretion):** **500 HMC** per month from December 2026 for Low / Medium / Informational. **High and Critical are paid outside the cap** — a serious finding never waits for next month's budget. November 2026 was a pre-fork hardening month with the cap raised to 1000 HMC.

When the Low / Medium / Informational cap for the month is full, an accepted capped finding **waits until the next month**. It is not declined for lack of budget, and it is not paid from the High / Critical lane.

> HMC has **no guaranteed market price**. Rewards are ecosystem grants, not salary or investment returns.

---

## In scope

Production means the **live hub commit** on https://hackme.tech plus **official downloads** from https://hackme.tech/downloads.html.

Hub reports may cite the live commit. Miner and desktop reports must name an official artifact and verify the SHA256 published on Downloads. Scope is not limited to `0.1.1` installers, and it is not limited to node / coordinator / worker / site.

In-scope surfaces:

- Hub node public APIs under `https://hackme.tech/api/...` (nginx allowlist; other `/api/` paths stay closed)
- Coordinator worker and admin gates, claim signatures, and live coordinator prefixes `https://hackme.tech/pool/coordinator/...`
- Selected node aliases that actually exist under `https://hackme.tech/pool/api/...` (for example `/pool/api/status`, `/pool/api/tx/send`, `/pool/api/address/...`). Unlisted `/pool/api/` paths return 403 and are not a separate product.
- Official static site and deploy of hackme.tech
- Wallet (desktop and HTTP wallet surfaces)
- Orders prepaid and escrow
- Dig / Hunt packages, including Hunt escrow
- CI Dig / Hunt (`POST /api/ci/dig`, `POST /api/ci/hunt`, `POST /api/ci/hunt/baseline`)
- Exchange at https://exchange.hackme.tech — login, deposit, trade, withdraw
- Settlement scripts (`scripts/ops/`)
- Official builds: `hackme-node`, `hackme-coordinator`, `workerpoh`, plus current published names `HackMe-Setup-0.1.1.exe`, `hackme-node_0.1.1_amd64.deb`, `hackme-node-0.1.1.x86_64.rpm`, `hackme-node-0.1.1-x86_64.pkg.tar.zst`, `hackme_0.1.1_linux.tar.gz`, `HackMe-OS-0.1.1-amd64.iso`, `hackme-fuzzing-0.1.1-linux-amd64`, `hackme-fuzzing-0.1.1-windows-amd64.exe`
- WASM sandbox / PoH validation bugs with a reproducible PoC
- Hybrid signer / settlement identity bugs with fund or identity impact

A **new exploit path** on a listed known issue is in scope.

---

## Out of scope

- Phishing or fake domains (report URL — we takedown, no HMC for “finding” a scam copy)
- Social engineering, lost passwords, miner misconfiguration (`WORKER_PAYOUT_MAP` wrong)
- Issues on the dated residual list below, without a **new** exploit path
- Theoretical issues with no PoC, scanner output without impact
- Low-hashrate / “I earned too little” **economics** disputes. Settlement bugs and payout-lock bugs with fund or identity impact stay **in scope**.
- Third-party GPU drivers, OS malware on miner PC
- Testnet/local-only misconfiguration unless it affects production defaults
- **Same-user local access.** A process running as the same OS user as the desktop node can already read that user's `0600` files (wallet seed, admin token file, desktop bootstrap secret) and can call loopback HTTP. Reports that only show same-user file read or same-user loopback use, without crossing a documented gate, follow the local trust model in [SECURITY.md](SECURITY.md). This matches past handling of same-user host access.
- **Cross-user and header-forgery local attacks stay in scope.** Another OS user, a browser on another local port, DNS rebinding, or a local caller that forges `Origin` / `Referer` / `Sec-Fetch-Site` to obtain the admin token or to spend / approve exchange login without the desktop session cookie or admin token is in scope. Past desktop CSRF and empty-Origin Fund Orders reports were paid on that basis.
- **Public pool join token** (`pool.miner.token` in Windows/Linux release bundles, or `https://hackme.tech/dist/pool.miner.token`) — this is the **shared worker credential for the open pool**, not an operator/admin secret. It intentionally authenticates claim/submit only; admin routes reject it.
- **Pool-direct cleartext HTTP** on the published coordinator direct URL (e.g. `:18083`) — intentional low-latency path for miners; TLS termination for browsers is on `https://hackme.tech/pool/…`. Hardening suggestions welcome as Informational, not High.
- **Public wallet ledger metrics** (`GET /api/wallet/earnings`, `GET /api/wallet/activity` with optional `address=`) — documented integrator/explorer aggregates from the on-chain transfer ledger. Separate from `/api/wallet` redaction (which hides operator billing balance, not public flow totals).
- Vulnerabilities **solely** in third-party or customer code found by Hunt, unless the bug is in HackMe isolation, escrow, report honesty, or the sandbox.
- Documented **fail-closed product limits**, unless the limit is bypassed. Current Hunt limits:
  - `hunt_diff` is a coordinator recheck of at most **32** frozen inputs
  - two-commit `hunt_diff` orders need `inputs_hex`
  - pool workers do not run `hunt_diff`
  - `hunt_diff` is not an equivalence proof
  - synth requires `synth_include` + `synth_symbol` + `synth_shape` and does not discover functions or build CMake / Meson / Make projects
  - **CLEAN** is corpus smoke, not a CVE claim
- Published GitHub Action **v1.2.0** is the node / CI-token path only. The hub payer-token path is Action **v1.2.1** or newer (`POST /api/ci/hunt`, `POST /api/ci/hunt/baseline`). Pin v1.2.1 or newer for hub payer CI Hunt. Do not treat v1.2.0 as the hub payer path.

OSS and season programs pay from their own pages: https://hackme.tech/frost-hash-27.html and the OSS-CVE report indexes. They are not this standing bounty.

---

## Known-issue baseline (2026-12-29)

Accepted production residuals. A listed item is out of scope **until** a new exploit path appears.

- Local developer nodes still default to loopback bind. That is not the live hub: https://hackme.tech publishes selected `/api/...` and `/pool/coordinator/...` routes through nginx. The hub API is public, not localhost-only.
- Coordinator state is persisted in SQLite (`data/coordinator.db`). Restart is not an accrual wipe.
- Blake3 PoH v3 is live. The algebraic `7n+13` shortcut is rejected after activation.
- Public read APIs (`/api/status`, `/api/work/stats` without details, and the documented wallet aggregates) remain for transparency.
- Settlement JSON state is file-based on one host, mitigated by `flock`.
- No per-nonce re-verification of a full attempt batch (cost); found-only / sampled recheck policy applies.
- Unsigned claims remain available for miners that have not updated, only from the client IP already recorded for that worker.
- Public pool worker token and pool-direct miner HTTP, as listed above.
- Hunt fail-closed limits listed above.
- HMS storage lane is prelaunch.

Historical red-team notes: [SECURITY_AUDIT_REDTEAM.md](SECURITY_AUDIT_REDTEAM.md). Treat that file as an audit archive; this dated list is bounty law when the two disagree.

---

## How to report

1. Email `support@hackme.tech` with subject `Security report`. Do not use a public GitHub issue.
2. Include:
   - Component (hub API, coordinator, worker, wallet, orders/escrow, Dig/Hunt, CI, exchange, settlement, official site/deploy, or other in-scope surface)
   - Steps to reproduce (commands, HTTP requests). Hub reports: live commit. Miner/desktop reports: official artifact name plus SHA256 from Downloads. Channel `0.1.1` alone is not enough for a hub report.
   - Impact (who loses what)
   - Your **HMC-…** payout address (optional until accepted). Send the exact lowercase `HMC-`+16 hex or `HMC-`+64 hex address you control.
3. Allow **90 days** coordinated disclosure after a fix is deployed, unless we agree earlier. With reporter consent, a short hall note may appear at fix time. Full public write-up stays on the 90-day clock unless agreed earlier.

**Do not** open public GitHub issues for exploitable bugs.

---

## Safe harbor and production test rules

Good-faith research that follows this policy is authorized on the in-scope production surfaces.

- Do not access, copy, or keep data beyond the minimum needed to prove the bug.
- Do not move funds, drain escrow, or send settlement.
- Do not run sustained denial of service.
- Do not touch other customers' campaigns, corpora, or reports.
- Stop when asked.
- One proof is enough. Do not pivot into unrelated systems.

---

## Payment rules

1. **Private first** — public exploit posts may reduce or void reward.
2. **One payout per root cause** — duplicates split at our discretion.
3. **Fix first** — payment after patch is on `main` / production (we notify you).
4. **Payer** — bounty HMC is paid only from the genesis treasury `HMC-719006d93916ad52`. It is never paid from `HMC-91fe007e4036c602` or from the hub node wallet.
5. **Payee address** — we pay the exact lowercase `HMC-`+16 or `HMC-`+64 address the reporter controls. We never truncate a long address to a short one. Short and long forms of one key are **distinct on-chain accounts**; balances are not merged.
6. **Duplicate transfer** — if an accidental second treasury transfer is sent, it is recorded. It is not a second award. We do not claw it back.
7. **HMS prelaunch** — findings in the prelaunch HMS storage lane are credit-only / **0 HMC** until launch, unless a live fund path is affected.
8. **Cap overflow** — accepted Low / Medium / Informational findings wait until the next month when that month's 500 HMC cap is full.
9. **Eligibility** — operators and employees of HackMe are not paid from this program.
10. **KYC** — not required for small HMC grants; large repeats may be limited.
11. **Taxes** — your responsibility.

---

## Hall of fame

With reporter permission we may list alias + severity on https://hackme.tech/security-rewards.html (no obligation). Hall notes can appear at fix time with that consent. Full disclosure remains 90 days after the fix unless agreed earlier.

Hall counters follow the published ledger rows: `stats.total_paid_hmc` equals the sum of finding `paid_hmc`, and `stats.reports_accepted` equals the number of finding rows. Duplicate transfers are not added again.

---

## Official links

| Resource | URL |
|----------|-----|
| Website | https://hackme.tech |
| This policy (site) | https://hackme.tech/security-rewards.html |
| Source | https://github.com/jokeez/hackme |
| Exchange | https://exchange.hackme.tech |
| Bitcointalk ANN | https://bitcointalk.org/index.php?topic=5583373.0 |

---

*Operator reserves the right to change tiers, cap, or pause the program with notice on the website News feed.*
