# Embedded guard WASM

These are the canonical, shipped guard modules for the packs declared in
`../packs.go` (`WasmRelPath`). They are compiled into the binary (`../embedded_packs.go`,
`//go:embed embedded/*.wasm`) so that a Dig naming a `dig_preset` / `guard_pack`
works with **no monorepo tree on disk** — the condition of the standalone
GitHub Marketplace action, which downloads one binary and no repository.

Resolution order in `LoadPackWasmHex`:

1. built artifact present under `tasks/artifacts/security/` → used (authoritative,
   including its symlink-confinement checks);
2. no artifact **and** no `.rs` source on disk → the embedded copy here;
3. no artifact but the `.rs` source is present (a developer tree) → you are asked
   to build it, so an edited source is never masked by a stale embed.

## Regenerating (after editing a guard source)

From the repo root, rebuild each guard from `tasks/sources/security/*.rs` and
copy the result here, then run the embed tests:

```sh
rustup target add wasm32-unknown-unknown
# for each pack source S and artifact name W from packs.go:
#   rustc --target wasm32-unknown-unknown -O --crate-type=cdylib \
#         tasks/sources/security/S.rs -o tasks/artifacts/security/W.wasm
#   cp tasks/artifacts/security/W.wasm internal/fuzzingcli/embedded/W.wasm
go test ./internal/fuzzingcli/ -run 'EmbeddedPacks'
```

`TestEmbeddedPacksResolveAndValidate` validates every embedded module through the
real sandbox gate and fails if any artifact here is not referenced by a pack.
