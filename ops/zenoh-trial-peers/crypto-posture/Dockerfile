# syntax=docker/dockerfile:1.7
# SPDX-License-Identifier: Apache-2.0
#
# goat-crypto-posture container image (ADR 1079).
#
# Same two-stage shape as the sibling fabric-health image. The builder needs
# the aws-lc-rs (non-FIPS) C toolchain; the stage installs cmake and clang
# when the rust-build base lacks them. No embedded identity material: the mTLS
# leaf + key + CA root are bind-mounted at deploy time by the crypto-posture
# Ansible role.

# Base images are build arguments named for their role; the defaults are
# the public images in ops/base-images/ (goatcore docs/design/base-images.md).
ARG BASE_RUST_BUILD=cgr.dev/chainguard/rust:latest-dev@sha256:8cf1eaaf47b69b860f7497252b0446551375cdb850d3dd8b75708a10af457081
ARG BASE_RUNTIME_CC=cgr.dev/chainguard/glibc-dynamic:latest@sha256:a6de5304f0918018c49bb04bc21f39e6ca8495b5dca2db3a4afe2ae85b466763

FROM ${BASE_RUST_BUILD} AS rust-builder
USER root
RUN if ! command -v cmake >/dev/null 2>&1 && command -v apt-get >/dev/null 2>&1; then \
      apt-get update && apt-get install -y --no-install-recommends cmake clang \
      && rm -rf /var/lib/apt/lists/*; \
    fi
WORKDIR /build
COPY Cargo.toml Cargo.lock* ./
# Patched zenoh-link-tls ([patch.crates-io] in Cargo.toml; finding F-614).
COPY vendor ./vendor
RUN mkdir -p src && echo "fn main() {}" > src/main.rs && cargo fetch && rm -rf src
COPY src/ ./src/
RUN cargo build --release --locked

FROM ${BASE_RUNTIME_CC}
WORKDIR /
COPY --from=rust-builder /build/target/release/goat-crypto-posture /usr/local/bin/goat-crypto-posture
ENTRYPOINT ["/usr/local/bin/goat-crypto-posture"]
