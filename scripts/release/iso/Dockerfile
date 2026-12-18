# Reproducible HackMe Miner ISO build environment.
FROM ubuntu:24.04
RUN DEBIAN_FRONTEND=noninteractive apt-get update \
  && apt-get install -y --no-install-recommends \
    debootstrap squashfs-tools xorriso mtools dosfstools \
    grub-pc-bin grub-efi-amd64-bin \
    ca-certificates rsync curl xz-utils zstd cpio \
    python3 python3-pil fonts-dejavu-core \
  && rm -rf /var/lib/apt/lists/*
ARG CACHEBUST=1
COPY build_inner.sh chroot-install.sh /build/
RUN chmod +x /build/build_inner.sh /build/chroot-install.sh
WORKDIR /build
ENTRYPOINT ["/build/build_inner.sh"]
