#!/usr/bin/env python3
"""The dataflows and help-desk routes to their door's mutual-TLS listener.

ADR 1302 decision 2 (goatcore docs/design/validated-encryption-every-hop.md,
section 1 row 7). With the door on and <door>_oauth2_proxy_listener_mtls on,
the route addresses https://oauth2-proxy-<door>:4443 through a serversTransport
it defines itself, spiffe-oauth2-proxy-<door>, which accepts only
spiffe://<trust domain>/oauth2-proxy-<door>. Otherwise the route is as before:
the door's 4180, or the surface itself with the door off.

Run: python3 -m pytest -q ops/ansible/tests/test_door_routes_listener_render.py
"""
from pathlib import Path
import unittest

import jinja2
import yaml

ANSIBLE = Path(__file__).resolve().parents[1]
SITE = {"site_id": "zagros-b", "site_dns_zone": "zagros.example.org"}
TD = "zagros-b.zagros.example.org"


def ansible_bool(v):
    if isinstance(v, bool):
        return v
    return str(v).strip().lower() in ("1", "true", "yes", "on", "y", "t")


def render(template, values):
    env = jinja2.Environment(autoescape=jinja2.select_autoescape(default_for_string=False),
                             loader=jinja2.FileSystemLoader(str(ANSIBLE)), undefined=jinja2.StrictUndefined,
                             keep_trailing_newline=True)
    env.filters["bool"] = ansible_bool
    env.filters["mandatory"] = lambda v: v
    return env.get_template(template).render(**values)


SURFACES = {
    "dataflows": ("roles/dataflows/templates/traefik-dataflows.yml.j2", dict(SITE, **{
        "dataflows_traefik_router_name": "dataflows",
        "dataflows_hostname": "dataflows." + TD,
        "dataflows_traefik_mesh_only_middleware": "mesh-only-allowlist@file",
        "dataflows_traefik_cert_resolver": "le",
        "dataflows_traefik_dynamic_dir": "/etc/traefik/dynamic",
        "dataflows_traefik_dynamic_filename": "dataflows.yml",
        "dataflows_container_name": "dataflows",
        "dataflows_internal_port": 80,
    }), "http://dataflows:80"),
    "help": ("roles/help-desk/templates/traefik-help-desk.yml.j2", dict(SITE, **{
        "help_desk_traefik_router_name": "zagros-b-help-desk",
        "help_desk_hostname": "help." + TD,
        "help_desk_traefik_mesh_only_middleware": "mesh-only-allowlist@file",
        "help_desk_traefik_cert_resolver": "le",
        "help_desk_traefik_dynamic_dir": "/etc/traefik/dynamic",
        "help_desk_traefik_dynamic_filename": "zagros-b-help-desk.yml",
        "help_desk_upstream_host": "100.127.0.40",
        "help_desk_upstream_port": 80,
    }), "http://100.127.0.40:80"),
}


class Routes(unittest.TestCase):
    def http(self, door, enabled, listener, **extra):
        template, values, _ = SURFACES[door]
        values = dict(values, **{door + "_oauth2_proxy_enabled": enabled,
                                 door + "_oauth2_proxy_listener_mtls": listener}, **extra)
        return yaml.safe_load(render(template, values))["http"]

    def lb(self, http):
        (svc,) = http["services"].values()
        return svc["loadBalancer"]

    def test_listener_on_addresses_4443_through_its_own_transport(self):
        for door in SURFACES:
            with self.subTest(door=door):
                http = self.http(door, True, True)
                lb = self.lb(http)
                self.assertEqual(lb["servers"], [{"url": "https://oauth2-proxy-%s:4443" % door}])
                self.assertEqual(lb["serversTransport"], "spiffe-oauth2-proxy-%s" % door)
                self.assertEqual(http["serversTransports"], {"spiffe-oauth2-proxy-%s" % door: {
                    "spiffe": {"ids": ["spiffe://%s/oauth2-proxy-%s" % (TD, door)]}}})

    def test_the_trust_domain_follows_spire_trust_domain(self):
        for door in SURFACES:
            with self.subTest(door=door):
                http = self.http(door, True, True, spire_trust_domain="td.zagros.example.org")
                self.assertEqual(http["serversTransports"]["spiffe-oauth2-proxy-%s" % door]["spiffe"]["ids"],
                                 ["spiffe://td.zagros.example.org/oauth2-proxy-%s" % door])

    def test_listener_off_keeps_the_door_on_4180(self):
        for door in SURFACES:
            with self.subTest(door=door):
                http = self.http(door, True, False)
                lb = self.lb(http)
                self.assertEqual(lb["servers"], [{"url": "http://oauth2-proxy-%s:4180" % door}])
                self.assertNotIn("serversTransport", lb)
                self.assertNotIn("serversTransports", http)

    def test_door_off_addresses_the_surface_whatever_the_listener_switch(self):
        for door, (_, _, url) in SURFACES.items():
            for listener in (False, True):
                with self.subTest(door=door, listener=listener):
                    http = self.http(door, False, listener)
                    lb = self.lb(http)
                    self.assertEqual(lb["servers"], [{"url": url}])
                    self.assertNotIn("serversTransport", lb)
                    self.assertNotIn("serversTransports", http)

    def test_the_router_is_unchanged_by_the_listener_switch(self):
        for door in SURFACES:
            with self.subTest(door=door):
                self.assertEqual(self.http(door, True, True)["routers"], self.http(door, True, False)["routers"])


class RoutePlay(unittest.TestCase):
    def setUp(self):
        play = yaml.safe_load((ANSIBLE / "authenticated-doors-routes.yml").read_text())
        self.pre = {t["name"]: t for t in play[0]["pre_tasks"]}

    def test_reads_each_listener_door_env_before_routing(self):
        t = self.pre["Read which doors serve the mutual-TLS listener"]
        self.assertEqual([d["door"] for d in t["loop"]], ["dataflows", "help"])
        self.assertEqual(t["when"], "item.enabled | bool and item.listener | bool")
        for d in t["loop"]:
            self.assertIn("%s_oauth2_proxy_listener_mtls" % d["door"], d["listener"])

    def test_refuses_without_traefik_svid_or_door_4443(self):
        t = self.pre["Refuse to route a surface to a 4443 the door or Traefik cannot serve"]
        self.assertEqual(t["ansible.builtin.assert"]["that"], [
            "traefik_backend_mtls | default(false) | bool",
            "'OAUTH2_PROXY_HTTPS_ADDRESS=0.0.0.0:4443' in result.stdout_lines",
        ])
        self.assertEqual(t["when"], "result is not skipped")


if __name__ == "__main__":
    unittest.main()
