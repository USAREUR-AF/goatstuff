# SPDX-License-Identifier: Apache-2.0
"""OpenObserve publishes 5080 and 5081 on the site LAN address and loopback only.

Renders the role's compose file with its defaults and a LAN address, and runs the
role's tasks with no address: the role stops before it changes anything.
"""
import os
import shutil
import subprocess

import pytest
import yaml

ROLE = os.path.normpath(os.path.join(os.path.dirname(__file__), ".."))

pytestmark = pytest.mark.skipif(shutil.which("ansible-playbook") is None, reason="needs ansible-playbook")


def _play(tmp_path, tasks, **vars_):
    case = tmp_path / "case.yml"
    case.write_text(yaml.safe_dump(vars_))
    play = tmp_path / "play.yml"
    play.write_text(yaml.safe_dump([{"hosts": "localhost", "gather_facts": False,
                                     "vars_files": [os.path.join(ROLE, "defaults", "main.yml"), str(case)],
                                     "tasks": tasks}]))
    env = dict(os.environ, ANSIBLE_NOCOLOR="1", ANSIBLE_LOCALHOST_WARNING="false",
               ANSIBLE_INVENTORY_UNPARSED_WARNING="false")
    return subprocess.run(["ansible-playbook", "-i", "localhost,", "-c", "local", str(play)],
                          capture_output=True, text=True, env=env)


def test_the_ports_are_published_on_the_lan_address_and_loopback_only(tmp_path):
    out = tmp_path / "compose.yml"
    r = _play(tmp_path, [{"ansible.builtin.template": {
        "src": os.path.join(ROLE, "templates", "docker-compose.yml.j2"), "dest": str(out)}}],
        openobserve_listen_addr="192.0.2.20", ansible_date_time={"iso8601": "1970-01-01T00:00:00Z"})
    assert r.returncode == 0, r.stdout
    ports = yaml.safe_load(out.read_text())["services"]["openobserve"]["ports"]
    assert sorted(ports) == sorted(["192.0.2.20:5080:5080", "192.0.2.20:5081:5081",
                                    "127.0.0.1:5080:5080", "127.0.0.1:5081:5081"]), ports


@pytest.mark.parametrize("addr", ["", "0.0.0.0", "127.0.0.1", "obs-a.example.org"])
def test_without_a_lan_address_the_role_stops_before_any_change(tmp_path, addr):
    marker = tmp_path / "changed"
    r = _play(tmp_path, [{"ansible.builtin.include_tasks": os.path.join(ROLE, "tasks", "main.yml")}],
              openobserve_listen_addr=addr, openobserve_compose_dir=str(marker),
              openobserve_data_root=str(marker))
    assert r.returncode != 0
    assert "needs openobserve_listen_addr" in r.stdout and "Nothing was changed" in r.stdout, r.stdout
    assert not marker.exists()


def test_no_default_address():
    with open(os.path.join(ROLE, "defaults", "main.yml")) as f:
        assert yaml.safe_load(f)["openobserve_listen_addr"] == ""
