# Embedded guard WASM

These are the canonical, shipped guard modules for the packs declared in
`../packs.go` (`WasmRelPath`). They are compiled into the binary (`../embedded_packs.go`,
`//go:embed embedded/*.wasm`) so that a Dig naming a `dig_preset` / `guard_pack`
works with **no monorepo tree on disk** — the condition of the standalone
GitHub Marketplace action, which downloads one binary and no repository.

Resolution order in `LoadPackWasmHex`:

1. built artifact present under `tasks/artifacts/security/` → used (authoritative,
   including its symlink-confinement checks);
2. no artifact on disk → the embedded copy here, even when the `.rs` source is
   present. Hub deploy excludes `tasks/artifacts/` and still ships sources, so
   the opt-in `malformed_state` pack must resolve without a local rustc rebuild.

Hub node deploy copies these same `*.wasm` files into
`tasks/artifacts/security/` after rsync. It does not publish unrelated files
from a dirty `tasks/artifacts/` tree.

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
