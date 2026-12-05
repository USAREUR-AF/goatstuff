# herd-connector

| Field | Value |
|---|---|
| Status | built: the connector, its tests and its images (`ops/herd-connector/`). Measured: its integration tests against an in-process console and SSH device; goatcore's network-jump VM test runs the published image (gate row J15). Not built: any mode but `ssh` |
| Decisions | goatcore [ADR 1131](https://github.com/usareur-af/goatcore/blob/main/docs/adr/1131-network-jump-class-and-herd-gear-scope.md) (the network-jump class and its reach), [ADR 1280](https://github.com/usareur-af/goatcore/blob/main/docs/adr/1280-a-network-jump-machine-joins-network-jump-alone-and-nothing-reaches-it.md) (how the machine joins) |
| Code | `ops/herd-connector/`; deployed by `ops/ansible/roles/herd-connector/` |

## What it does

A network-jump machine is the only machine allowed to open SSH to a site's
network gear, and nothing on the mesh may connect to it (ADR 1131). The
connector is the process on it that makes that work: it dials the herd console,
holds one WebSocket open, and when the console sends `open` it opens an SSH
shell to the named device and relays the bytes both ways. It listens on no port.

It does not authorize. The console checks the person and their site-scoped
entitlement before it sends `open`; the connector logs the `actor` the frame
carries for attribution and acts on the request.

## Wire protocol v1

JSON text frames on one WebSocket, every session a channel keyed by `sessionId`.
The shapes are herd's, unchanged, so herd's console works with this connector.

| Frame | Direction | Fields |
|---|---|---|
| `hello` | connector to console, first | `version` (1), `spiffeId`, `site`, `version_string` |
| `open` | console to connector | `sessionId`, `host`, `port`, `username`, `mode`, `actor` |
| `data` | both | `sessionId`, `b64` |
| `close` | both | `sessionId`, `reason` |
| `error` | connector to console | `sessionId`, `code` (`unreachable`, `auth_failed`, `hostkey_mismatch`, `refused`, `internal`), `message` |

## Rules it holds (built, each with a test)

| Rule | How |
|---|---|
| The console is authenticated by its exact SPIFFE ID | mutual TLS with go-spiffe, `tlsconfig.AuthorizeID(HERD_CONSOLE_SPIFFE_ID)`; the SVID and bundle come from spiffe-helper's files, read again at each dial, or from the Workload API |
| A device is reached only when it presents its declared host key | known_hosts, one line per device address; the handshake asks only for the declared key's algorithms; an undeclared address or a different key is answered `hostkey_mismatch` |
| One reconnect loop | a connection that ends for any reason is followed by one wait, exponential from 1 s to 1 min with jitter, reset after a connection that lasted 30 s; WebSocket pings end a dead path |
| Every console frame is validated | type, required fields and their types, `sessionId` (1 to 128 of `A-Z a-z 0-9 - _ . :`), `host` an address or DNS name, `port` 1 to 65535, `username` and `mode` with no whitespace, `b64` standard base64 of at most 1 MiB; a bad frame ends only the session it names, with `error` `refused`, and a frame naming no valid session is logged and dropped |
| Keystrokes before the shell is ready are kept | queued in order and written once the shell starts; more than 1 MiB waiting ends the session with `error` `refused` |
| Only `ssh` mode is carried | an interactive shell with a terminal; any other mode is answered `error` `refused`, "mode not supported" |

## Images

`.github/workflows/herd-connector-image.yml` tests the module and builds
`ghcr.io/usareur-af/herd-connector` and `ghcr.io/usareur-af/herd-console-stub`
for amd64 and arm64: static Go binaries with no CGO on distroless static, run as
uid 65532. The stub image is a stand-in console and SSH device for testing a
deployed connector; goatcore's network-jump VM test runs both.
