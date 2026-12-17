# syntax=docker/dockerfile:1.7
# SPDX-License-Identifier: Apache-2.0
#
# transform-shim container image.
#
# Two-stage build, the rest-pub-bridge shape:
#   1. rust-builder: `cargo build --release --locked` produces the binary.
#   2. Runtime: the runtime-cc base (ops/base-images/, goatcore ADR 1220),
#      the binary and the pack bundle.
#
# The route table and the certificate, key and CA root are mounted at deploy
# time; the image carries no route and no identity material.

ARG BASE_RUST_BUILD=cgr.dev/chainguard/rust:latest-dev@sha256:8cf1eaaf47b69b860f7497252b0446551375cdb850d3dd8b75708a10af457081
ARG BASE_RUNTIME_CC=cgr.dev/chainguard/glibc-dynamic:latest@sha256:a6de5304f0918018c49bb04bc21f39e6ca8495b5dca2db3a4afe2ae85b466763

FROM ${BASE_RUST_BUILD} AS rust-builder
USER root
WORKDIR /build
COPY Cargo.toml Cargo.lock* ./
# Patched zenoh-link-tls ([patch.crates-io] in Cargo.toml; finding F-614).
COPY vendor ./vendor
RUN mkdir -p src && echo "fn main() {}" > src/main.rs && touch src/lib.rs && cargo fetch && rm -rf src
COPY src/ ./src/
RUN cargo build --release --locked

FROM ${BASE_RUNTIME_CC}
WORKDIR /
COPY --from=rust-builder /build/target/release/transform-shim /usr/local/bin/transform-shim
COPY bundle/ /usr/share/transform-shim/bundle/
ENTRYPOINT ["/usr/local/bin/transform-shim"]
