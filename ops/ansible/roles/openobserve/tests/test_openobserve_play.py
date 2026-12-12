# SPDX-License-Identifier: Apache-2.0
"""obs-openobserve-deploy.yml runs MinIO, then OpenObserve, then the log receiver
with OpenObserve's account, LAN address and port.

Runs the play on localhost with the minio, openobserve, obs-log-receiver and
rollback-ledger roles replaced by stand-ins that record that they ran and with
which values; nothing is installed. The play is copied beside the stand-ins,
because a play's own roles/ directory comes before ANSIBLE_ROLES_PATH. The openobserve stand-in keeps the real
role's defaults, so the play reads the values the real role would set.
"""
import json
import os
import shutil
import subprocess

import pytest

ANSIBLE = os.path.normpath(os.path.join(os.path.dirname(__file__), "..", "..", ".."))
PLAY = os.path.join(ANSIBLE, "obs-openobserve-deploy.yml")

pytestmark = pytest.mark.skipif(shutil.which("ansible-playbook") is None, reason="needs ansible-playbook")


def _stand_in(roles, name, record, marker):
    shutil.rmtree(roles / name, ignore_errors=True)
    (roles / name / "tasks").mkdir(parents=True)
    (roles / name / "tasks" / "main.yml").write_text(
        "---\n- name: stand-in\n  ansible.builtin.lineinfile:\n"
        f"    path: {marker}\n    create: true\n    mode: '0644'\n"
        f"    line: \"{{{{ {{'role': '{name}', 'vars': {record}}} | to_json }}}}\"\n")


def _run(tmp_path, env_extra=None, **vars_):
    roles = tmp_path / "roles"
    roles.mkdir()
    marker = tmp_path / "ran.jsonl"
    _stand_in(roles, "minio", "{}", marker)
    _stand_in(roles, "openobserve", "{}", marker)
    shutil.copytree(os.path.join(ANSIBLE, "roles", "openobserve", "defaults"), roles / "openobserve" / "defaults")
    _stand_in(roles, "obs-log-receiver",
              "{'url': obs_log_receiver_openobserve_url, 'user': obs_log_receiver_openobserve_user,"
              " 'password': obs_log_receiver_openobserve_password}", marker)
    base = {"target": "localhost", "ansible_become": False, "ansible_connection": "local",
            "openobserve_listen_addr": "192.0.2.20"}
    base.update(vars_)
    extra = tmp_path / "vars.json"
    extra.write_text(json.dumps(base))
    env = dict(os.environ, ANSIBLE_ROLES_PATH=str(roles), ANSIBLE_NOCOLOR="1",
               ANSIBLE_LOCALHOST_WARNING="false", ANSIBLE_INVENTORY_UNPARSED_WARNING="false",
               OPENOBSERVE_ROOT_EMAIL="ops@example.org", OPENOBSERVE_ROOT_PASSWORD="probe-password",
               **(env_extra or {}))
    play = tmp_path / "play.yml"
    shutil.copy(PLAY, play)
    r = subprocess.run(["ansible-playbook", "-i", "localhost,", str(play), "-e", "@" + str(extra)],
                       capture_output=True, text=True, env=env)
    ran = [json.loads(line) for line in marker.read_text().splitlines()] if marker.exists() else []
    return r, ran


def test_receiver_off_runs_minio_then_openobserve(tmp_path):
    r, ran = _run(tmp_path)
    assert r.returncode == 0, r.stdout
    assert [x["role"] for x in ran] == ["minio", "openobserve"]


def test_receiver_on_runs_last_and_posts_with_openobserves_account(tmp_path):
    r, ran = _run(tmp_path, obs_log_receiver_enabled=True)
    assert r.returncode == 0, r.stdout
    assert [x["role"] for x in ran] == ["minio", "openobserve", "obs-log-receiver"]
    assert ran[2]["vars"] == {"url": "http://192.0.2.20:5080",
                              "user": "ops@example.org", "password": "probe-password"}


def test_a_site_that_names_openobserves_account_elsewhere_gives_the_receiver_the_same(tmp_path):
    # A deployment that keeps the account under other names sets the two
    # openobserve variables; the receiver follows them, not its own defaults.
    r, ran = _run(tmp_path, obs_log_receiver_enabled=True, openobserve_root_email="logs@example.org",
                  openobserve_root_password="other-password", openobserve_http_port=5090)
    assert r.returncode == 0, r.stdout
    assert ran[-1]["vars"] == {"url": "http://192.0.2.20:5090",
                               "user": "logs@example.org", "password": "other-password"}


def test_the_play_parses():
    env = dict(os.environ, ANSIBLE_NOCOLOR="1")
    r = subprocess.run(["ansible-playbook", "--syntax-check", "-i", "localhost,", "-e", "target=all", PLAY],
                       capture_output=True, text=True, env=env, cwd=ANSIBLE)
    assert r.returncode == 0, r.stdout + r.stderr
