# Security policy

## Supported versions

| Version | Supported |
|---------|-----------|
| `0.1.1` | Yes (current stable runtime + published installers / ISO) |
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

1. Contact the operators via [https://hackme.tech/contacts.html](https://hackme.tech/contacts.html).
2. Include steps to reproduce, impact, and affected component (node, coordinator, worker, nginx).
3. Allow reasonable time to patch before any public disclosure.

We appreciate responsible disclosure.

**Security rewards (HMC):** discretionary bug bounty for valid private reports — see [docs/BUG_BOUNTY.md](docs/BUG_BOUNTY.md) and https://hackme.tech/security-rewards.html (typical range **1–200 HMC** per issue, ~200 HMC/month cap, not guaranteed).

## Scope

In scope:

- Remote abuse of node, coordinator, or worker HTTP APIs
- Authentication bypass on admin or coordinator routes
- Wallet / settlement logic flaws on the operator stack
- WASM sandbox escape or consensus-breaking PoH behavior

Out of scope (unless chained with the above):

- Social engineering, phishing sites that copy our UI (report to us + hosting provider)
- Miners running outdated forks without checksum verification
- Issues in third-party GPU drivers
- Finding the published **public pool worker token** (`pool.miner.token`) or using it to join the open pool (by design; not an admin token)
- Noticing that pool-direct coordinator HTTP is reachable without TLS (documented low-latency miner path)
- Calling documented public `GET /api/wallet/earnings` / `activity` for arbitrary `HMC-…` addresses (on-chain aggregates)

## Hardening references

- [docs/SECURITY.md](docs/SECURITY.md) — threat model
- [docs/SECURITY_AUDIT_REDTEAM.md](docs/SECURITY_AUDIT_REDTEAM.md) — red-team notes
- [docs/BUG_BOUNTY.md](docs/BUG_BOUNTY.md) — reward tiers and reporting rules
- [scripts/ops/public_pool_hardening.env.example](scripts/ops/public_pool_hardening.env.example) — production env template

## Official binaries

Download only from [https://hackme.tech/downloads.html](https://hackme.tech/downloads.html) and verify SHA256 on that page.
