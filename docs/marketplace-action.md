# Publishing the Dig action to GitHub Marketplace

Status: **not yet listed.** This is the plan and the one real blocker, written down so the
migration is a known quantity rather than a discovery. Nothing here lists the action — that
is a deliberate, account-level step the owner takes.

## The blocker: Marketplace wants `action.yml` at a repo root

Our action lives at `actions/fuzz/action.yml` inside the HackMe monorepo. Marketplace
requires the metadata file at the **root of its own repository**, one action per repo. The
monorepo root cannot be that. So Marketplace means a **dedicated public repo**, e.g.
`jokeez/hackme-fuzz-action`, with `action.yml` at its root.

## The packaging catch, found before it bit us

The action is composite: it checks out the monorepo source at the pinned ref and runs
`go build ./cmd/hackme-fuzz-action`. A standalone repo has no monorepo source, so the
build step must become a **download of a prebuilt binary** from the standalone repo's own
release. That part is routine.

The catch: the binary is **not self-contained**. Guard packs and presets resolve their
wasm and rust by **relative path under the repo root** — `internal/fuzzingcli/packs.go`
fields `WasmRelPath` / `SourceRelPath` point at `tasks/artifacts/security/*.wasm` and
`tasks/sources/security/*.rs`. Only `internal/fuzzupstream/oss_cve_targets.json` is
`go:embed`-ed. So a user who passes `dig-preset:` or `guard-pack:` needs those data files
present; a user who passes their own `source:` or `wasm:` does not.

Two ways to make the standalone self-contained, in order of preference:

1. **Embed the shipped pack artifacts into the binary (recommended).** Add `go:embed` for
   the handful of `tasks/artifacts/security/*.wasm` that the shipped packs/presets name,
   and have the pack resolver fall back to the embedded copy when the file is absent on
   disk. One monorepo change, and then the single binary is genuinely standalone. This
   also makes the composite action in the monorepo more robust.
2. **Bundle the data files in the release.** Ship the pack `.wasm` (and, for rebuild, the
   `.rs`) next to the binary in the release tarball; the download step unpacks both and
   sets `HACKME_REPO_ROOT` to the unpack dir. No code change, but a bigger release artifact
   and a path to keep in sync.

## The standalone `action.yml`

It is today's `actions/fuzz/action.yml` with exactly two steps changed:

- **Drop** the "Checkout HackMe source" and "Build hackme-fuzz-action" steps.
- **Add** a download step that fetches the release binary for the runner OS/arch, verifies
  its SHA256, and points the later "Dry-run / publish" and "gate" steps at it:

```yaml
    - name: Fetch hackme-fuzz-action binary
      shell: bash
      env:
        HFA_VERSION: ${{ inputs.binary-version || 'v1' }}   # the release to pull
      run: |
        set -euo pipefail
        os=$(uname -s | tr '[:upper:]' '[:lower:]'); arch=$(uname -m)
        case "$arch" in x86_64) arch=amd64;; aarch64|arm64) arch=arm64;; esac
        base="https://github.com/jokeez/hackme-fuzz-action/releases/download/$HFA_VERSION"
        dst="$RUNNER_TEMP/hackme-fuzz-action"
        mkdir -p "$dst"
        curl -fsSL -o "$dst/hackme-fuzz-action" "$base/hackme-fuzz-action-$os-$arch"
        curl -fsSL -o "$dst/sums" "$base/SHA256SUMS"
        ( cd "$dst" && grep "hackme-fuzz-action-$os-$arch\$" sums | sed "s#-$os-$arch##" | sha256sum -c - )
        chmod +x "$dst/hackme-fuzz-action"
```

Keep every `inputs:`, every env mapping and the gate/publish run blocks byte-for-byte from
the monorepo `action.yml` — only the source of the binary changes. The security posture is
unchanged: secrets still arrive by env, are masked, and are unset on the dry-run branch.

## The release workflow (in the standalone repo)

On a tag, build the binary for the supported runners, embed or bundle the pack data per the
choice above, write `SHA256SUMS`, and attach them to the release:

```yaml
name: release
on:
  push: { tags: ['v*'] }
permissions: { contents: write }
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - uses: actions/checkout@<sha>           # this standalone repo
      - uses: actions/setup-go@<sha>
        with: { go-version-file: go.mod }
      - run: |
          set -euo pipefail
          # Build from the monorepo at the matching tag (submodule or go install).
          for t in linux-amd64 linux-arm64; do
            GOOS=${t%-*} GOARCH=${t#*-} go build -trimpath \
              -o dist/hackme-fuzz-action-$t ./cmd/hackme-fuzz-action
          done
          ( cd dist && sha256sum hackme-fuzz-action-* > SHA256SUMS )
      - uses: softprops/action-gh-release@<sha>
        with: { files: dist/* }
```

How the standalone repo gets the monorepo source to build: either a **git submodule** on
the monorepo pinned to the release tag, or `go install hackme/cmd/hackme-fuzz-action@<tag>`
if the module is importable. The submodule is simpler and keeps the build reproducible.

## What only the owner can do (not scriptable here)

1. **Cut the `v1` tag** — do the one live delegate run on the pool first (prove settle and
   refund on a real campaign with test funds, never the production wallet), then tag.
2. **Create the public repo** `jokeez/hackme-fuzz-action` and add the files above.
3. **2FA** on the publishing account and **accept** the Marketplace Developer Agreement.
4. **Submit** the listing from the repo's Releases page ("Publish this Action to the
   Marketplace"), pick the category (Code quality / Security), confirm the `branding:`
   (already `icon: shield, color: green`).

## Sequence

```
live delegate run on the pool  →  v1 tag (monorepo)
        │
        ├─ standalone repo: action.yml (download variant) + release workflow + README
        │        └─ embed or bundle the pack artifacts (prefer embed)
        │
        ├─ push v1 tag on the standalone repo  →  release workflow builds binaries
        │
        └─ submit to Marketplace (2FA + agreement)  →  listed
```

Until then, the action is fully usable as `uses: jokeez/hackme/actions/fuzz@<sha>`;
Marketplace adds discoverability and a version dropdown, not capability.
