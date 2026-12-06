# `scripts/ops` — operator scripts (public repo)

Production and CI-supported helpers only. Lab / one-shot / marathon scripts live under `scripts/local/` on operator machines (`ops/`, `tests/`, `vast/`) — that tree is **gitignored** and is not on GitHub. Spent one-shots that used to live here were deleted rather than archived — recover one from git history (`git log --diff-filter=D -- scripts/ops/`).

## Supported (production / miners)

| Script | Purpose |
|--------|---------|
| `run_pool_health_check.sh` | Pool API + difficulty snapshot |
| `deploy_hackme_site.sh` | Rsync `web/site` to hub + nginx reload |
| `deploy_hackme_node.sh` | Hub node/coordinator deploy |
| `generate_sitemap.sh` | Regenerate `web/site/sitemap.xml` |
| `update_hackme_miner.sh` | Self-update miner (Linux/Win/OS) |
| `download_hackme_release.sh` | Fetch release tarball from hackme.tech |
| Settlement / SUP timers | Scripts in `systemd/` + `docs/internal/OPERATIONS_MONITORING.md` |

Always read the script header before running. Prefer dry-run / gate scripts over destructive ones.

## Canonical lab entry points (tracked)

| Script | Purpose |
|--------|---------|
| `run_bounty_autopilot.sh` | Daily multi-track bounty fuzz (systemd timer) |
| `run_bounty_overnight.sh` | Detached overnight marathon |
| `run_oss_cve_hunt.sh` | ASAN upstream mutation runner |
| `run_oss_cve_nightly.sh` | Nightly rotation (systemd) |
| `run_oss_cve_wave.sh` | Generic wave runner (`WAVE=` + JSON registry) |
| `pool_fuzz_health_fix.sh` | Hub outbox drain + fuzz queue cleanup |
| `d1_baseline_staging_gate.sh` | RFC D1 readiness / dry-soak observer (no live mint) |
| `d1_soak_watch.sh` | Live D1 soak: tip / reject% / unpaid / primary float → `logs/d1-soak/watch.jsonl` |
| `install_d1_soak_watch_user.sh` | User systemd timer (every 30m) for `d1_soak_watch.sh` |

Docs: [../../docs/internal/BOUNTY_AUTOPILOT.md](../../docs/internal/BOUNTY_AUTOPILOT.md) · [../../docs/OSS_CVE_HUNT.md](../../docs/OSS_CVE_HUNT.md)

## Deprecated forwards

| Script | Use instead |
|--------|-------------|
| `start_test_named_fuzz_fleet.sh` | local display fleet (`start_test_named_fleet.sh`, gitignored) |
| `start_local_fair_workers.sh` | `start_local_pool_display_rig.sh` |

## Local-only lab (not on GitHub)

Historical marathons, OSS CVE Watch day scripts, Vast.ai matrix, mega-gates, and VPS one-shots stay on the operator machine under gitignored `scripts/local/`. Never `git add -f` that tree.

Archived notes and verdicts: [`docs/archive/README.md`](../../docs/archive/README.md).

## Dangerous defaults

Scripts that deploy, recover VPS, or `rsync --delete` must stay **operator-only**. Prefer:

```bash
DRY_RUN=1 bash scripts/ops/<script>.sh
```

`prune_oss_cve_reports.sh` defaults to dry-run; use `APPLY=1` to delete.

## Alerting on the hub: Telegram only, never mail

Anything that needs to reach a human from the pool VPS goes through Telegram
(`OPS_ALERT_TG_TOKEN` / `OPS_ALERT_TG_CHAT`, as `ledger_invariant_watch.sh` and
`failed_units_watch.sh` do). Do not add a check that reports by mail, and do not
rely on cron's `MAILTO`.

Local mail delivery on that host has never worked. Checked 2026-12-06: the exim
log and every rotated archive hold **zero** successful deliveries and 522
`retry timeout exceeded`. The hosting panel's config routes every address
through a `local_domains` redirect router whose lookup files
(`/etc/exim4/domains`, `passwd`, `aliases`) are all empty and untouched since
2026-04-27, so delivery fails, the bounce fails too, and the pair is logged as
`Completed` — which is why a glance at the log looks healthy.

`MAILTO=root` is set and 17 root cron jobs run under it, several of them ours.
Their failure output has gone nowhere this whole time. Fixing it means working
inside the panel's mail config and is not done; moving those jobs to systemd
timers is the better path, because `failed_units_watch.sh` already covers the 21
hackme timers and nothing covers cron.

Inbound mail ports (25/465/587/110/143/993/995) are firewalled off and dovecot
is stopped and disabled — no MX record points here and no real user ever logged
in, only brute force. Outbound is unrestricted, which is all Telegram needs.

## Which coordinator URL the fleet should use

Use the HTTPS endpoint:

    COORD_URL=https://hackme.tech/pool/coordinator

It is the documented default in `cmd/workerpoh` and `cmd/workerfuzz`, it carries
every route a worker needs (`/health`, `/api/work/*`, `/api/fuzz/work/*`,
`/api/fuzz/pool/*` — verified 2026-12-06), and it is TLS with a Let's Encrypt
certificate.

Port 18083 (`pool-direct`) is the same coordinator over **cleartext HTTP**, for
operators who deliberately bypass Cloudflare. A worker there sends its bearer
token in the clear on every claim and submit, so anyone on the path can replay
it. Prefer 443. 18443 is the same vhost over TLS, but with a self-signed origin
certificate (`CN=hackme.tech`, self-issued, valid to 2028), so a client has to
skip verification or pin it — which is why it is not a drop-in replacement and
why 18083 is still in use.

What is *not* exposed on the direct ports: the coordinator itself binds
127.0.0.1:18081 and nginx proxies an explicit allowlist of routes, with
`/api/fuzz/pool/settle/outbox` and `.../ack` restricted to loopback. Work routes
require a bearer token — verified from outside, 401 both with no token and with
a wrong one.

A publicly verifiable certificate on the direct port needs an A record for
`pool-direct.hackme.tech` (none exists today) pointing at the host, DNS-only,
since Cloudflare does not proxy 18443.
