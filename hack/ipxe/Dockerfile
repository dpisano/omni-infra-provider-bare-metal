# Builds an amd64 snponly.efi carrying the script placeholder the provider patches.
#
# PKGS_REF is the siderolabs/pkgs commit of the iPXE image pinned in .kres.yaml, and IPXE_REF and
# IPXE_SHA256 are the values in that commit's Pkgfile. Update all three together.
FROM debian:trixie AS build
ARG PKGS_REF=9e21a45
ARG IPXE_REF=91b90344b594198c4f0f4ee49cbbb6713503fb53
ARG IPXE_SHA256=172b764390c253335b452d6f7dbb18e4b5f653497027d7bf28995e099027bd47
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
    binutils-dev binutils-x86-64-linux-gnu ca-certificates curl gcc gcc-x86-64-linux-gnu git \
    libc6-dev libiberty-dev liblzma-dev make patch perl zlib1g-dev
RUN git clone https://github.com/siderolabs/pkgs /pkgs && git -C /pkgs checkout "${PKGS_REF}"
RUN curl -fsSL -o /tmp/ipxe.tar.gz "https://github.com/ipxe/ipxe/archive/${IPXE_REF}.tar.gz" \
    && echo "${IPXE_SHA256}  /tmp/ipxe.tar.gz" | sha256sum -c \
    && mkdir /src && tar -xzf /tmp/ipxe.tar.gz -C /src --strip-components=1 \
    && patch -d /src -p1 < /pkgs/ipxe/patches/https.patch
RUN make -C /src/src -j"$(nproc)" CROSS_COMPILE=x86_64-linux-gnu- ARCH=x86_64 bin-x86_64-efi/snponly.efi \
    EMBED=/pkgs/ipxe/files/ipxe.script VERSION="1.21.1+git+$(echo "${IPXE_REF}" | cut -c1-7)+sidero" GITVERSION="${IPXE_REF}"

FROM scratch
COPY --from=build /src/src/bin-x86_64-efi/snponly.efi /snponly.efi
