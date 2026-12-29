# Security policy

## Supported versions

Production scope is the **live hub commit** on https://hackme.tech plus **official downloads**. Channel `0.1.1` is the current stable runtime and published installers / ISO. Hub reports may cite the live commit. Miner and desktop reports must verify the official artifact SHA256 on Downloads. Older channels are best effort.

| Version | Supported |
|---------|-----------|
| Live hub commit + `0.1.1` official downloads | Yes |
| `0.1.0` | Yes (first stable; upgrade to 0.1.1 for wallet HTTP/1.1 exchange login) |
| `0.1.0-rc20` | Best effort (upgrade to 0.1.1) |
| `0.1.0-rc19` | Best effort (Economics v2 at block 550,000; upgrade to 0.1.1) |
| `0.1.0-rc18.x` | Best effort — does not know the v2 rules |
| `0.1.0-rc17.4` | Best effort (superseded by rc18) |
| `0.1.0-rc17`–`rc17.3` | Best effort (superseded by rc17.4) |
| `0.1.0-rc16` | Best effort |
| `0.1.0-rc15` | Best effort |
| `0.1.0-rc14x` | Best effort only |
| `0.1.0-rc12w`–`rc11i` | Best effort only |
| Older rc / dev builds | Best effort only |

## Reporting a vulnerability

**Please do not** open public GitHub issues for exploitable security bugs.

1. Email [support@hackme.tech](mailto:support@hackme.tech) with subject `Security report`. There is no web contact form. Channel list: [https://hackme.tech/contacts.html](https://hackme.tech/contacts.html).
2. Include steps to reproduce, impact, and the affected component (hub API, coordinator worker/admin gates, claim signatures, wallet, orders prepaid/escrow, Dig/Hunt, CI Dig/Hunt, exchange login/deposit/trade/withdraw, settlement scripts, official site/deploy).
3. Allow **90 days** coordinated disclosure after a fix is deployed, unless we agree earlier.

We appreciate responsible disclosure.

**Security rewards (HMC):** discretionary bug bounty for valid private reports — see [docs/BUG_BOUNTY.md](docs/BUG_BOUNTY.md) and https://hackme.tech/security-rewards.html. Tier amounts are **maxima** (Informational 0; Low UI/UX 5; Low functional 10; Medium 40; High 100; Critical 200). From December 2026 the monthly cap is **500 HMC** for Low / Medium / Informational. **High and Critical are paid outside the cap.** When that monthly cap is full, accepted capped findings wait until the next month. Rewards are not guaranteed.

Payouts are sent only from treasury `HMC-719006d93916ad52` to the exact lowercase `HMC-`+16 or `HMC-`+64 address the reporter controls. Never from `HMC-91fe007e4036c602` or the hub node wallet. Never truncate. Short and long forms of one key are distinct on-chain accounts.

## Scope

In scope:

- Hub node public APIs (`/api/...` on the live hub)
- Coordinator worker and admin gates, and claim signatures (`/pool/coordinator/...`)
- Official site and deploy
- Wallet
- Orders prepaid / escrow
- Dig / Hunt packages and CI Dig / Hunt
- Exchange at https://exchange.hackme.tech (login, deposit, trade, withdraw)
- Settlement scripts
- Authentication bypass on admin or coordinator routes
- WASM sandbox escape or consensus-breaking PoH behavior

Out of scope (unless chained with the above):

- Social engineering, phishing sites that copy our UI (report to us + hosting provider)
- Miners running outdated forks without checksum verification
- Issues in third-party GPU drivers
- Finding the published **public pool worker token** (`pool.miner.token`) or using it to join the open pool (by design; not an admin token)
- Noticing that pool-direct coordinator HTTP is reachable without TLS (documented low-latency miner path)
- Calling documented public `GET /api/wallet/earnings` / `activity` for arbitrary `HMC-…` addresses (on-chain aggregates)
- Low-hashrate economics disputes (settlement and payout-lock bugs with fund or identity impact stay in scope)
- Vulnerabilities solely in third-party or customer code found by Hunt, unless the bug is in HackMe isolation, escrow, report honesty, or sandbox
- Documented fail-closed Hunt limits, unless bypassed (`hunt_diff` ≤32 frozen inputs, coordinator recheck, pool workers do not run `hunt_diff`, not equivalence; synth needs `synth_include` + `synth_symbol` + `synth_shape`; CLEAN is not a CVE claim; Action v1.2.0 is the node CI-token path, hub payer CI Hunt needs Action v1.2.1 or newer)

A new exploit path on a listed known issue is in scope. Current residuals are dated in [docs/BUG_BOUNTY.md](docs/BUG_BOUNTY.md).

This policy does not claim that escrow v2 or long-address end-to-end migration is complete.

## Hardening references

- [docs/SECURITY.md](docs/SECURITY.md) — threat model
- [docs/SECURITY_AUDIT_REDTEAM.md](docs/SECURITY_AUDIT_REDTEAM.md) — red-team archive
- [docs/BUG_BOUNTY.md](docs/BUG_BOUNTY.md) — reward tiers and reporting rules
- [scripts/ops/public_pool_hardening.env.example](scripts/ops/public_pool_hardening.env.example) — production env template

## Official binaries

Download only from [https://hackme.tech/downloads.html](https://hackme.tech/downloads.html) and verify SHA256 on that page.
