# herd

Deploys the herd bearer-gear console on a mgmt host, behind the goat
oauth2-proxy fence and Traefik (ADR 1131). The SSH egress is not deployed here;
it belongs to a separate `NETWORK-JUMP` peer (role `herd-connector`).

## The image is not public

The herd image is built from a repository that is not published, and no public
image of it exists. This role ships with `herd_image: "PENDING"` and refuses to
deploy until you set `herd_image` to an image you supply, pinned to its
multi-arch index digest:

```yaml
herd_image: "<registry>/herd:<tag>@sha256:<index-digest>"
```

## Use

- Default off: `herd_enabled: false`.
- Play: `ops/ansible/herd-deploy.yml` (runs `herd-oidc-client` first, then this role).
- Bring-up: `docs/operations/herd-gear-console-bringup.md`.

## Mutual TLS from Traefik to the door

Status: built, off by default (`herd_oauth2_proxy_listener_mtls: false`). The
hop is row 7 of goatcore's `docs/design/validated-encryption-every-hop.md`
(ADR 1302 decision 2).

On, it changes four things:

| Piece | Off | On |
|---|---|---|
| `oauth2-proxy-herd` image | `herd_oauth2_proxy_image` (upstream) | `herd_oauth2_proxy_mtls_image` (goat-oauth2-proxy-fips, by digest) |
| Door listeners | 4180 | 4180 and 4443: TLS 1.3, its SVID `spiffe://<trust domain>/oauth2-proxy-herd`, admits only `spiffe://<trust domain>/traefik` |
| Door's certificate | none | sidecar `oauth2-proxy-herd-spiffe-helper` writes it to `herd_oauth2_proxy_svid_dir`; SPIRE entry `oauth2-proxy-herd` (goatcore `roles/spire/tasks/entry.yml`) |
| Traefik route | `http://oauth2-proxy-herd:4180` | `https://oauth2-proxy-herd:4443` through serversTransport `spiffe-oauth2-proxy-herd` |

It needs Traefik's own SVID: the role refuses the switch unless
`traefik_backend_mtls` is true (goatcore `traefik-acme`). With the switch on,
the route file is written only after the door serves 4443; with it off, the
route goes back to 4180 before the door changes. Switching off is one re-run of
`herd-deploy.yml` with the switch false: the route returns to 4180, which
stayed up, the door returns to the upstream image and the sidecar is removed.
The SPIRE entry stays; it names no running workload.
