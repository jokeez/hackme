# Cold-start seed corpora

One directory per catalog target, named by the target's sanitized id (the same id the
engine uses for its cache path). When a shard cold-starts a target — no shared libFuzzer
corpus, no claim seeds — it copies these in before falling back to the generic starters.

## Why they exist

The generic cold start is `{}`, `[]`, `null` and a couple of raw bytes. That is a fair
start for the catalog's JSON parsers and a poor one for everything else: to a TOML
parser, a scripting-language VM, an XML reader or an NMEA decoder, `{}` is a syntax
error rejected at the first token, and the fleet has to mutate its way to a single valid
input before coverage can begin.

Measured union edges at the first shard, generic start vs. these seeds (afl-showmap -C,
afl-clang-fast -O1, 2026-12-07):

| target | generic | seeds | |
|---|---|---|---|
| tomlc99 | 39 | 370 | ×9.5 — `{}` is rejected at the first token |
| wren | 1545 | 1917 | +24.1% |

The TOML number is the honest shape of the problem: a parser that rejects the generic
seed immediately shows the fuzzer almost nothing until it stumbles onto valid syntax.

## Rules for a seed

- A seed is a **valid** input: it should parse and exit cleanly, so coverage starts
  inside the target rather than in its error path. Crashing inputs belong in a
  regression corpus, not here.
- Keep them small. The loader caps each file at 64 KiB and reads at most 64 per target,
  smallest first.
- A `README.md` in a target directory is documentation, not a seed; the loader skips it.
- File names do not matter: the engine renames them on the way in, so a name can never
  steer where the bytes are written.

## A seed for a binary format must be the format the driver decodes

Two of the first binary seeds were wrong in a way that `exit 0` hid: an LZ4 *frame*
where the driver calls `LZ4_decompress_safe` (which reads a *block*), and a few arbitrary
bytes for heatshrink where only a real encoder's output decodes. Both "worked" — the
drivers are safe and did not crash — but measured no better than `{}`: the decoder bailed
at the first wrong byte.

| target | generic | wrong seed | correct seed |
|---|---|---|---|
| lz4 | 14 | 15 | 41 |
| heatshrink | 72 | 71 | 94 |
| zlib | 87 | — | 199 |

So for a compressed or packed format, produce the seed with the matching encoder or by
hand against the spec, and **measure it against the generic start** before committing it.
A seed that does not decode is worse than none: it takes a corpus slot and buys nothing.
The committed binary seeds are verified — zlib/gzip via the standard library, CBOR and
MessagePack decoded back to their values, tar opened by `tarfile`, LZ4 and heatshrink by
coverage against their real decoders.

## Adding a target

Make a directory named for the target id (see `internal/fuzzupstream/oss_cve_targets.json`)
and drop in a handful of valid inputs that exercise distinct grammar — a plain case, a
nested one, each major value type, the awkward corners. A dozen good seeds are worth more
than a hundred near-duplicates.
