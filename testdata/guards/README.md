# Guard fixtures

Two guards for the same parser, built for `wasm32-unknown-unknown`. They model a real
bug class rather than an arbitrary condition: a record header carries a 2-byte offset
and a 2-byte length into a 4096-byte buffer, and the bounds check is written in the same
width as the fields, so `offset + len` wraps and a span far outside the buffer is
accepted. CWE-190 feeding CWE-125.

| file | what it is |
|---|---|
| `overflow_bounds_check.rs` / `.wasm` | the vulnerable check — returns 1 for inputs the narrow check accepts and the real access would read out of bounds |
| `overflow_bounds_check_fixed.rs` / `.wasm` | the same parser with the check in `u32`, so there is nothing to find |

The `.wasm` files are committed so the test runs without a Rust toolchain. To rebuild:

    rustc --target wasm32-unknown-unknown -O -C strip=symbols -C panic=abort \
      --crate-type=cdylib -o overflow_bounds_check.wasm overflow_bounds_check.rs

A hit needs `offset + len >= 65536` with the wrapped remainder inside the buffer, and
the tag byte equal to 0x5a — about 0.015% of the input space, so finding it is work the
engine has to actually do. `offset=60000 len=5536 tag=0x5a` is one by hand.
