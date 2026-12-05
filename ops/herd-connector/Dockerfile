# syntax=docker/dockerfile:1.7
# SPDX-License-Identifier: Apache-2.0
#
# herd-connector and its stand-in console. Static Go binaries (no CGO) on
# distroless static, run as the nonroot user (65532). Build context is this
# directory:
#
#   docker build -t herd-connector ops/herd-connector
#   docker build --target console-stub -t herd-console-stub ops/herd-connector

FROM golang:1.26-bookworm@sha256:ea47ee45f1284d60f9cc09cb2c3bb4f508c256b640bd8bb30342ff13d1adcb52 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY . .
RUN v="$(cat VERSION)" \
    && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$v" -o /out/herd-connector ./cmd/herd-connector \
    && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$v" -o /out/herd-console-stub ./cmd/herd-console-stub

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab AS console-stub
COPY --from=build /out/herd-console-stub /usr/local/bin/herd-console-stub
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/herd-console-stub"]

# The connector is the default target. It listens on nothing, so it exposes
# no port.
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab AS connector
COPY --from=build /out/herd-connector /usr/local/bin/herd-connector
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/herd-connector"]
