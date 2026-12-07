# Setting up jokeez/hackme-fuzz-action and listing it on the Marketplace

> **This is a staging copy.** These files are the seed for the external repo `jokeez/hackme-fuzz-action`; they do not run from the monorepo (the workflow here is inert — it is not under `.github/workflows/`). See [the Marketplace plan](../marketplace-action.md) for the why.


This directory is the **seed** for the standalone action repository. Nothing here
creates a repo or lists anything — these are the files to copy in, plus the exact
sequence. Steps marked **(you)** are account-level and only you can do them.

## What's in this seed

```
action.yml                      # composite action, root of the repo (Marketplace requires this)
comment.sh                      # sticky PR-comment helper the action calls
README.md                       # Marketplace-facing docs (badges, quickstart, pool path)
LICENSE                         # AGPL-3.0, copied from the monorepo
.github/workflows/release.yml   # builds the binary from a pinned monorepo commit → release
```

## Prerequisites (one-time, you)

1. **2FA** on the publishing GitHub account (Marketplace requires it).

> The binary source is **decoupled** from this repo's tag: `release.yml` pins the monorepo
> commit it builds from (`DEFAULT_MONOREPO_REF`, currently the PR #215 merge on
> `jokeez/hackme` main). You do **not** need a matching tag in the monorepo. To ship a new
> source later, bump that SHA (or pass `monorepo_ref` on a manual run). The live delegate
> run is done, so the paid path the binary drives is already proven.

## Create and seed the repo (you)

3. Create a **public** repo `jokeez/hackme-fuzz-action`.
4. Copy every file from this directory into its root and push to `main`.
   - If the owner is not `jokeez`, edit the two literals in `action.yml`'s download step
     (`jokeez/hackme-fuzz-action` in the release URL) and in `release.yml`
     (`repository: jokeez/hackme`).
5. **Tag the action repo** — this is the *only* tag you need, and it both versions the
   action and fires the release build:
   ```sh
   git tag v1.0.0 && git push origin v1.0.0
   ```
   `release.yml` builds `linux-amd64` + `linux-arm64` from the pinned monorepo commit,
   writes `SHA256SUMS`, and publishes them on the `v1.0.0` release. Then move a floating
   `v1` so `@v1` resolves, and release it too (the action's `binary-version` defaults to
   `v1`, so that tag must carry assets):
   ```sh
   git tag -f v1 v1.0.0 && git push -f origin v1
   ```
   A `v1` push re-runs `release.yml`, which uploads the same assets to the `v1` release.

## Verify before listing

6. In a throwaway repo, add the quickstart workflow from `README.md` with
   `uses: jokeez/hackme-fuzz-action@v1` and open a PR. Confirm the dry-run downloads the
   binary, verifies the checksum, builds a shipped `dig-preset` **from the embedded
   bytes** (no monorepo tree), and posts the sticky comment.

## List on the Marketplace (you)

7. On the repo's **Releases** page, open the `v1.0.0` release and choose
   **"Publish this Action to the Marketplace"**.
8. Accept the **GitHub Marketplace Developer Agreement**, pick categories
   (Code quality / Security), confirm the icon/colour (already `shield` / `green` in
   `action.yml`'s `branding:`).

## Notes

- **License.** The action's own code is AGPL-3.0. Users who `uses:` it in their workflow
  do **not** take on AGPL obligations for their own code — AGPL binds redistribution of
  the action itself. Keep the LICENSE as-is unless you want a more permissive licence for
  the wrapper specifically.
- **Keeping binaries current.** To ship a new binary, bump `DEFAULT_MONOREPO_REF` in
  `release.yml` to the new monorepo commit and tag the action repo `vX.Y.Z`; the release
  rebuilds from that commit. Dependabot in users' repos tracks the action tag.
- Until listed, the action already works as `uses: jokeez/hackme-fuzz-action@v1` once the
  repo and release exist; the Marketplace listing only adds discoverability and the
  version dropdown.
