# HackMe Fuzz (Dig) — GitHub Action

[![Marketplace](https://img.shields.io/badge/GitHub%20Marketplace-hackme--fuzz--action-2ea44f?logo=github)](https://github.com/marketplace/actions/hackme-fuzz-dig)
[![Release](https://img.shields.io/github/v/release/jokeez/hackme-fuzz-action?sort=semver)](https://github.com/jokeez/hackme-fuzz-action/releases)
[![License](https://img.shields.io/github/license/jokeez/hackme-fuzz-action)](./LICENSE)

Fuzz your code on every pull request against a **WASM guard** you write, and turn the
result into a CI gate — with **no fuzzing node to run**. The action can plan and publish
a **Dig** order straight to the public HackMe pool, where miners do the fuzzing and you
pay from a prepaid wallet through a **capped delegate key** that is safe to keep in CI.

> **Dig** proves a specific property holds (a guard returns "safe") across many mutated
> inputs. A crash — the guard tripping — is a finding. Default mode stays Dig dry-run.
> Coverage-maximising Hunt is never started on a pull request. Opt-in `hunt-regress`
> replays a frozen corpus on a customer/operator node; CLEAN is corpus smoke, not a
> claim that the repository is safe.

---

## Quick start — dry run, no secrets

The default mode builds your guard, puts it through **the same sandbox gate the pool
uses**, and posts the planned order as a sticky PR comment. It needs no secret and no
node, so it is safe on pull requests from forks.

```yaml
# .github/workflows/hackme-dig.yml
name: hackme-dig
on: [pull_request]
permissions:
  contents: read
  pull-requests: write   # only for the sticky PR comment
jobs:
  dig:
    runs-on: ubuntu-24.04
    steps:
      - uses: actions/checkout@v4
        with: { persist-credentials: false }
      - uses: jokeez/hackme-fuzz-action@v1
        with:
          dig-preset: scan_smoke     # a shipped guard pack, or point at your own:
          # source: ./fuzz/guard.rs  # your Rust guard (compiled to wasm on the runner)
          # wasm:   ./fuzz/guard.wasm # or a prebuilt module
```

Pin a released major (`@v1`) or an exact tag (`@v1.2.1`). Each release ships a prebuilt,
checksum-verified binary; the action downloads the one matching the runner.

---

## The modes

| mode | what it does | needs |
|------|--------------|-------|
| **`dry-run`** (default) | builds + gates the guard, posts the planned Dig as a PR comment. Does not fuzz. | nothing |
| **`gate`** | waits for an already-published campaign and turns its gate into the job result. | node URL, campaign id, report token |
| **`publish`** | creates one capped Dig order and waits for its gate. Two targets below. | see below |
| **`hunt-regress`** | opt-in: POST `/api/ci/hunt` and replay a frozen Hunt baseline. Node path uses the CI token. Public hub path uses the payer report token and a 40-hex commit. | node URL + CI token, or hub URL + report token + commit |

`publish` and `hunt-regress` refuse to run unless the event is a manual dispatch, a push
to a protected branch, or a same-repo pull request carrying your opt-in label — so a
fork PR can never spend and can never start Hunt. Default remains Dig dry-run.

### `hunt-regress` — frozen-corpus Hunt smoke

Node path: point `hackme-url` at a customer/operator node. Required: `hackme-url`, `ci-token`,
`baseline-id`. The node body stays `{ baseline_id, title?, label? }`.

Public hub path: point `hackme-url` at `https://hackme.tech`, pass the payer `report-token`,
`baseline-id`, and a 40-hex `commit` (default `GITHUB_SHA`). Optional `git-url` is public
`https` only. Private trees stay on the customer node. The Action does not upload a corpus,
does not set `pool_distributed`, and does not create a paid Hunt.

An admin freezes the baseline with `POST /api/hunt/regression/baseline`. The CI token
cannot freeze. Missing token or baseline, HTTP 401/404/409, an incomplete replay, or a
new crash-class fails the job even if `fail-on-reject` is false. CLEAN means those
frozen inputs produced no new crash-class. It is not a proof that this repository is safe.

`v1.2.0` ships the node CI-token path only. The public hub payer path needs
`v1.2.1` or newer: that release includes the checksummed binary and the YAML
inputs `commit`, `git-url`, and `report-token` for hub replay. Pin `@v1.2.1`
for the hub path. Default mode stays Dig dry-run. Do not treat `@v1.2.0` as
including the hub payer path.

```yaml
- uses: jokeez/hackme-fuzz-action@v1.2.1
  with:
    mode: hunt-regress
    hackme-url: https://your-orders-node.example
    ci-token: ${{ secrets.HACKME_CI_TOKEN }}
    baseline-id: your-frozen-baseline
```

```yaml
- uses: jokeez/hackme-fuzz-action@v1.2.1
  with:
    mode: hunt-regress
    hackme-url: https://hackme.tech
    report-token: ${{ secrets.HACKME_REPORT_TOKEN }}
    baseline-id: your-frozen-baseline
    commit: ${{ github.sha }}
    # git-url: https://github.com/example/repo.git
```

### `publish-target: node` — your own Orders node
Orders on a HackMe node you run, with a scoped CI token (`ci-token`).

### `publish-target: pool` — the public pool, no node
Orders on the public pool, paid from the prepaid Orders balance of an HMC wallet you
control. Three steps, only the last touches CI:

1. **Fund Orders** for your wallet; `GET /api/orders/pool/prepaid` shows the spendable
   balance.
2. **Register a publish delegate from your own machine, signing with the wallet.**
   Generate a fresh Ed25519 key, keep the private half for CI, register the public half
   with `max_hmc_per_day` (required, capped at 50). A delegate may do nothing but create
   a pool Dig order — it cannot fund, withdraw, run Hunt, or register another delegate,
   and the wallet revokes it with one signed request.
3. **Put the delegate key and publish token in CI secrets:**

   ```yaml
   - uses: jokeez/hackme-fuzz-action@v1
     with:
       mode: publish
       publish-target: pool
       owner-ref: ${{ vars.HACKME_WALLET }}
       orders-publish-token: ${{ secrets.HACKME_ORDERS_PUBLISH_TOKEN }}
       delegate-key: ${{ secrets.HACKME_ORDERS_DELEGATE_KEY }}
       dig-preset: scan_smoke
   ```

The balance is checked before the order is sent, and a re-run does not pay twice
(idempotency on the run id). A leaked delegate spends at most its daily cap.

Full walk-through: **[the fuzz guide](https://hackme.tech/fuzz-guide.html#ci)**.

---

## Inputs (summary)

| input | default | meaning |
|-------|---------|---------|
| `mode` | `dry-run` | `dry-run` \| `gate` \| `publish` \| `hunt-regress` |
| `baseline-id` | – | `hunt-regress`: frozen Hunt baseline on the node |
| `dig-preset` / `guard-pack` | – | a shipped guard pack (e.g. `scan_smoke`) |
| `source` / `wasm` | – | your own guard: Rust source (built on the runner) or a prebuilt module |
| `language` | auto | guard source language (`rust`) |
| `package` | `scan` | Dig package: `scan` \| `audit` \| `deep` |
| `publish-target` | `node` | `node` (your Orders node) \| `pool` (public pool) |
| `max-critical` / `max-high` / `max-severity-score` | `0` | crash-class gate thresholds |
| `min-runs-done` | `-1` | `-1` = budget_runs is a ceiling; a time-boxed package that ran its full window passes. A positive number demands at least that many runs |
| `binary-version` | `v1` | release tag of the binary to download |

The complete input list is in [`action.yml`](./action.yml).

---

## Security notes

- **The action compiles the guard source you point it at on the runner.** Treat a guard
  from an untrusted fork as untrusted code; the opt-in label + same-repo rule keep fork
  PRs from publishing.
- **Secrets travel by environment, are masked, and are unset on the dry-run branch** — a
  dry-run never sees the CI token or the delegate key.
- **The downloaded binary is checksum-verified** against the release `SHA256SUMS` before
  it runs.
- **The delegate key is not a wallet key.** It cannot move money; it can only create a
  capped pool Dig order.

---

## How the binary is distributed

This repository holds the composite `action.yml` and a release workflow. Each tag builds
`hackme-fuzz-action` from the [HackMe monorepo](https://github.com/jokeez/hackme) at the
matching ref and publishes per-OS binaries plus `SHA256SUMS`. The shipped guard packs are
compiled into the binary, so a `dig-preset` / `guard-pack` Dig needs no repository tree on
the runner.

## License

See [LICENSE](./LICENSE). HackMe is developed in the open at
[github.com/jokeez/hackme](https://github.com/jokeez/hackme).
