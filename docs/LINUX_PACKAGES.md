# Linux packages and Docker

Every release ships the same binaries in several wrappers. All of them install to `/opt/hackme`.
Verify downloads against `SHA256SUMS.txt` next to the files.

| System | File | Install |
|---|---|---|
| Debian / Ubuntu | `hackme-node_<ver>_amd64.deb` | `sudo apt install ./hackme-node_<ver>_amd64.deb` (or the signed apt repo) |
| Fedora / RHEL / openSUSE | `hackme-node-<ver>.x86_64.rpm` | `sudo dnf install ./hackme-node-<ver>.x86_64.rpm` |
| Arch / Manjaro | `hackme-node-<ver>-x86_64.pkg.tar.zst` | `sudo pacman -U hackme-node-<ver>-x86_64.pkg.tar.zst` |
| Any glibc Linux | `hackme_<ver>_linux.tar.gz` | `tar -xzf … && cd linux && bash start_hackme_miner.sh` |

Package versions sort pre-releases before the final release (`0.1.0~rc20` for rpm, `0.1.0rc20` for
pacman), so a later stable release upgrades cleanly.

## Docker (miner)

There is no image on a public registry yet: build it locally from the published Linux tarball
(prebuilt CPU / CUDA / OpenCL workers). The build checks the tarball against `SHA256SUMS.txt`.

```bash
git clone --depth 1 https://github.com/jokeez/hackme && cd hackme
VER=0.1.0-rc20; mkdir -p dist/release_$VER
for f in hackme_${VER}_linux.tar.gz SHA256SUMS.txt; do
  curl -fL -o dist/release_$VER/$f https://dl.hackme.tech/dist/release_$VER/$f
done
VERSION=$VER bash scripts/release/docker/build_miner_image.sh      # → localhost/hackme-miner:$VER

docker run -d --name hackme --restart unless-stopped --stop-timeout 60 \
  --network host --gpus all \
  -v hackme-state:/state localhost/hackme-miner:<ver>
```

The same tarball and checksums are on GitHub Releases if the direct host is unreachable.

The `localhost/` name is deliberate: if the image is missing, Docker fails instead of pulling an
unrelated `hackme/miner` from Docker Hub. Do not run HackMe images from any registry we have not
announced.

- `--network host` keeps the node on `127.0.0.1:8080` exactly like a native install (the dashboard is
  not exposed to the LAN). Set `-e HACKME_PORT=18080` if port 8080 is taken.
- `--gpus all` needs the NVIDIA container toolkit; omit it for CPU-only mining.
- Runs as uid 10001, never root.
- **`/state` holds the wallet key** (`data/node_ed25519.seed`), the chain DB, `.env` and logs.
  Back the volume up — losing it loses the wallet:
  `docker run --rm -v hackme-state:/s -v "$PWD":/b debian tar -czf /b/hackme-state.tgz -C /s .`
- Upgrade: rebuild `localhost/hackme-miner:<new-ver>` from the new tarball, then `docker stop -t 60 hackme && docker rm hackme` and run again with the same volume (`rm -f` kills the node without flushing). There is no public image to `docker pull`.
- Hunt (ASAN/bwrap) needs unprivileged user namespaces, which Docker blocks by default: in the
  container the worker runs Dig + PoH and soft-skips Hunt.

### Orders (B2B customer) in Docker

Same image, Orders profile: a Dig/Hunt campaign node with no pool miner.

```bash
docker run -d --name hackme-orders --restart unless-stopped --stop-timeout 60 \
  --network host -e HACKME_PROFILE=orders -e HACKME_PORT=8081 \
  -v hackme-orders:/state localhost/hackme-miner:<ver>
# dashboard: http://127.0.0.1:8081/#orders
```

- Put the scoped publish token in the volume as `pool.orders.token` (it is copied to
  `config/hackme/pool.orders.token`, mode 600); without it local Dig/Hunt still work.
- `/state` holds the node key, `config/hackme/env.orders` and the chain DB — back it up like the miner volume.
- Toolchain downloads are skipped in the container (`SKIP_TOOLCHAINS=1`); set `-e SKIP_TOOLCHAINS=0` to allow them.

## Orders next to a miner on one machine

Both profiles default to `127.0.0.1:8080`. The Orders launcher refuses to treat a running Miner/desktop
node as the Orders node; run Orders on its own port once and it is remembered in `~/.config/hackme/env.orders`:

```bash
HACKME_ORDERS_PORT=8081 bash /opt/hackme/start_hackme_orders.sh
```

Build locally from a release dir: `VERSION=<ver> bash scripts/release/docker/build_miner_image.sh`
(`DOCKER_BUILD_NETWORK=host` if the default bridge has no DNS).
