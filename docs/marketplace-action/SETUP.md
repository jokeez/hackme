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
.github/workflows/release.yml   # builds the binary from the monorepo at a tag → release
```

## Prerequisites (one-time, you)

1. **Cut the monorepo `v1` tag.** The live delegate run is done (scan/audit/deep
   settled and refunded correctly), so the paid path is proven. Tag the monorepo at the
   commit that includes the embed change (PR #215):
   ```sh
   git tag -a v1.0.0 -m "hackme-fuzz-action v1.0.0" <sha-with-#215>
   git push origin v1.0.0
   ```
2. **2FA** on the publishing GitHub account (Marketplace requires it).

## Create and seed the repo (you)

3. Create a **public** repo `jokeez/hackme-fuzz-action`.
4. Copy every file from this directory into its root and push to `main`.
   - If the owner is not `jokeez`, edit the two literals in `action.yml`'s download step
     (`jokeez/hackme-fuzz-action` in the release URL) and in `release.yml`
     (`repository: jokeez/hackme`).
5. **Tag the action repo** to fire the release build:
   ```sh
   git tag v1.0.0 && git push origin v1.0.0
   ```
   `release.yml` checks out `jokeez/hackme@v1.0.0`, builds `linux-amd64` + `linux-arm64`,
   writes `SHA256SUMS`, and attaches them to the `v1.0.0` release. Also move/create a
   floating `v1` tag so `@v1` resolves:
   ```sh
   git tag -f v1 v1.0.0 && git push -f origin v1
   ```
   (The action's `binary-version` defaults to `v1`, so the floating tag must have a
   release with assets. Either release `v1` too, or set `binary-version` to the exact
   tag.)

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
- **Keeping binaries current.** Each new monorepo `vX.Y.Z` tag → tag the action repo the
  same and let `release.yml` rebuild. Dependabot in users' repos tracks the tag.
- Until listed, the action already works as `uses: jokeez/hackme-fuzz-action@v1` once the
  repo and release exist; the Marketplace listing only adds discoverability and the
  version dropdown.
