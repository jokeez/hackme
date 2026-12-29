# hackme-fuzz-action

GitHub Action for HackMe **Dig**: on every PR it builds your guard wasm, runs
it through the **same sandbox gate the pool uses** (`sandbox.ValidateCheckWasm`)
and posts what the Dig order would look like — preset, guard pack, package,
budget, wasm hash — as a sticky PR comment and in the job summary.

> **Status.** Dry-run is the default: nothing is sent and no secret is
> required, so it stays safe on PRs from forks. `gate` and `publish` are
> implemented (see below). Publish spends a capped local Dig on your Orders
> node and is refused unless the event is `workflow_dispatch`, a push to a
> protected branch, or a same-repo PR carrying `publish-label`. Coverage-maximising
> Hunt is intentionally **not** run per PR. Opt-in `hunt-regress` replays a frozen
> corpus on a customer/operator node; CLEAN is corpus smoke, not repository safety.

## Which ref to pin

The examples below say `@<commit-sha>` and mean it literally: replace it with a full
40-character commit SHA, not a branch. This action is a **composite** action that builds
its binary from the source at the ref you pin (`go build ./cmd/hackme-fuzz-action`), so
the ref decides which code runs in your CI — a moving branch would change that under you.

There is no `v1`-style moving tag. To pick a ref:

```sh
# newest commit on the default branch, which is what CI tests on every push
gh api repos/jokeez/hackme/commits/main --jq '.sha'
```

Pinning a release tag also works, but check its date first. As of 2026-12-22 the newest
release is `0.1.1`. `actions/fuzz` plus `cmd/hackme-fuzz-action` can still move on
`main` after a tag. Prefer a recent default-branch SHA when you need the latest action
fixes, and verify the tag you pin actually contains the guards you rely on.

Whatever you pin, Dependabot can keep it current: it understands SHA-pinned actions and
will open PRs to bump them.

## Usage

A ready-to-copy dry-run workflow is in
[`examples/github-actions/hackme-fuzz-dig.yml`](../../examples/github-actions/hackme-fuzz-dig.yml);
the gate example sits beside it. The inline version:

```yaml
# .github/workflows/hackme-dig.yml
name: hackme-dig
on: pull_request

permissions:
  contents: read

jobs:
  dig:
    runs-on: ubuntu-24.04
    permissions:
      contents: read
      pull-requests: write   # sticky comment (read-only on fork PRs → just a warning)
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false
      - uses: jokeez/hackme/actions/fuzz@<commit-sha>
        with:
          source: fuzz/guard.rs     # or: wasm: build/guard.wasm
          language: rust
          guard-pack: overflow_smoke
          package: scan
```

Just check that the pipeline works with a shipped guard:

```yaml
      - uses: jokeez/hackme/actions/fuzz@<commit-sha>
        with:
          dig-preset: scan_smoke
```

Pin the action to a commit SHA, not a branch.

**Do not** run it from `pull_request_target`: that event runs with a
write token against untrusted PR code. Plain `pull_request` is all it needs.

## Gate mode (phase 2, preview)

Wait for a campaign that is already published (by an Orders node, a person,
a separate job) and turn its CI gate into the job result:

```yaml
on: workflow_dispatch   # secrets are not available to fork PRs anyway
jobs:
  gate:
    runs-on: ubuntu-24.04
    steps:
      - uses: jokeez/hackme/actions/fuzz@<commit-sha>
        with:
          mode: gate
          hackme-url: https://your-orders-node.example
          campaign-id: campaign-audit-20261113t...
          report-token: ${{ secrets.HACKME_REPORT_TOKEN }}
          gate-timeout: 45m
```

It polls `pulse` until the campaign is `completed` / `cancelled` / `failed`,
then reads `/gate` with `max_critical` / `max_high` and `min_runs_done`
(default: the full budget). A campaign that is still running never counts
as a pass — it has no findings yet, so its gate would pass trivially. With
the full-budget default, a missing or nonpositive `budget_runs` also fails;
use an explicit `min-runs-done` only when that is the intended policy.
Transient failures on the final `/gate` GET are retried up to four attempts,
spaced by the polling interval and bounded by a separate two-minute timeout.
Authentication errors, missing campaigns and redirects stop immediately. The
report token only reaches the engine through env; URLs must be https
(http only for loopback) and redirects are refused.

Outputs: `gate-pass`, `campaign-status`, `runs-done`, `critical-count`,
`high-count`. The verdict gets its own sticky comment, separate from the
dry-run plan.

## Hunt regression mode (opt-in)

`mode: hunt-regress` POSTs `/api/ci/hunt` on **your Orders node** with a frozen
baseline. It uses the same event guards as publish: `workflow_dispatch`, a
protected-branch push, or a labelled same-repo PR. Fork PRs never start Hunt.
Default mode stays Dig dry-run, so a normal pull request still sends nothing.

Node path: `hackme-url`, `ci-token`, `baseline-id`. Public hub path: `hackme-url`
`https://hackme.tech`, payer `report-token`, `baseline-id`, and a 40-hex `commit`
(default `GITHUB_SHA`). Optional `git-url` is public `https` only. The Action
does not accept pool Hunt, corpus upload, or paid Hunt create. Private trees stay
on the customer node. Pin `v1.2.1` or newer for the hub payer path; `v1.2.0` is
the node path only.

```yaml
on: workflow_dispatch
jobs:
  hunt:
    runs-on: ubuntu-24.04
    steps:
      - uses: jokeez/hackme/actions/fuzz@<commit-sha>
        with:
          mode: hunt-regress
          hackme-url: https://your-orders-node.example
          ci-token: ${{ secrets.HACKME_CI_TOKEN }}
          baseline-id: your-frozen-baseline
```

The job fails closed on a missing token or baseline, HTTP 401/404/409, an
incomplete replay, or a new crash-class, even if `fail-on-reject` is false.
CLEAN is frozen-corpus smoke of those inputs, not a proof that the repository
is safe. Freeze stays admin-only (`POST /api/hunt/regression/baseline`).
Default mode stays Dig dry-run.

## Publish mode (phase 2, preview)

Two targets. `publish-target: node` (the default, described here) creates the order
on a node you run yourself. `publish-target: pool` creates it on the public pool and
bills a prepaid HMC wallet, so there is no node to operate — see
[Publishing to the public pool](#publishing-to-the-public-pool) below.

Creates a real, capped Dig order on **your Orders node** and waits for its
gate. It needs the node's scoped CI token (`HACKME_CI_TOKEN`, endpoint
`POST /api/ci/dig`, see [docs/API.md](../../docs/API.md)) — never the fleet
publish token or the node admin token.

```yaml
on: workflow_dispatch
jobs:
  dig:
    runs-on: ubuntu-24.04
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false
      - uses: jokeez/hackme/actions/fuzz@<commit-sha>
        with:
          mode: publish
          dig-preset: overflow_smoke
          hackme-url: https://your-orders-node.example
          ci-token: ${{ secrets.HACKME_CI_TOKEN }}
          gate-timeout: 45m
```

- **`publish-label` is permission to spend a budget, not a sandbox for untrusted
  code.** A labelled same-repo pull request gets its `source` compiled on your runner
  by `rustc` or `clang`. The compiler is given an allowlisted environment with no
  token in it, because a compiler reads the environment at build time — Rust's `env!`
  bakes a value straight into the wasm this action then uploads, and C's include
  search honours `CPATH`. That closes the credential path, not every other thing
  compiling a contributor's code can do. For a repository that takes patches from
  people you do not trust, build the guard in a separate job that holds no secrets and
  pass the finished `wasm:` to a trusted publish step.
- Runs only on `workflow_dispatch`, a push to a **protected branch** (not a
  protected tag), or a same-repo PR carrying `publish-label`. Fork PRs,
  `pull_request_target` and everything else are refused before any network call.
- The wasm goes through the same pool gate as a dry-run first; a rejected
  wasm is never sent.
- One POST, no retries (it spends escrow). The node picks the package
  budget and enforces hourly/daily/HMC caps.
- By default the node runs the order as a **local Dig** (no pool, no PoH
  order) for every package. Only an operator with `HACKME_CI_ALLOW_POOL=1`
  sends CI orders to the pool, and then prepaid `hubv1` +
  `escrow_fingerprint` apply like on any Orders publish. Start with
  `scan` / `overflow_smoke`.
- The campaign's report token stays inside the engine process — it is
  never written to outputs or logs. Output: `campaign-id` + the gate outputs.

## Publishing to the public pool

`publish-target: pool` removes the node from the picture: the order is created on the
pool with `POST /api/orders/pool/dig` and paid out of the prepaid Orders balance of an
HMC wallet you control.

The pool will not take an order for a wallet without an Ed25519 proof that the caller
holds that wallet — which is exactly the key a CI runner must never have. So CI signs
with a **publish delegate** instead: a second keypair that may do one thing, create a
pool Dig order, under a daily HMC cap you set.

Setting it up is three steps, and only the last one touches CI:

1. **Fund Orders** for your wallet (`POST /api/orders/pool/fund/confirm` with the
   funding transfer, or the Orders page). `GET /api/orders/pool/prepaid` shows the
   spendable balance.
2. **Register a delegate, from your own machine, signing with the wallet.** Generate a
   fresh Ed25519 key, keep the private half for CI, and register the public half:

   ```
   POST /api/orders/pool/delegate
   Authorization: Bearer <orders publish token>
   X-Hackme-Orders-Owner-Ref: <your HMC wallet>
   X-Hackme-Orders-Owner-PubKey / -Sig / -Ts: proof signed by the WALLET key
   {"pubkey_hex": "<delegate public key>", "max_hmc_per_day": 10, "note": "github ci"}
   ```

   `max_hmc_per_day` is required and capped at 50. A delegate cannot register another
   delegate, and registering the wallet's own key is refused — that would just hide the
   wallet key being in CI, which is the thing this avoids.
3. **Put the delegate's private key and the publish token in CI secrets:**

   ```yaml
   on: workflow_dispatch
   jobs:
     dig:
       runs-on: ubuntu-24.04
       steps:
         - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
           with:
             persist-credentials: false
         - uses: jokeez/hackme/actions/fuzz@<commit-sha>
           with:
             mode: publish
             publish-target: pool
             dig-preset: overflow_smoke
             hackme-url: https://hackme.tech
             owner-ref: HMC-your-wallet
             orders-publish-token: ${{ secrets.HACKME_ORDERS_PUBLISH_TOKEN }}
             delegate-key: ${{ secrets.HACKME_ORDERS_DELEGATE_KEY }}
             gate-timeout: 45m
   ```

What this path guarantees:

- **The same event guard as any publish.** `workflow_dispatch`, a protected-branch
  push, or a same-repo PR with `publish-label`. Nothing else, fork PRs included.
- **The balance is checked before the order is sent.** Too little prepaid and the job
  fails with the figures, having sent nothing.
- **A leaked delegate is bounded and revocable.** It can spend at most its daily cap,
  it cannot fund, withdraw, run Hunt, or reach any admin route, and
  `{"pubkey_hex": "…", "revoke": true}` signed by the wallet stops it immediately.
  Spend is summed from an append-only log, so a restart does not reset the cap.
- **A Re-run does not pay twice.** The action sends an `Idempotency-Key` built from the
  repository, `GITHUB_RUN_ID` and the guard hash — the run id, deliberately, and not
  `GITHUB_RUN_ATTEMPT`. If the order was created and the response was lost, the next
  attempt gets the same campaign back with `nothing was charged again` in the log. The
  pool stores only the key hash, the owner and the campaign id; the report token is not
  kept anywhere and a replay mints a fresh one. Editing the guard, changing the package
  or starting a new run is a new order, not a replay.
- **The proof is short-lived.** Each request signs a fresh timestamp inside the pool's
  five-minute window; a captured header is not reusable later.
- **Secrets stay out of argv and out of a dry-run.** Both are passed by environment,
  masked, and unset entirely unless the mode is publish.

## Runner, toolchain and what to do when a job dies

**Runner.** Exercised on `ubuntu-24.04` only — every job in `.github/workflows/fuzz-action.yml`
runs there. Other Linux runners should work; Windows and macOS are untested, and
`dig-preset`/`guard-pack` builds want a POSIX toolchain. A self-hosted runner is fine for
`dry-run`; for `publish` prefer a hosted one, because the job holds a credential that can
spend a budget.

**Toolchain.** The action is composite and builds its own binary from the ref you pin, so
the job needs:

| | |
|---|---|
| Go | taken from this repository's `go.mod` (currently 1.26.12) and installed by the action's own `setup-go` step — you do not add it |
| network | `go build` and `setup-go` both need it; an air-gapped runner will not work |
| `rustup` + `wasm32-unknown-unknown` | added by the action when `language: rust` or when a shipped preset/pack has to be built. Already present on GitHub-hosted Ubuntu images |
| `clang` | only for `language: c` or `cpp`. Present on hosted Ubuntu images |
| `checkout` | pin it yourself with `persist-credentials: false`, as in the examples above |

Nothing else: no Docker, no HackMe binary, no node on the runner.

**When the job times out or the runner dies.** `gate-timeout` bounds the wait, not the
campaign — a campaign the pool accepted keeps running and keeps your budget. The
`campaign-id` output is written **before** the gate starts waiting, so even a job that
later timed out has it in the step outputs and the job summary. To find a campaign after
a job disappeared:

1. Read `campaign-id` from the failed run's step outputs or its summary.
2. If it is not there, nothing was created — the action writes it immediately after the
   order is accepted.
3. Re-run the job. For `publish-target: pool` the `Idempotency-Key` makes that return the
   same campaign rather than ordering again, and the log says
   `nothing was charged again`. For `publish-target: node` there is no idempotency yet, so
   check the node for an existing order before re-running.
4. To wait on it without re-ordering, call the action again with `mode: gate`,
   `campaign-id` and a report token.

**Your own Orders node (`publish-target: node`).** The route is off until you set a token,
and every limit has a default you can lower:

| Env | Default | What it does |
|---|---|---|
| `HACKME_CI_TOKEN` | unset | At least 32 characters, and must differ from the admin and developer tokens. Unset means the route does not exist |
| `HACKME_CI_MAX_PER_HOUR` | 4 | Orders per hour |
| `HACKME_CI_MAX_PER_DAY` | 12 | Orders per day |
| `HACKME_CI_MAX_HMC_PER_DAY` | 10 | HMC per day |
| `HACKME_CI_ALLOW_DEEP` | off | Whether `deep` may be ordered at all |
| `HACKME_CI_ALLOW_POOL` | off | Off means CI orders run as a local Dig on your node. On sends them to the pool, where prepaid `hubv1` and `escrow_fingerprint` apply as for any Orders publish |

Caps count every CI campaign in the window, cancelled and failed ones included, so a CI
loop that keeps breaking burns its own budget instead of retrying for ever. The CI token
reads nothing: results come from the per-campaign report token in the create response.

## Inputs

| Input | Default | |
|---|---|---|
| `wasm` | | Prebuilt guard `.wasm`, relative to the workspace. |
| `source` + `language` | | Single-file guard to compile: `rust` · `c` · `cpp`. |
| `dig-preset` | | Shipped guard: `scan_smoke` `overflow_smoke` `bounds_smoke` `state_smoke` `script_bounds` `secrets` `filter_utf8` `parser_expat`. Can't be combined with `wasm`/`source`. |
| `guard-pack` | | Pack config (input mode, seeds, budgets) applied to your wasm, or run as-is. |
| `package` | preset/pack default, else `scan` | `scan` · `audit` · `deep`. |
| `title` | | Campaign title (control chars stripped, 120 chars max). |
| `mode` | `dry-run` | `dry-run`, `gate`, `publish` or `hunt-regress` (see above). |
| `comment` | `true` | Keep a sticky PR comment updated. |
| `fail-on-reject` | `true` | Fail the job when the gate rejects the wasm or it doesn't build. `hunt-regress` always fails the job on a nonzero result. |
| `hackme-url` | | Gate/publish: node base URL (https). |
| `ci-token` | | Publish: scoped Orders CI token (from a secret). |
| `publish-label` | | Publish: PR label that opts a same-repo PR in. |
| `campaign-id` / `report-token` | | Gate: campaign to wait for and its report token. |
| `gate-timeout` | `30m` | Gate/publish: max wait for the campaign to finish (≤ 6h). |
| `max-critical` / `max-high` | `0` | Gate/publish: allowed crash-class findings. |
| `max-severity-score` | `0` | Gate/publish: the crash-class severity score the job tolerates. `0` fails on **any** crash-class finding, an informational one included — a `guard_violation` is your own predicate reporting the condition you asked it to find, so its severity label is not a reason to wave it through. Raise it to let low-weight findings report without failing the build. |
| `min-runs-done` | `-1` | Gate/publish: required runs, `-1` = full budget. |
| `github-token` | `github.token` | Token for the comment. |

Outputs: `valid`, `source`, `dig-preset`, `guard-pack`, `dig-package`,
`wasm-sha256`, `wasm-bytes`, `plan-path` (plan JSON — the exact
`POST /api/security-audit` body, wasm referenced by hash).

## Writing a guard

WASM ABI v1 ([docs/TASK_LANGUAGES.md](../../docs/TASK_LANGUAGES.md)): export
`check(i64) -> i32` (or `check_bytes(ptr, len) -> i32` + memory for byte
packs), return `1` when the input hits what you are hunting for. Keep Rust
guards `#![no_std]` — the pool cap is **64 KiB**. Example:
[examples/guard.rs](examples/guard.rs).

Build flags match `scripts/build_task_wasm.sh` (Rust additionally gets
`-C strip=symbols -C panic=abort`).

## Security notes

- Every input reaches the scripts through `env`, never `${{ }}` inside `run:`.
- `wasm` / `source` must resolve (symlinks included) inside `$GITHUB_WORKSPACE`;
  the wasm is read with the pool size cap.
- The compiler is exec'd with fixed arguments, no shell.
- The comment only ever edits a comment written by the same identity with the
  marker on its first line; user-controlled text is rendered in neutralised
  code spans.
- Third-party actions are pinned by SHA.

## Engine

The logic lives in [`cmd/hackme-fuzz-action`](../../cmd/hackme-fuzz-action) and
runs locally too:

```sh
go run ./cmd/hackme-fuzz-action -dig-preset scan_smoke
go run ./cmd/hackme-fuzz-action -workspace . -source actions/fuzz/examples/guard.rs -language rust
```

Exit codes: `0` ok · `1` rejected by the gate / build failed · `2` bad inputs.

## Roadmap

1. ✅ Dry-run: build, gate, plan, PR comment.
2. ✅ Publish behind an explicit opt-in through the Orders node's scoped CI
   token; prepaid `hubv1:` + `escrow_fingerprint` only when the node sets
   `HACKME_CI_ALLOW_POOL` — never the shared fleet publish token in a public
   repo (`mode: publish`).
3. ✅ Poll `GET /api/fuzz/campaigns/{id}/gate` and turn `pass` / `reasons[]`
   into the job verdict (`mode: gate`). A running campaign never passes.
4. Hunt via `workflow_dispatch` or a PR label, not on every push.
