#!/usr/bin/env python3
"""The netvis door's mutual-TLS listener and the route to it.

ADR 1302 decision 2 (goatcore docs/design/validated-encryption-every-hop.md,
section 1 row 7). With netvis_oauth2_proxy_listener_mtls on, oauth2-proxy-netvis
runs the goat-oauth2-proxy-fips build with a second listener on 4443 that
admits only spiffe://<trust domain>/traefik, a spiffe-helper sidecar keeps its
SVID, and the route addresses https://oauth2-proxy-netvis:4443 through the
serversTransport spiffe-oauth2-proxy-netvis, which accepts only
spiffe://<trust domain>/oauth2-proxy-netvis. Off, everything is as before: the
upstream image on 4180, no sidecar, the route to 4180.

Run: python3 -m pytest -q ops/ansible/tests/test_netvis_door_listener_render.py
"""
from pathlib import Path
import re
import unittest

import jinja2
import yaml

ANSIBLE = Path(__file__).resolve().parents[1]
ROLE = ANSIBLE / "roles" / "netvis"
SITE = {"site_id": "zagros-b", "site_dns_zone": "zagros.example.org", "mesh_ip_a": "100.127.0.10"}
TD = "zagros-b.zagros.example.org"
FIPS = ("ghcr.io/usareur-af/goat-oauth2-proxy-fips:sha-e8e44be@sha256:"
        "07e92b7195a02a1f72ac299aef3020d4a55ee2ffc12030e68629adb390b08370")


def ansible_bool(v):
    if isinstance(v, bool):
        return v
    return str(v).strip().lower() in ("1", "true", "yes", "on", "y", "t")


def environment():
    env = jinja2.Environment(autoescape=jinja2.select_autoescape(default_for_string=False),
                             loader=jinja2.FileSystemLoader(str(ROLE / "templates")),
                             undefined=jinja2.StrictUndefined, keep_trailing_newline=True)
    env.filters["bool"] = ansible_bool
    env.filters["mandatory"] = lambda v: v
    env.globals["lookup"] = lambda *a, **k: "x" * 32
    return env


def values(**overrides):
    """The role defaults, resolved against the site, then the overrides."""
    env = environment()
    raw = yaml.safe_load((ROLE / "defaults" / "main.yml").read_text())
    ctx = dict(SITE, **overrides)
    pending = {k: v for k, v in raw.items() if k not in ctx}
    for _ in range(5):
        for k, v in list(pending.items()):
            if isinstance(v, str) and "{{" in v:
                try:
                    ctx[k] = env.from_string(v).render(**ctx)
                except jinja2.UndefinedError:
                    continue
            else:
                ctx[k] = v
            del pending[k]
    return ctx


def render(template, **overrides):
    return environment().get_template(template).render(**values(**overrides))


def http(listener, enabled=True, **extra):
    return yaml.safe_load(render("traefik-netvis.yml.j2", netvis_oauth2_proxy_enabled=enabled,
                                 netvis_oauth2_proxy_listener_mtls=listener, **extra))["http"]


def compose(listener):
    return yaml.safe_load(render("docker-compose.yml.j2", netvis_image="r/netvis@sha256:" + "0" * 64,
                                 netvis_oauth2_proxy_listener_mtls=listener))["services"]


def env_lines(listener, **extra):
    text = render("oauth2-proxy-netvis.env.j2", netvis_oauth2_proxy_listener_mtls=listener, **extra)
    return [l for l in text.splitlines() if l and not l.startswith("#")]


# goatcore oauth2-proxy-surface.env.j2's listener lines with
# oauth2_proxy_surface_listener_mtls on, name and value: the netvis door's must be
# exactly these, no more.
LISTENER = [
    "OAUTH2_PROXY_HTTPS_ADDRESS=0.0.0.0:4443",
    "OAUTH2_PROXY_TLS_CERT_FILE=/svid/svid.pem",
    "OAUTH2_PROXY_TLS_KEY_FILE=/svid/svid-key.pem",
    "OAUTH2_PROXY_TLS_CLIENT_CA_FILE=/svid/bundle.pem",
    "OAUTH2_PROXY_TLS_CLIENT_SPIFFE_IDS=spiffe://%s/traefik" % TD,
]


class Route(unittest.TestCase):
    def test_listener_on_addresses_4443_through_its_own_transport(self):
        h = http(True)
        lb = h["services"]["netvis"]["loadBalancer"]
        self.assertEqual(lb["servers"], [{"url": "https://oauth2-proxy-netvis:4443"}])
        self.assertEqual(lb["serversTransport"], "spiffe-oauth2-proxy-netvis")
        self.assertEqual(h["serversTransports"], {"spiffe-oauth2-proxy-netvis": {
            "spiffe": {"ids": ["spiffe://%s/oauth2-proxy-netvis" % TD]}}})

    def test_the_trust_domain_follows_spire_trust_domain(self):
        h = http(True, spire_trust_domain="td.zagros.example.org")
        self.assertEqual(h["serversTransports"]["spiffe-oauth2-proxy-netvis"]["spiffe"]["ids"],
                         ["spiffe://td.zagros.example.org/oauth2-proxy-netvis"])

    def test_listener_off_keeps_the_door_on_4180(self):
        h = http(False)
        lb = h["services"]["netvis"]["loadBalancer"]
        self.assertEqual(lb["servers"], [{"url": "http://oauth2-proxy-netvis:4180"}])
        self.assertNotIn("serversTransport", lb)
        self.assertNotIn("serversTransports", h)

    def test_door_off_addresses_netvis_whatever_the_listener_switch(self):
        for listener in (False, True):
            with self.subTest(listener=listener):
                h = http(listener, enabled=False)
                lb = h["services"]["netvis"]["loadBalancer"]
                self.assertEqual(lb["servers"], [{"url": "http://netvis:9760"}])
                self.assertNotIn("serversTransports", h)

    def test_the_router_is_unchanged_and_is_the_only_one(self):
        on, off = http(True), http(False)
        self.assertEqual(on["routers"], off["routers"])
        self.assertEqual(list(on["routers"]), ["netvis"])
        self.assertEqual(list(on["services"]), ["netvis"])


class Door(unittest.TestCase):
    def test_env_on_adds_exactly_the_surface_listener_and_keeps_4180(self):
        lines = env_lines(True)
        self.assertEqual([l for l in lines if l.startswith(("OAUTH2_PROXY_HTTPS_", "OAUTH2_PROXY_TLS_"))], LISTENER)
        self.assertIn("OAUTH2_PROXY_HTTP_ADDRESS=0.0.0.0:4180", lines)

    def test_env_off_has_no_listener(self):
        lines = env_lines(False)
        self.assertFalse([l for l in lines if l.startswith(("OAUTH2_PROXY_HTTPS_", "OAUTH2_PROXY_TLS_"))])
        self.assertIn("OAUTH2_PROXY_HTTP_ADDRESS=0.0.0.0:4180", lines)

    def test_env_admits_each_listed_client(self):
        lines = env_lines(True, netvis_oauth2_proxy_listener_client_spiffe_ids=["traefik", "lan/traefik"])
        self.assertIn("OAUTH2_PROXY_TLS_CLIENT_SPIFFE_IDS=spiffe://%s/traefik,spiffe://%s/lan/traefik" % (TD, TD),
                      lines)

    def test_compose_on_runs_the_fips_build_with_its_svid_and_sidecar(self):
        s = compose(True)
        door = s["oauth2-proxy-netvis"]
        self.assertEqual(door["image"], FIPS)
        self.assertEqual(door["expose"], ["4180", "4443"])
        self.assertEqual(door["volumes"], ["/opt/oauth2-proxy-svid/netvis:/svid:ro"])
        helper = s["oauth2-proxy-netvis-spiffe-helper"]
        self.assertEqual(helper["user"], "65532:65532")
        self.assertEqual(helper["network_mode"], "none")
        self.assertIn("/run/spire/sockets:/run/spire/sockets:ro", helper["volumes"])
        self.assertIn("/opt/oauth2-proxy-svid/netvis:/svid", helper["volumes"])
        self.assertIn("/opt/netvis/spiffe-helper.conf:/etc/spiffe-helper/helper.conf:ro", helper["volumes"])

    def test_compose_off_is_the_upstream_door_alone(self):
        s = compose(False)
        door = s["oauth2-proxy-netvis"]
        self.assertTrue(door["image"].startswith("quay.io/oauth2-proxy/oauth2-proxy:"))
        self.assertNotIn("volumes", door)
        self.assertEqual(door["expose"], ["4180"])
        self.assertNotIn("oauth2-proxy-netvis-spiffe-helper", s)

    def test_the_helper_writes_the_files_the_door_reads(self):
        conf = (ROLE / "templates" / "spiffe-helper.conf.j2").read_text()
        for line in ('cert_dir              = "/svid"', 'svid_file_name        = "svid.pem"',
                     'svid_key_file_name    = "svid-key.pem"', 'svid_bundle_file_name = "bundle.pem"'):
            self.assertIn(line, conf)


class Tasks(unittest.TestCase):
    def setUp(self):
        self.tasks = yaml.safe_load((ROLE / "tasks" / "main.yml").read_text())
        self.names = [t["name"] for t in self.tasks]

    def task(self, name):
        return self.tasks[self.names.index(name)]

    def test_on_the_route_renders_only_after_the_door_serves_4443(self):
        order = [self.names.index(n) for n in (
            "netvis | bring the door's spiffe-helper up first",
            "netvis | the door's certificate is on disk",
            "netvis | compose up (scoped to this project)",
            "netvis | the door serves 4443",
            "netvis | render the Traefik dynamic config (route to the door's 4443)",
        )]
        self.assertEqual(order, sorted(order))
        self.assertEqual(self.task("netvis | render the Traefik dynamic config (route to the door's 4443)")["when"],
                         "netvis_oauth2_proxy_listener_mtls | bool")

    def test_off_the_route_goes_back_to_4180_before_anything_stops_4443(self):
        # Rollback: the route file returns to 4180 first; only then does
        # `compose up --remove-orphans` remove the sidecar (no longer in the
        # compose file) and recreate the door without its 4443 listener.
        order = [self.names.index(n) for n in (
            "netvis | render the Traefik dynamic config",
            "netvis | compose up (scoped to this project)",
        )]
        self.assertEqual(order, sorted(order))
        self.assertEqual(self.task("netvis | render the Traefik dynamic config")["when"],
                         "not (netvis_oauth2_proxy_listener_mtls | bool)")
        self.assertIn("--remove-orphans", self.task("netvis | compose up (scoped to this project)")["ansible.builtin.command"]["cmd"])
        self.assertEqual(http(False)["services"]["netvis"]["loadBalancer"]["servers"],
                         [{"url": "http://oauth2-proxy-netvis:4180"}])

    def test_refuses_the_listener_without_the_door_its_build_or_traefiks_svid(self):
        t = self.task("netvis | the mutual-TLS listener needs the door, its clients, its build and Traefik's SVID")
        that = t["ansible.builtin.assert"]["that"]
        self.assertIn("netvis_oauth2_proxy_enabled | bool", that)
        self.assertIn("traefik_backend_mtls | default(false) | bool", that)
        self.assertIn("netvis_oauth2_proxy_mtls_image is regex('@sha256:[0-9a-f]{64}$')", that)
        self.assertLess(self.names.index(t["name"]), self.names.index("netvis | ensure the compose project directory"))

    def test_refuses_client_ids_that_are_not_a_list_of_spiffe_paths(self):
        t = self.task("netvis | the mutual-TLS listener needs the door, its clients, its build and Traefik's SVID")
        env = environment()
        # As Ansible's regex test does, match the value's text.
        env.tests["regex"] = lambda v, pattern: re.search(pattern, str(v)) is not None
        checks = [env.compile_expression(c) for c in t["ansible.builtin.assert"]["that"]
                  if "netvis_oauth2_proxy_listener_client_spiffe_ids" in c]

        def admitted(ids):
            return all(c(netvis_oauth2_proxy_listener_client_spiffe_ids=ids) for c in checks)

        for ids in (["traefik"], ["traefik", "lan/traefik"]):
            with self.subTest(ids=ids):
                self.assertTrue(admitted(ids))
        for ids in ([], "traefik", {"traefik": 1}, [123], ["traefik", 123], [True], [None], ["/traefik"], ["a b"]):
            with self.subTest(ids=ids):
                self.assertFalse(admitted(ids))

    def test_the_spire_entry_names_the_door_and_selects_its_sidecar(self):
        t = self.task("netvis | SPIRE entry for the door's sidecar")
        self.assertEqual(t["ansible.builtin.include_tasks"], "{{ role_path }}/../spire/tasks/entry.yml")
        self.assertEqual(t["vars"], {
            "spire_entry_spiffe_id": "oauth2-proxy-netvis",
            "spire_entry_selector": "docker:label:com.docker.compose.service:oauth2-proxy-netvis-spiffe-helper",
            "spire_entry_dns_name": "oauth2-proxy-netvis",
            "spire_entry_state": "present",
        })


if __name__ == "__main__":
    unittest.main()
