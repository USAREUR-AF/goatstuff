# herd-connector

Deploys the herd gear connector on a `NETWORK-JUMP` peer. It dials the herd
console (role `herd`) and carries SSH sessions to network gear at its site
(ADR 1131). It must not run on a mgmt host.

## The image

goatstuff builds the connector from `ops/herd-connector/` and publishes it as
`ghcr.io/usareur-af/herd-connector`, multi-arch (amd64, arm64). A deployment may
use that image or build its own; either way it pins the image by its multi-arch
index digest. The role ships with `herd_connector_image: "PENDING"` and refuses
to deploy until the deployment sets it:

```yaml
herd_connector_image: "ghcr.io/usareur-af/herd-connector:v<version>@sha256:<index-digest>"
```

## What the deployment supplies

| Variable | What |
|---|---|
| `herd_connector_image` | the image, pinned by index digest |
| `herd_connector_console_spiffe_id` | the console's exact SPIFFE ID; the connector accepts no other |
| `herd_connector_site` | the site whose gear this connector reaches (defaults to `site_id`) |
| `herd_connector_cert`, `herd_connector_key`, `herd_connector_ca` | the SVID and trust bundle spiffe-helper writes |
| `herd_connector_ssh_key` | the key the connector signs in to gear with |
| `herd_connector_known_hosts` | each device's declared host key, as known_hosts lines |

The files must exist on the host and be readable by `herd_connector_user`
(65532, the image's nonroot user); the role refuses to deploy otherwise.

## Use

- Default off: `herd_connector_enabled: false`.
- Play: `ops/ansible/herd-connector-deploy.yml`.
- Bring-up: `docs/operations/herd-gear-console-bringup.md`.
- The connector itself: `ops/herd-connector/README.md`.
