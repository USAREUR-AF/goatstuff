# microscope door: mutual TLS from Traefik

| Field | Value |
|---|---|
| Status | built, off by default (`microscope_oauth2_proxy_listener_mtls: false`). Measured: the render tests in `ops/ansible/tests/test_microscope_door_listener_render.py`. |
| Hop | row 7 of goatcore's `docs/design/validated-encryption-every-hop.md` (ADR 1302 decision 2) |
| Code | `ops/ansible/roles/microscope/`, run by `ops/ansible/microscope.yml` |

## What the switch changes

| Piece | Off | On |
|---|---|---|
| `oauth2-proxy-microscope` image | `microscope_oauth2_proxy_image` (upstream) | `microscope_oauth2_proxy_mtls_image` (goat-oauth2-proxy-fips, by digest) |
| Door listeners | 4180 | 4180 and 4443: TLS 1.3, its SVID `spiffe://<trust domain>/oauth2-proxy-microscope`, admits only the identities in `microscope_oauth2_proxy_listener_client_spiffe_ids` (default `traefik`) |
| Door's certificate | none | sidecar `oauth2-proxy-microscope-spiffe-helper` writes it to `microscope_oauth2_proxy_svid_dir`; SPIRE entry `oauth2-proxy-microscope` (goatcore `roles/spire/tasks/entry.yml`) |
| Traefik route | `http://oauth2-proxy-microscope:4180` | `https://oauth2-proxy-microscope:4443` through serversTransport `spiffe-oauth2-proxy-microscope`, which accepts only `spiffe://<trust domain>/oauth2-proxy-microscope` |
| `-cli` router | direct to `microscope:9750` | unchanged |
## Prerequisites

The role refuses the switch unless `microscope_oauth2_proxy_enabled` is true (the listener is the door's), `traefik_backend_mtls` is true (Traefik's own SVID, goatcore `traefik-acme`), the client identities are a non-empty list of strings, each a SPIFFE path, and `microscope_oauth2_proxy_mtls_image` is pinned by digest.

## Order

| Direction | Steps |
|---|---|
| On | SPIRE entry; the sidecar starts and the play waits for its certificate on disk; the door starts with both listeners; the play waits for 4443 on the door's Traefik-network address; then the route file moves to 4443. A failure at any step leaves the route on 4180. Until the door is recreated, the running door keeps serving it. If the recreated door does not start, nothing answers on 4180 until the cause is fixed and the play re-run, or the play is re-run with the switch false. |
| Off | one re-run of `microscope.yml` with the switch false: the route returns to 4180 before the door changes, then the door returns to the upstream image without the sidecar. The SPIRE entry stays; it names no running workload. |

The certificate is short-lived: the sidecar renews it from the SPIRE agent's socket (`microscope_oauth2_proxy_spire_socket_dir`) for as long as the door runs.
