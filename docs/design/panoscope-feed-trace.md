# Panoscope feed trace

For one key, the feed trace shows which sites of a goatnet asked for it and
whether it arrives at each. It is part of
[ADR 1365](https://github.com/usareur-af/goatcore/blob/main/docs/adr/1365-data-moves-between-sites-on-demand.md):
data crosses to another site only because something there asked for it, so a
missing feed is either not asked for, asked for and not reachable, or silent.

**Status:** the endpoint `GET /api/trace` and the page `/trace` are built.
`goat flow <key> --sites` (goatcore `crates/goat-cli`) and the portal catalogue's
"Trace" link to `/trace?key=<topic>` are built. The panoscope role renders
`PANOSCOPE_SITE_ROUTERS` from `panoscope_site_routers` (site to router endpoint), which a
goatnet sets in its group_vars; the role has no default. Not built: every site's router
accepting panoscope's client certificate for the admin-space reads the trace makes.

## How a trace runs

`PANOSCOPE_SITE_ROUTERS` (`site=endpoint,...`) names one router per site.

1. Panoscope opens one short client session to each router, with its own TLS
   identity, and reads that router's own subscriber and publisher tables
   (`@/*/router/{subscriber,publisher}/**`, the same read as the census).
2. At each site that asked, it listens for at most the window (10 s by default,
   30 s at most) and stops early once every asking site is green.
3. It closes the sessions and answers.

Listening is never wider than what the site already asked for, so a trace pulls
nothing across a link that was not crossing it. One trace runs at a time and
spends one fabric-probe permit
([ADR 1123](https://github.com/usareur-af/goatcore/blob/main/docs/adr/1123-client-demand-must-not-amplify.md)).

## What each state means

| State | Evidence |
|---|---|
| `green` | Asked for, and a sample arrived from every other site that publishes the key |
| `amber` | Asked for, the request is in the publishing site's router table, nothing arrived in the window |
| `red` | Asked for, and the request is not in the publishing site's router table |
| `grey` | A router did not answer, the trace did not run, the publishing site is unknown and nothing arrived, or a sample's origin cannot be told |
| `not_asked` | The router answered and nothing at the site asks for the key |

A store counts as asking. A catch-all subscription (first chunk `*` or `**`)
does not: it sees its own site's traffic only, and is listed in `catch_all`.

The publishing sites are those whose router lists a local publisher for the
key. A producer that publishes without declaring a publisher is not listed, so
the caller can name the site with `home=<site>`.

A sample's timestamp carries the id of the router that first stamped it. The
trace uses that to tell which site a sample came from, so a key every site
publishes, such as `ops/fabric/health/**`, is not green on a site's own samples.

## The page

`/trace` takes a key, draws one line from the publishing site to each site in the
color and shape of its state, and gives the reason, what asked and what was
heard. Its first line sums the trace up: the sites that are amber or red come
first, then any that could not be determined.

`/trace?key=<key>` runs the trace when it opens, so another page can link to it;
`home=<site>` and `window_s=30` are optional. The page does not repeat a trace on
its own, because each one opens a session to every site's router.

## Who may trace

The viewer scope of ADR 1073 applies to the key. A key or wildcard that could
match `ops/audit/**` needs the platform tier.
