# syntax=docker/dockerfile:1.7
# SPDX-License-Identifier: Apache-2.0
#
# microscope container image (ADR 1090). Single-stage Rust build →
# distroless runtime-cc base (ops/base-images/, goatcore ADR 1220), mirroring
# crates/stethoscope/Dockerfile (incl. its single-RUN correctness note —
# no stub-warm two-RUN pattern).
#
# Build context is the repo root (render.rs include_str!s the
# design-system CSS):
#   docker build -f crates/microscope/Dockerfile -t microscope .

# Base images are build arguments named for their role; the defaults are
# the public images in ops/base-images/ (goatcore docs/design/base-images.md).
ARG BASE_RUST_BUILD=cgr.dev/chainguard/rust:latest-dev@sha256:8cf1eaaf47b69b860f7497252b0446551375cdb850d3dd8b75708a10af457081
ARG BASE_RUNTIME_CC=cgr.dev/chainguard/glibc-dynamic:latest@sha256:a6de5304f0918018c49bb04bc21f39e6ca8495b5dca2db3a4afe2ae85b466763

# -----------------------------------------------------------------
# Stage 1: rust binary
# -----------------------------------------------------------------
FROM ${BASE_RUST_BUILD} AS rust-builder
USER root
WORKDIR /build

COPY crates/ ./crates/
# crates/Cargo.toml patches zenoh-link-tls to this copy (finding F-614).
COPY vendor/zenoh-link-tls/ ./vendor/zenoh-link-tls/
COPY docs/design-system/colors_and_type.css ./docs/design-system/
COPY docs/design-system/components.css ./docs/design-system/

RUN --mount=type=cache,target=/usr/local/cargo/registry \
    --mount=type=cache,target=/usr/local/cargo/git \
    cd crates && cargo build --release -p microscope \
    && cp target/release/microscope /build/microscope \
    && ls -la /build/microscope

# -----------------------------------------------------------------
# Stage 2: runtime — the distroless runtime-cc base (ops/base-images/)
# -----------------------------------------------------------------
FROM ${BASE_RUNTIME_CC}
COPY --from=rust-builder /build/microscope /usr/local/bin/microscope
EXPOSE 9750
ENTRYPOINT ["/usr/local/bin/microscope"]
