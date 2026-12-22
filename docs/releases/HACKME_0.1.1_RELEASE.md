# HackMe 0.1.1

**Channel:** `0.1.1` stable · **GitHub:** https://github.com/jokeez/hackme/releases/tag/0.1.1

Patch cut after `0.1.0`. The published `0.1.0` archives stay at their original
hashes. This cut ships the wallet exchange client that fetches the login
challenge over HTTP/1.1, so a long-address login does not stall on HTTP/2.

## Exchange soft-launch (honesty)

- **Desk:** [exchange.hackme.tech](https://exchange.hackme.tech/) — soft-launch matching + HMC/SUP custody. **Not a CEX listing.**
- **Tape:** Soft-MM provides book liquidity — **not organic volume**. Do not read the tape as market demand.
- **USDT:** BSC watch + Didit TM; **`HOT_SEND=0`** — automatic hot withdrawal is off and every send is broadcast manually.
- **BTC hot custody:** HOLD.
- **Reserve:** the desk is small. Treat posted depth as soft-launch depth, not a book you can exit size into.

## What this cut changes

- **Wallet exchange login.** The desktop wallet now fetches the exchange
  challenge and talks to the desk API over HTTP/1.1. The published `0.1.0`
  wallet still uses Go HTTP/2; from some networks that fetch stalled and
  `POST /api/exchange-login/approve` returned `exchange_unreachable`. HTTP/1.1
  challenge answers. Long `HMC-`+64 and short `HMC-`+16 remain distinct
  on-chain accounts. Exchange session IDs stay legacy-16.
- **Upgrade.** A `0.1.0` install updates through the signed `latest.json` feed.
  An `0.1.0-rc20` install still uses `hop_hackme_from_rc20`, which verifies
  `latest.json.sig` before replacing binaries.

## What is not claimed

- **Self-update signatures.** This cut defaults `HACKME_UPDATE_SIG_MODE` to
  `require` and the bundle ships `hackme_update_ed25519.pub.pem` beside the
  updater. The published `0.1.0-rc20` install still defaults to `warn` and has
  no verification key.
- **Windows Authenticode.** `HackMe-Setup-0.1.1.exe` has **no Authenticode
  signature**. There is no HackMe Authenticode certificate and this cut is not
  self-signed. Verify `SHA256SUMS.txt` before you run Setup.
- **Windows Hunt engines.** Dig and PoH work out of the box; Hunt's upstream
  engines are Linux-only and soft-skip on Windows.
- **Windows clean-VM rehearsal.** Setup is built. A clean Windows VM rehearsal
  was not run for this cut.
- **Artifact signing beyond apt.** Packages installed **from the signed apt
  repository** are authenticated by its GPG signature. A `.deb` downloaded from
  the release page is **not** — verify `SHA256SUMS.txt` by hand.
- **Escrow v2 complete.** Open-v2 is live from height `645000`. Close/settle/reopen
  v2 is live from height `655311`. That is not a claim that escrow v2 is finished.
- **Long-address gate closed.** Orders and exchange money paths were proven with
  a long address. The shipped `0.1.0` wallet still needs this HTTP/1.1 client.
  Recheck the downloaded `0.1.1` wallet before treating that gate as closed.
- **HMS storage lane.** The public HMS lane stays prelaunch. This tarball does
  not add a storage worker.

## Artifacts

| Platform | Artifact |
|---|---|
| Windows | `HackMe-Setup-0.1.1.exe` (Miner \| Orders) · portable ZIP |
| Debian/Ubuntu | `hackme-node_0.1.1_amd64.deb` or signed apt |
| Fedora/RHEL | `hackme-node-0.1.1.x86_64.rpm` |
| Arch | `hackme-node-0.1.1-x86_64.pkg.tar.zst` |
| Any Linux | `hackme_0.1.1_linux.tar.gz` |
| HackMe OS | `HackMe-OS-0.1.1-amd64.iso` |
| Fuzzing CLI | `hackme-fuzzing-0.1.1-linux-amd64` · `hackme-fuzzing-0.1.1-windows-amd64.exe` |
| Fuzzing build CLI | `hackme-fuzzing-build-0.1.1-linux-amd64` · `hackme-fuzzing-build-0.1.1-windows-amd64.exe` |

Verify `SHA256SUMS.txt` / `SHA256SUMS-iso.txt` before install.

The Linux and Windows trees ship `pool.miner.token`, the shared coordinator
worker token. Wallet seeds, signing keys and `env.orders` are not in any
package. Every tree and every package carries `hackme_update_ed25519.pub.pem`
beside the updater.

## Upgrade

- Downloads / self-update / `apt install hackme-node`
- Orders: Windows → Orders profile · Linux → `bash start_hackme_orders.sh`
- See [LINUX_PACKAGES.md](../LINUX_PACKAGES.md)

Economics v2 rules are unchanged (live since block 550,000).
