# herd-connector

The connector a network-gear jump box runs (goatcore ADR 1131). It dials the
herd console over SPIFFE mutual TLS, keeps one WebSocket open, and opens an SSH
shell to a network device when the console asks. It listens on nothing and
authorizes nothing: the console has checked the person before it sends an
open, and the `actor` it carries is logged for attribution.

Design: [docs/design/herd-connector.md](../../docs/design/herd-connector.md).
Deployed by the `herd-connector` role (`ops/ansible/roles/herd-connector/`).

## Configuration

Environment, as the role renders it:

| Variable | Default | What |
|---|---|---|
| `HERD_CONSOLE_WS_URL` | required | the console, `wss://…/ws/gear-connector` |
| `HERD_CONSOLE_SPIFFE_ID` | required | the one SPIFFE ID the console must present |
| `HERD_CONNECTOR_SITE` | required | the site whose gear this connector reaches |
| `HERD_CONNECTOR_SPIFFE_ID` | none | when set, must equal the ID in the connector's own SVID |
| `HERD_CONNECTOR_CERT`, `HERD_CONNECTOR_KEY`, `HERD_CONNECTOR_CA` | `/run/spiffe/cert.pem`, `key.pem`, `spire-bundle.pem` | the SVID and bundle spiffe-helper writes, read again at each dial |
| `SPIFFE_ENDPOINT_SOCKET` | none | when set, the SVID and bundle come from this Workload API instead of the files |
| `HERD_CONNECTOR_SSH_KEY` | `/etc/herd-connector/ssh_key` | the key it signs in to gear with |
| `SSH_AUTH_SOCK` | none | an SSH agent, used as well as or instead of the key |
| `HERD_CONNECTOR_KNOWN_HOSTS` | `/etc/herd-connector/known_hosts` | each device's declared host key |

## Build and test

```bash
cd ops/herd-connector
go vet ./... && go test -race ./...
docker build -t herd-connector .
docker build --target console-stub -t herd-console-stub .
```

The images are published by `.github/workflows/herd-connector-image.yml`: every
merge to `main` pushes `:sha-<commit>` and `:latest`, and a tag
`herd-connector/v<VERSION>` pushes `:v<VERSION>`. Pin by the index digest.

## Testing a deployed connector

`herd-console-stub` is a stand-in console and SSH device:

```bash
herd-console-stub gen -dir D -console-id spiffe://zagros.example.org/herd/console \
  -connector-id spiffe://zagros.example.org/herd/connector/zagros -target 192.0.2.10:2222
herd-console-stub run -dir D -connector-id spiffe://zagros.example.org/herd/connector/zagros \
  -listen 192.0.2.10:8443 -target-listen 192.0.2.10:2222 -target 192.0.2.10:2222
```

`gen` writes a test CA, both SVIDs, the device's host key and known_hosts line,
and the connector's SSH key. `run` waits for the connector's hello and checks a
shell round trip, a session the device closes, and an unsupported mode refused,
printing PASS or FAIL for each.
