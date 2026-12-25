**Superseded 2026-12-22:** the published channel is now `0.1.1` stable. The notes below are the pre-0.1.0 blocker log and still describe rc20 artifacts as they were.

# HackMe 0.1.0 stable — remaining blockers (post-rc20, no rc21)

**Verdict (2026-11-26):** **Not ready to tag `0.1.0` stable.** There will be no `rc21` — the channel stays on **`0.1.0-rc20`** and the next cut is `0.1.0` itself, once the blockers below clear.

*(Superseded: the 2026-11-17 verdict recommended shipping an `rc21` first. That cut was dropped; its package has been removed from the apt repo, which now serves `rc20` only.)*

Channel at the time of this log: `0.1.0-rc20`. Current published channel is `0.1.1` (`scripts/release/CURRENT_VERSION`).

## Fixed in this hardening pass (do not regress)

| Item | Gate |
|------|------|
| Windows `workerpoh-opencl.exe` soft-WARN → **fail-closed** | `make_release_bundle.sh` + Inno Setup requires the file |
| Dirty tree / `vcs.modified` only in full pipeline | `assert_clean_release_tree.sh` + bundle `assert_worker_fresh` |
| NVRTC missing while shipping CUDA | bundle **ERROR** (not WARN) |
| `ALLOW_SOFT_PICKUP=1` too easy | needs `HACKME_SOFT_PICKUP_REASON` (≥8); refused when claiming stable |
| Dashboard spendable fallback to local mirror when hub set | honors `hub_prepaid` / `hub_prepaid_unavailable` |
| Wallet chip “Live HMC/USDT” while desk is paper | **Desk mid (soft-launch)** |
| `apt_deb_gate` swallowed with `\|\| true` | fail-closed when `BUILD_DEB=1` |
| No structural stable claim gate | `scripts/tests/stable_readiness_gate.sh` in full release |

## Blockers before tagging `0.1.0` (no `-rc`)

1. **L1 self-update signing (SEC-STABLE-01)** — Scaffold landed: ed25519 `latest.json.sig` sign/verify (`scripts/release/sign_latest_json.sh`, updater `HACKME_UPDATE_SIG_MODE`). **Still open for stable:** flip default from `warn` → `require`, keep signing key only in `.secrets/`, publish `.sig` on every cut, and do not claim signed self-update in notes until `require` is the default.
2. **Money-path E2E green without soft pickup** — **cleared locally (2026-11-17):** pool + hunt + demo hard E2E PASS with `ALLOW_SOFT_PICKUP` unset against live hub (SSH tunnel `HACKME_CHAIN_BASE=http://127.0.0.1:28080` when public TLS flakes). Root fix: register coordinator claim with customer SKU price (not post-fee escrow) + coordinator floor honors `budget_hmc_price`. Proof: `reports/gates/money_path_e2e/{pool,hunt,demo}/VERDICT.json` via `scripts/tests/record_money_path_proof.sh`; gate checks `scripts/tests/lib/money_path_proof.py`.
3. **Exchange soft-launch labeling** — Matching + HMC/SUP custody are GO; site/dashboard/release notes must say **soft-launch desk** (not “live CEX”, not stale “paper/D0”). USDT `HOT_SEND=0` + Soft-MM tape honesty required in public copy. **Progress 2026-11-18:** ticker/index/listing/dashboard/rc20 notes/gate aligned; SPA chrome → SOFT-LAUNCH; residual is SPA redeploy + any remaining archive news.
4. **Release notes + site channel consistency** — `docs/releases/HACKME_0.1.0_RELEASE.md` must exist with soft-launch disclosure; listing/roadmap/downloads must match `CURRENT_VERSION` (avoid stomping parallel site-banner work — coordinate cut).
5. **Treasury payout discipline** — bounty pays only from `HMC-719006d93916ad52` (unchanged ops rule).

## Deferred (acceptable for early stable if labeled)

- Algebraic prepaid mint / `LOCAL_SIGN` break-glasses (lab-only; keep unset on prod)
- `HACKME_ORDERS_ALLOW_LOCAL_FALLBACK` (default off)
- Windows Hunt engines soft-skip (Linux-only coverage path; Dig/PoH OOTB)
- Cosign/minisign on every artifact (apt GPG covers `.deb` path)

## Recommended next version

| Cut | When |
|-----|------|
| **`0.1.0`** | After blockers 1–4 above; `HACKME_CLAIM_STABLE=1 bash scripts/tests/stable_readiness_gate.sh` must PASS |

**Where the gate stands (2026-11-26):** every structural check passes and the money-path
proof is accepted; the only remaining failure is blocker 1 — `HACKME_UPDATE_SIG_MODE`
must default to `require`.

**Do not flip that default first.** Ship the key with a cut, confirm an install can
verify a signature, and only then make `require` the default — otherwise self-update
dies for everyone on the first run.

**Where blocker 1 stands (2026-12-03).** Measured against the live feed, not assumed:

| | |
|---|---|
| `https://hackme.tech/dist/latest.json` | **200** |
| `https://hackme.tech/dist/latest.json.sig` | **200** |
| signature verifies against the committed key | **yes** (`openssl pkeyutl -verify` → Signature Verified Successfully) |
| published `rc20` linux tarball carries `update_hackme_miner.sh` | yes |
| published `rc20` linux tarball carries `hackme_update_ed25519.pub.pem` | **no** |

So the feed is signed and the signing pipeline works end to end. The gap was narrower
than this document previously said: only the key is missing from what ships, and it is
missing because `make_release_bundle.sh` copied the updater and never copied the key.
`inject_updaters_into_dist.sh` did copy it, but only into an already-built tree without
retarring, and it skipped silently when the key was absent.

Fixed now, fail-closed in three places:

- `make_release_bundle.sh` installs the key beside the updater for linux and windows, and
  **exits non-zero** if the key is missing.
- `inject_updaters_into_dist.sh` no longer skips a missing key quietly.
- `run_full_release_local.sh` asserts the key is present in the built `dist/` tree, since
  committing it is not shipping it.
- `stable_readiness_gate.sh` fails the stable claim if the bundle script does not ship it.

Evidence that an install can verify now exists: `scripts/tests/update_sig_require_gate.sh`
builds an install exactly as shipped (updater plus key beside it), runs it against the
real published feed with `HACKME_UPDATE_SIG_MODE=require --dry-run`, and requires the
`ed25519 latest.json.sig ok` line. It also checks the negative — an install with no key
must be refused under `require` — because a gate that only proves the happy path would
pass just as well with verification silently disabled.

**Where blocker 1 stands (2026-12-20).** The source default is already
`HACKME_UPDATE_SIG_MODE:-require`, and `HACKME_CLAIM_STABLE=1 bash scripts/tests/stable_readiness_gate.sh`
for `VERSION=0.1.0` passes structurally. That is not a published cut. The live
`/opt/hackme` updater still defaults to `warn` and has no
`hackme_update_ed25519.pub.pem`. The published feed `latest.json` is still
`0.1.0-rc20`; a shipped-install dry run against an origin copy of that feed
verified the signature, and `require` refused an install with no key. The
published rc20 artifact still does not carry the key, Windows setup is unsigned,
and the Windows lab host is unreachable. Do not tag `0.1.0` on the structural
gate alone.

Public `curl` from the Russian workstation still stalls on Cloudflare for
`https://hackme.tech/apt/install.sh` and apt `InRelease` (0 bytes until the
client timeout). The same workstation downloaded `downloads.html` in full on one
attempt, and the 97 MiB rc20 `.deb` through Cloudflare on another, so the stall
is intermittent. `dl.hackme.tech`, `origin.hackme.tech`, and
`pool-direct.hackme.tech` are DNS-only to `132.243.112.100` and carry a Let's
Encrypt certificate. From that workstation, verified curl finished
`install.sh`, `downloads.html`, `latest.json`, the rc20 `.deb`, and
`https://pool-direct.hackme.tech:18443/health`. Apex and `www` stay proxied.
The fleet coordinator URL stays `http://132.243.112.100:18083` until a canary
TLS rollout. The site is not fully available while the `hackme.tech` curl path
stalls.

Published `HackMe-OS-0.1.0-rc20-amd64.iso` matches `SHA256SUMS-iso.txt`
on the hub, on GitHub, and in the local `dist/` tree
(`f4bb1236b42767cba50cf38f26de2396391285fc76bd39ca8e4c22a336665afc`,
897341440 bytes). Casper layout, xz squashfs, and `filesystem.size`
match. The image predates the 2026-12-19 ISO checks: it has no
`hackme-os-shell.py`, no updater or `hackme_update_ed25519.pub.pem`,
and no installed NVIDIA driver package. `verify_hackme_iso.sh` stops
on the missing shell. Do not republish rc20 to close that gap.

**Where the candidate stands (2026-12-20 evening).** An unpublished
`0.1.0` ISO was built to `/tmp/hackme-010-candidate/dist/release_0.1.0/`
and was not copied over the published rc20 artifacts. Content verify
passed: no Firefox, WebKit shell, updater plus
`hackme_update_ed25519.pub.pem`, `nvidia-dkms-580-open` installed,
proprietary `nvidia-dkms-580` absent. The image version stamp is
`0.1.0`. A QEMU boot reached `kiosk ui ready`, dashboard HTTP 200,
`firefox absent`, and `payout form long`. Public channel files still
say `0.1.0-rc20`.

Isolated customer Hunt on cJSON passed after the desk gate stopped
inheriting the operator hub URL: 4 standard shards, about 2.3–2.8
million execs each, 0 ASAN crashes, customer report `clean`. Hunt
pool smoke and the mixed Dig/Hunt gate passed on this desk with
bwrap isolation relaxed. The Windows lab host is still unreachable,
so install → update → rollback → uninstall has not been rehearsed
on a clean Windows machine. Apex and `www` curl from this
workstation still stall. Do not tag `0.1.0`.

**Where the unpublished candidate and the rc20 key gap stand (2026-12-20 night).**
The unpublished `HackMe-Setup-0.1.0.exe` under `/tmp/hackme-010-candidate` now
matches `SHA256SUMS.txt` and `latest.json`
(`e16e72281bb7742353e9218a652065505186690a90ae236420d692af01c5cd03`,
15323729 bytes). That tree was not copied over published rc20, and
`dist/latest.json` still says `0.1.0-rc20`. The candidate binaries still
predate the later update-verify helper and the key-carry repair.

A published rc20 Linux install, updated by the rc20 updater from a local feed
of that candidate tarball, kept `data/`, installed the require-mode updater,
and left the public key under `lib/`. The new updater verified the local
`latest.json.sig`. Removing the key made `require` fail closed. Published
rc20 artifacts were not rewritten:
linux tar `bc11105e444971c22b5c20e4d00e3afb9a01406e2faa031a0aef2309127b9c91`,
Setup `b6f0283beee87046314ec58b106193f58602c70cca4538e743ffdf4083e0f0da`.

The published rc20 Windows updater copies only binaries. On the Windows lab,
a side tree from the rc20 zip had no key and no signature check. Replacing
only `hackme.exe` with a build from this tree and running `--version` wrote
`hackme_update_ed25519.pub.pem` and replaced the updater. The lab has no
`openssl.exe`. The repaired updater then verified a local signed feed in
`require` mode through `hackme.exe -verify-update-sig`. Removing the key
made that check fail closed. The lab miner on `127.0.0.1:8080` stayed HTTP
200. This side-tree hop is not a clean-VM Setup rehearsal.

Windows Setup remains unsigned. The lab has no `signtool` and no code-signing
certificate in the user or machine store. Do not self-sign Authenticode.

The escrow replay harness now drives `AppendPoHBlock` / `ImportPoHBlock` when
a concrete activation height is set, and a committed height-keyed omission
releases reservations. A recovery scan still retains a selection that has no
committed omission proof. This is not a claim that escrow v2 is complete.

**Where the `39a71f41` candidate hop stands (2026-12-20 night).** An unpublished
bundle was built in `/tmp/hackme-010-src` from `39a71f41` and copied to
`/tmp/hackme-010-candidate-39a71f41`. Setup
`0a1837a3f7a36d34eba7ff3cb2073b782b0d668c1822c133a5edd6d7cd6c8e64`
(15584283 bytes), linux tar
`d20a7ef3bad531e0bece453af96aa9292b42993f1964f54d46f6757fc0f66f21`,
and windows zip
`48d68f8e726f76fa30e9b83557c6f435e1aa309c8afe931f7e166d91658f7fff`
match `SHA256SUMS.txt` and the signed `latest.json`. The payload carries
`hackme-update-verify` and the update key. Setup remains unsigned. This ISO
was not rebuilt in that pass. `dist/latest.json` and the published rc20
hashes stayed unchanged. `dl.hackme.tech` and `origin.hackme.tech` still
serve `0.1.0-rc20`. Apex and `www` curl still stall with 0 bytes.

A published rc20 Linux install hopped to that tarball, kept `data/`, verified
the next feed in `require` mode, refused a missing key, rolled back to rc20,
and hopped forward again. The live Linux miner on `127.0.0.1:8080` stayed
HTTP 200. The rc20 Linux updater does not install `hackme-update-verify`;
that hop verified with openssl.

On the Windows lab, a side tree from the published rc20 zip hopped to the
fresh zip. The rc20 updater copied only binaries. The new `hackme.exe`
`--version` wrote the key and replaced the updater. `require` then verified
through `hackme.exe` because the lab has no openssl and the rc20 updater did
not copy the helper. The same rc20 updater stops every `hackme` process on
the machine, so that side hop stopped the live lab miner. The miner was
started again on `127.0.0.1:8080` and returned HTTP 200, and the OpenCL
worker was started again. A later source fix stops only processes whose
executable lives in the install directory. Silent Setup into
`C:\Users\Public\hackme-setup-39a` installed `0.1.0` with the key and helper,
then uninstall removed `hackme.exe`. The live miner stayed HTTP 200. This is
not a clean-machine install, update, rollback, and uninstall rehearsal. No
clean Windows VM is present. Do not tag `0.1.0`.

**Remaining, in this order:**

1. Cut and publish a release built by the fixed bundle script, so the artifact carries
   the key. There is no `rc21`; the next public cut is `0.1.0` only after the
   operational blockers above are actually closed.
2. Run `bash scripts/tests/update_sig_require_gate.sh` against that published cut.
3. Confirm an existing rc20 install can move onto the new updater and key without
   dying in `require` mode.

Do **not** tag `0.1.0` until those checks and the Windows install/update/rollback
rehearsal are done. Apex and `www` curl from this workstation still stall.

**Where the updater and omission proof stand (2026-12-20 late).** Current
source now installs `hackme-update-verify` on Linux update, fresh install, deb,
and ISO staging. The Linux updater refuses a require-mode payload with no key
before it replaces binaries, and it rechecks the final HTTPS host after
redirects. The Windows zip updater copies `hackme-wasm-check.exe` and the
watchdog, refuses a downgrade, and runs Setup with `/VERYSILENT` and `/DIR`.
The Windows watchdog starts the worker with `HACKME_POOL_COORDINATOR_URL`
from `hackme.env`. `releaseEscrowSelectedOmissionV2` releases a hold only when
the selection key is the height key, that block is stored, and the committed
set omitted the body. A custom key or a missing block keeps the hold. This is
still not a claim that escrow v2 is complete: close and settle stay on the
legacy path.

An unpublished bundle was then rebuilt from `b84c3bb4` into
`/tmp/hackme-010-candidate-b84c3bb4`. Setup
`43a6357ff75e9da5d201ca5120368db75fc0aff07652f4a85831a3d4d7406a37`
(15586447 bytes, certificate table 0), linux tar
`01c20f14a65c4b5181a2ae673bc8e53605ea04091ae146df800707f46334fe9a`,
and windows zip
`954797866cfd28ebdec848cbfdd9381ef38b2834cc20884378a8fe441129d730`
match `SHA256SUMS.txt` and the signed `latest.json`. The payload carries the
new updater. An isolated published rc20 Linux install hopped to that tarball
with the rc20 updater, kept `data/`, and left `hackme-update-verify`
uninstalled, because the rc20 updater still does not copy the helper. The
updater installed by that hop then verified the local feed in `require` mode
and installed the helper. The same tree rolled back to rc20 and hopped
forward again. The live Linux miner on `127.0.0.1:8080` stayed HTTP 200.
Published rc20 artifacts and `dist/latest.json` stayed `0.1.0-rc20`.
Windows Setup is still unsigned. The Windows lab is reachable and is not a
clean machine. This pass did not hop the lab, because the published rc20
Windows updater still stops every HackMe process on the machine. Apex and
`www` curl from this workstation still stall with 0 bytes. `dl.hackme.tech`
still serves `0.1.0-rc20`. Do not tag `0.1.0`.

**Where the eight remaining items stand (2026-12-21).** This is not a claim
that `0.1.0` is ready to tag.

1. Clean Windows install, update, rollback, and uninstall is still open. This
   machine has only the `hackme-linux-guide` VM, no Windows ISO, and the lab
   at `192.168.1.159` did not answer. The lab is not a clean machine and was
   not wiped.
2. Windows Setup is still unsigned. No HackMe Authenticode certificate and no
   `signtool` are present. The unrelated Bitcoin, Litecoin, and CMake sample
   keys are not a HackMe code-signing certificate. Do not self-sign.
3. The safe first hop from published rc20 is `hop_hackme_from_rc20.sh` and
   `hop_hackme_from_rc20.ps1`. Those scripts are not on the public rc20
   channel. An ISO built from `9826b21c` staged the hop script and then
   omitted it from `/opt/hackme`, because chroot install never copied it.
   That ISO must not be published. The chroot now installs the hop script and
   fails closed if it is missing.
4. Linux and Windows updaters restore a leftover `.hackme-update-in-progress`
   marker and roll back when a replace stops. The unpublished ISO updater
   carries that marker.
5. `fuzz_escrow_close_v2` and `fuzz_escrow_settle_v2` exist as separate kinds
   with their own receipts. They stay `unknown_kind` until
   `HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT` is set. Live close and settle
   remain on `fuzz_escrow_close_v1` and `fuzz_settle_v1`. Historical replay is
   unchanged. This is not a claim that escrow v2 is complete.
6. Long-address checks stayed separate from escrow. Local unit tests passed.
   Prepaid still collapses a long address to the short form only for the local
   prepaid key. Live treasury and long-address E2E were not run.
7. The unpublished candidate was rebuilt from `c287bd90` into
   `/tmp/hackme-010-candidate-c287bd90`. Setup
   `9dcaae6d2ef92ccd7641aef520d3c5ab9335d29d168748385d2c44e9920ede24`
   (15600842 bytes, certificate table 0), linux tar
   `78576ebb7dde5122f0f9dde013747202ff1b96c25142eb44c4f8421834de92d5`,
   and windows zip
   `65c28a4b147672fe7561a956904ea1c998050bb343b513fea9b99e078b396648`
   match `SHA256SUMS.txt` and the signed `latest.json`. The deb
   `668153edb3b534edf6fcb25c52d488b4960aee7d4a8f99b909058369d20a4b34`
   and the ISO
   `93b96796eac41dc2a463a82933b5d42d7dcb9032a43c0c41dd92ab57f2ac4f5f`
   both carry `hop_hackme_from_rc20.sh`, `hackme-update-verify`, and the
   update key. The ISO version stamp is `0.1.0`. These artifacts were not
   copied over published rc20. `dist/latest.json`, `dl.hackme.tech`, and
   `origin.hackme.tech` still serve `0.1.0-rc20` commit `01bd3271`. Published
   rc20 Setup sha256 remains
   `b6f0283beee87046314ec58b106193f58602c70cca4538e743ffdf4083e0f0da`.
8. Apex and `www` still resolve to Cloudflare and stay Proxied. From this
   workstation TCP and TLS complete, HTTP/2 returns 0 bytes, and HTTP/1.1
   returns 200 and then stalls after about 2.7 KiB of the homepage. A favicon
   through apex likewise stalls mid-body. `CF-RAY` ends in HKG.
   `origin.hackme.tech` returned the full 16167-byte homepage. The proxy was
   left on. Do not claim the site fully available.

Do not tag `0.1.0`.

**Where the c287 hop and the apex path stand (2026-12-21 morning).** An
isolated published rc20 Linux tree hopped to the unpublished `c287bd90`
candidate through `hop_hackme_from_rc20.sh`. The feed signature verified, the
payload hash matched, `data/` stayed, `hackme-update-verify` and the update key
were installed, and `hackme --version` printed `HackMe 0.1.0`. A second hop
interrupted after the first binary replace restored the rc20 binary and cleared
`.hackme-update-in-progress`. The live Linux miner on `127.0.0.1:8080` stayed
HTTP 200. `dist/latest.json` stayed `0.1.0-rc20`.

The Windows lab still does not answer on `192.168.1.159` or `192.168.1.118`.
No clean Windows VM and no Authenticode certificate are present.

Apex and `www` still stall from this workstation after about 2.7 KiB, with
Cloudflare proxy left on. The same proxied URLs, fetched from the origin VPS,
return the full homepage: apex and `www` 16167 bytes, `exchange.hackme.tech`
4201 bytes. `https://www.cloudflare.com/` from this workstation returns a full
body. Origin gzip of the homepage is 4552 bytes and completes on the VPS.
Cloudflare requests that gzip body and the origin access log records 200.
The stall is on this workstation's path to the proxied `hackme.tech` zone.
It is not an origin outage, and it is not a reason to grey-cloud apex or
`www`. Do not claim the site fully available from this workstation. Do not
tag `0.1.0`.

**Where the gated close/settle producer stands (2026-12-21).** Source now
queues `fuzz_escrow_close_v2` and `fuzz_escrow_settle_v2` only when the next
block is at or above `HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT` and the
campaign has an accepted open-v2 receipt. With that height unset, cancel and
settle still queue the v1 kinds. Tenant prepaid is restored by a local
projection after a close-v2 receipt, not by the close kernel. v1 and v2
settle share one paid-event gate. An `amount_mismatch` reject is requoted
and queued again. At or above a future close/settle height, v1 close and
settle are refused for a campaign that has an open-v2 receipt; below that
height those v1 bodies still replay. Reopen after a close-v2 receipt is
`fuzz_escrow_reopen_v2` on that same height: the kernel debits only the
stored debit account, and a local projection debits prepaid only when this
node credited that claim on the close. A v2 campaign closed by v1 still
reopens through `fuzz_escrow_reopen_v1`. The live hub and follower were
deployed at `911117f75f9f` with the close/settle height unset. Three tenant
Hunt escrows stayed open and the prepaid sum stayed `215212828601`. The
kinds stay unregistered, and this is not a claim that escrow v2 is complete.
Do not set the activation height on the live hub. Do not tag `0.1.0`.

**Where the remaining public blockers stand (2026-12-21 afternoon).**
`https://dl.hackme.tech/dist/hop_hackme_from_rc20.sh`,
`hop_hackme_from_rc20.ps1`, and `hackme_update_ed25519.pub.pem` now return
200. `latest.json` stayed `0.1.0-rc20` commit `01bd3271`, sha256
`8211ab36027eadd6d9cafc28aa25573c3d0e13e46bc3c157c2ed6ee1544356ec`.
A dry-run of the published hop script against that public feed verified
`latest.json.sig` and the rc20 linux hash, then refused the hop because the
published rc20 payload updater does not verify the feed. The isolated rc20
tree stayed `0.1.0-rc20`. The same published script dry-ran against the
signed local `c287bd90` feed and would hop. The live miner on
`127.0.0.1:8080` stayed HTTP 200.

The isolated hub/witness replay harness now covers open, settle, close, and
reopen v2. A separate cutover rehearsal set a future close/settle height on
hub and witness together, imported settle/close/reopen v2, and showed that a
follower with the height unset cannot import the first v2 block. Live
close/settle/reopen height stayed unset on hub and follower. Isolated local
pool coordinator long-address dig, prefix-only refusal, cancel, and prepaid
refund passed with open/close v2 heights unset. The live treasury pool
long-address E2E was not run.

Origin disk was 90% with about 9.1G free. The unused copies
`coordinator_fuzz.db.corrupt-20261204T044601Z` and
`coordinator_fuzz.db.pre_vacuum.20260925T070453Z` were removed, and old
canary logs were gzipped. The last good archive
`hackme-db-20261219T042443Z.tar.gz` stayed. Free space rose to about 14G.
The nightly backup timeout was raised from 3600s to 14400s. A first retry
with `sqlite3 .backup` restarted on the live fuzz WAL and was stopped.
The backup script now snapshots with `VACUUM INTO` and refuses to start
unless the snapshot set plus the free-space reserve fits. The replacement
archive `hackme-db-20261221T122838Z.tar.gz` (654M) finished, and every
database in it passed `quick_check`. Origin disk is 85% with about 14G
free.

Apex and `www` from this workstation still stall. This evening apex timed
out with 0 bytes and `www` returned HTTP 200 with 0 bytes. Origin fetched
the full 16167-byte homepage for both. Cloudflare proxy stayed on. The
Windows lab `192.168.1.118` had no route, and `192.168.1.159` answered ping
while SSH port 22 timed out. No clean Windows VM and no Authenticode
certificate are present. Do not tag `0.1.0`.

**Where Hunt reports and coverage stall stand (2026-12-21 evening).**
Customer Hunt HTML/JSON now carries a run-honesty card: runs left, edges,
engine, sanitizer, isolate if recorded, execs if recorded, harness hash, pin,
and leftover budget when escrow knows it. CLEAN is stated as no crash in this
budget, not a CVE and not a proof. Coordinator Hunt campaigns complete early
when coordinator-proven edges and crashes stop growing after warmup; worker
`edges_touched` is not used. Dig is unchanged. `corpus_delta` stays at 2 MiB.
This source is not deployed. Live close/settle height stayed unset. The
Windows lab is reachable again at `192.168.1.159`. It is still the dirty lab:
no update key beside `C:\HackMe\hackme.exe`, no clang/AFL, and port 8080 was
not serving when checked. Do not tag `0.1.0`.

**Where the Windows lab and Hunt report stand (2026-12-21 later).**
Hunt HTML now describes a native harness and a `native_crash` engine. Missing
execs, isolate, pin, and harness hash stay `not recorded`. CLEAN still means
no crash in this budget. Hub and follower stayed `0.1.0-rc20` /
`911117f75f9f`, tip 653328, close/settle height unset on both node
processes. Prepaid stayed 46 rows / `215212828601`. Three Hunt escrows
stayed open at 47/4000, 346/4000, and 433/4000. Close-v2 and settle-v2
receipts stayed 0. The Windows node is serving again on `127.0.0.1:8080`:
`0.1.0-rc17.4`, schema 18, local tip 0, canonical tip 653322.
`workerpoh-opencl.exe` is running; `workerfuzz.exe` is on disk and not
running. The dashboard still labels the channel rc18, offers Hunt, and
shows the local pool worker at 0 GH/s with claim 401s. There is still no
update key, no clang/AFL, no clean VM, and no Authenticode. This is not a
Windows Hunt rehearsal and not a clean install. Do not hop this lab with
the rc20 updater. Do not tag `0.1.0`.

**Where the isolated gates stand (2026-12-21 later still).**
Hunt reports now also record crash trim, edge-pay mode, coordinator replay,
pin SHA, and harness hash when those facts are in campaign config. Hub sync
marks a Hunt campaign completed when the coordinator reports
`coverage_stalled` with leftover runs. Isolated escrow replay, including the
cutover rehearsal, passed. Isolated long-address coordinator E2E passed.
The live treasury long-address script still refuses. Hub and follower stayed
`0.1.0-rc20` / `911117f75f9f`, tip 653343, close/settle height unset.
Prepaid stayed 46 / `215212828601`. Open Hunts were 47/4000, 347/4000, and
436/4000. This source is still uncommitted and not deployed. Live
close/settle stays v1. Do not tag `0.1.0`.

**Where the Hunt honesty deploy stands (2026-12-21 evening).**
Hub, coordinator, and follower are `0.1.0-rc20` / `fe1775cd8a18`, schema 30,
tip 653351, with the close/settle height unset on both node processes. Open-v2
height stays set. Prepaid stayed 46 / `215212828601`. Close-v2 and settle-v2
receipts stayed 0. The three tenant Hunt escrows stayed open. Coordinator
runs were 47/4000, 348/4000, and 436/4000; the stall tracker recorded the
current coordinator edge peak and did not complete those campaigns. A live
mpack Hunt report now carries the run-honesty card: CLEAN means no crash in
this budget, isolate and execs stay `not recorded`, sanitizer is
`asan+ubsan+lsan`, and leftover budget is recorded. `latest.json` stayed
`0.1.0-rc20` commit `01bd3271`. Nightly backup still uses `VACUUM INTO` with
`MIN_FREE_MB=4000`. Live close/settle stays v1. Do not tag `0.1.0`.

**Where the claim path and updater parser stand (2026-12-21 night).**
Origin `:443` with SNI `hackme.tech` still presents a self-signed leaf.
The source default that pinned `hackme.tech` to `132.243.112.100` made the
current worker client fail TLS with `certificate signed by unknown authority`.
That pin is now opt-in. From this workstation and from the Windows lab,
`https://hackme.tech/pool/coordinator/health` can return 200 while
`POST /api/fuzz/work/claim_batch` times out with 0 bytes. The same claim POST
to `https://pool-direct.hackme.tech:18443` returns 401 immediately. Source
installers and workers now leave the public front when that claim POST does
not finish. Desktop GPU pool start rewrites the public front to
`http://132.243.112.100:18083`, matching the Linux autostart path. Bulk fleet
stays on that cleartext URL. The Linux updater parses `latest.json` with
`python3` when `jq` is absent, and the next package depends include `jq`.
`generate_latest_json.sh` lists rpm and Arch when those files exist. Published
`0.1.0-rc20` artifacts stay unchanged. The published Windows lab worker was
left on `0.1.0-rc20` and pointed at pool-direct. Claim timeouts stopped.
Early claims returned `ghs_priority_defer` until PoH was fresh, then
`no_fuzz_work` with `hunt_capability_required` while Hunt campaigns were
pending. PoH submit stayed ok. Hub and follower stayed `0.1.0-rc20` /
`fe1775cd8a18`, tip 653636, close/settle height unset. This node change is
not deployed. Close/settle height stays unset. Do not tag `0.1.0`. Apex and
`www` stay proxied.

