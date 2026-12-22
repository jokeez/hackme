# HackMe 0.1.0

**Channel:** `0.1.0` · **GitHub:** https://github.com/jokeez/hackme/releases/tag/0.1.0

First release without an `-rc` suffix. The chain, the pool and the fuzzing
marketplace have been live throughout; what changes here is that the release
claims to be stable, so this page says plainly what is and is not finished.

## Exchange soft-launch (honesty)

- **Desk:** [exchange.hackme.tech](https://exchange.hackme.tech/) — soft-launch matching + HMC/SUP custody. **Not a CEX listing.**
- **Tape:** Soft-MM provides book liquidity — **not organic volume**. Do not read the tape as market demand.
- **USDT:** BSC watch + Didit TM; **`HOT_SEND=0`** — automatic hot withdrawal is off and every send is broadcast manually.
- **BTC hot custody:** HOLD.
- **Reserve:** the desk is small. Treat posted depth as soft-launch depth, not a book you can exit size into.

## What is not claimed

- **Self-update signatures.** This `0.1.0` cut defaults
  `HACKME_UPDATE_SIG_MODE` to `require` and the bundle ships
  `hackme_update_ed25519.pub.pem` beside the updater. The published `0.1.0-rc20`
  install is different: its updater still defaults to `warn`, and that install
  has no verification key. Do not describe the live rc20 fleet as fail-closed
  signed self-update. The first hop off rc20 uses `hop_hackme_from_rc20`, which
  verifies `latest.json.sig` before replacing binaries.
- **Windows Authenticode.** `HackMe-Setup-0.1.0.exe` has **no Authenticode
  signature**. There is no HackMe Authenticode certificate and this cut is not
  self-signed. Verify `SHA256SUMS.txt` before you run Setup.
- **Windows Hunt engines.** Dig and PoH work out of the box; Hunt's upstream
  engines are Linux-only and soft-skip on Windows.
- **Artifact signing beyond apt.** Packages installed **from the signed apt
  repository** are authenticated by its GPG signature. A `.deb` downloaded from
  the release page and installed with `apt install ./hackme-node_0.1.0_amd64.deb`
  is **not** — nothing authenticates that file but its checksum. There is no
  cosign or minisign on every artifact; verify `SHA256SUMS.txt` by hand.

## Ledger and payouts

- **Circulating supply is what accounts hold**, plus the HMC this chain holds in
  escrow — both pools: the order escrow counter and open campaign escrow — no
  longer `minted - burned`. The two differ by 61.48985163 HMC because the
  pre-Economics-v2 order path incremented the burn counter without debiting a
  balance. That is a counter over-report, not missing coin, and the explorer now
  names it instead of quietly publishing a lower number.
- **Campaign escrow counts as held coin.** Funding a campaign debits an account
  and parks the units in `fuzz_campaign_escrow`, but the supply figure only knew
  about the order escrow counter, so a funded campaign read as coin that had
  vanished. Funding one 18 HMC Hunt campaign on 2026-12-03 moved the ledger
  invariant by exactly that amount and the hourly watch failed for eleven hours
  over money sitting safely in escrow. Both the published figure and the
  invariant now include open campaign escrow, and the invariant holds at its
  baseline to the unit again.
- **SUP transfer fees are booked.** The burn share of each SUP transfer fee was
  destroyed without being counted (300 units a transfer), so held SUP drifted
  below `minted - burned` for as long as SUP transfers have existed. Fixed; the
  gap it had already opened is frozen as a baseline, and the invariant check
  alarms on any new movement.
- **All three asset identities are checked on a timer** — HMC, SUP and HMS — and
  the check fails loudly rather than passing silently on a missing counter.

## Security fixes since rc20

- **`HACKME_HUNT_HARNESS_REQUIRE_TLS=1` did nothing.** The check was inverted, so
  the only value that refused plain-http harness fetches was `0` — which reads
  like turning the requirement off. Anyone who hardened the harness the obvious
  way got silence.
- **Dashboard attribute escaping.** `escapeHtml` escaped `&`, `<` and `>` but not
  quotes, and its output is used inside `title=`, `value=` and `data-*`
  attributes in 37 places. A quote in a chain address, worker id or
  customer-supplied campaign title could close the attribute and add an event
  handler, in a console that holds admin-authenticated API access.
- **CUDA PoH silently under-scanned.** A search for more than 2^26 nonces was
  clamped to 2^26 and reported nothing about it, so a caller that trusted the
  result believed the whole range had been searched. The worker never exceeded
  the clamp in practice, so the trap was armed rather than sprung.
- Dead developer-auth helpers that delegated to a fail-open admin check were
  removed before someone reached for the natural-sounding name.

## Performance

- **Upstream fuzz hunt: 92 → 12,795 exec/s** on the same target, same verdict.
  One process per input was costing ~5.6 ms of spawn and sanitizer init for
  ~0.6 ms of parsing — roughly 89% of every hunt hour. The 63 C drivers are
  wrapped generically with no change to their sources. Crashes are still
  classified by the one-shot path, so nothing is reported from batch mode alone.
- **OpenCL PoH: +13%** (4.85 → 5.51 GH/s on an RTX 5060 Ti, full scan). CUDA
  reaches 7.44 GH/s on the same GPU; the difference is the NVIDIA OpenCL compiler
  against NVRTC, not the kernel source, which is character-identical.
- **`blake3bench` no longer inflates its own numbers.** It divided the requested
  batch by the wall clock while the search stopped at the first hit, so a 2^30
  batch "measured" 35.7 GH/s having hashed 2^26 nonces. It now reports what was
  scanned, says when a run stopped early, and prints a median with the spread.

## Artifacts

| Platform | Artifact |
|---|---|
| Windows | `HackMe-Setup-0.1.0.exe` (Miner \| Orders) · portable ZIP |
| Debian/Ubuntu | `hackme-node_0.1.0_amd64.deb` or signed apt |
| Fedora/RHEL | `hackme-node-0.1.0.x86_64.rpm` |
| Arch | `hackme-node-0.1.0-x86_64.pkg.tar.zst` |
| Any Linux | `hackme_0.1.0_linux.tar.gz` |
| HackMe OS | `HackMe-OS-0.1.0-amd64.iso` |
| Fuzzing CLI | `hackme-fuzzing-0.1.0-linux-amd64` · `hackme-fuzzing-0.1.0-windows-amd64.exe` |
| Fuzzing build CLI | `hackme-fuzzing-build-0.1.0-linux-amd64` · `hackme-fuzzing-build-0.1.0-windows-amd64.exe` |

Verify `SHA256SUMS.txt` / `SHA256SUMS-iso.txt` before install.

**What the archives do contain.** The Linux and Windows trees ship
`pool.miner.token`, the shared coordinator worker token, so a fresh install can
join the public pool without being handed a secret first. It is a low-privilege
submit token and it sits in a public download, so treat it as public: it is not a
per-user credential and not an admin token. Wallet seeds, signing keys and
`env.orders` are **not** in any package — those live in the user home
(`chmod 600`) and are generated locally.

Every tree and every package carries `hackme_update_ed25519.pub.pem` beside the
updater, including the `.deb`, `.rpm` and Arch packages, which are staged
separately from the tarball. The release build fails if any of them is missing it,
because the updater resolves that key from disk and never fetches it.

## Upgrade

- Downloads / self-update / `apt install hackme-node`
- Orders: Windows → Orders profile · Linux → `bash start_hackme_orders.sh`
- See [LINUX_PACKAGES.md](../LINUX_PACKAGES.md)

Economics v2 rules are unchanged (live since block 550,000; first shipped in
0.1.0-rc19).
