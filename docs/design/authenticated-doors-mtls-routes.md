# dataflows and help-desk routes: mutual TLS to the door

| Field | Value |
|---|---|
| Status | built, off by default (`dataflows_oauth2_proxy_listener_mtls: false`, `help_oauth2_proxy_listener_mtls` unset). Measured: the render tests in `ops/ansible/tests/test_door_routes_listener_render.py`. |
| Hop | row 7 of goatcore's `docs/design/validated-encryption-every-hop.md` (ADR 1302 decision 2) |
| Code | `ops/ansible/authenticated-doors-routes.yml`, the `dataflows` and `help-desk` route templates |
| Depends on | the door itself serving 4443: goatcore's `ops/ansible/authenticated-doors.yml` with the same switch |

## What the switch changes

For each door (`dataflows`, `help`), with the door on:

| `<door>_oauth2_proxy_listener_mtls` | Route |
|---|---|
| false | `http://oauth2-proxy-<door>:4180`, as before |
| true | `https://oauth2-proxy-<door>:4443` through a serversTransport the route file defines, `spiffe-oauth2-proxy-<door>`, which accepts only `spiffe://<trust domain>/oauth2-proxy-<door>`; Traefik presents its own SVID `spiffe://<trust domain>/traefik` |

With the door off, the route goes to the surface itself, whatever the switch says.

## Prerequisites

Before it renders a 4443 route, the play refuses unless `traefik_backend_mtls` is true (goatcore `traefik-acme`) and the running `oauth2-proxy-<door>` has `OAUTH2_PROXY_HTTPS_ADDRESS=0.0.0.0:4443`. It reads only that one environment entry from the container.

## Order

| Direction | Steps |
|---|---|
| On | goatcore's `authenticated-doors.yml` with the switch on (the door serves 4180 and 4443), then `authenticated-doors-routes.yml` with the switch on. |
| Off | `authenticated-doors-routes.yml` first, back to 4180, which stayed up; then `authenticated-doors.yml`. |
