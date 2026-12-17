# SPDX-License-Identifier: Apache-2.0
"""check-images-attested.py: green on this tree, red on each way to publish unsigned."""
import importlib.util
import shutil
from pathlib import Path

import pytest
import yaml

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
spec = importlib.util.spec_from_file_location("check_images_attested", HERE / "check-images-attested.py")
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)

PUSH_JOB = {"runs-on": "ubuntu-24.04", "permissions": {"contents": "read"}, "steps": []}


@pytest.fixture
def tree(tmp_path):
    shutil.copytree(ROOT / ".github", tmp_path / ".github")
    return tmp_path


def add(tree, job, top=None):
    body = {"on": {"push": {}}, "jobs": {"image": job}, **(top or {})}
    (tree / ".github/workflows/new-image.yml").write_text(yaml.safe_dump(body), encoding="utf-8")
    return list(mod.check(tree))


def test_this_tree_passes():
    assert list(mod.check(ROOT)) == []


def test_a_caller_of_the_shared_build_passes(tree):
    assert add(tree, {"uses": mod.CALL, "permissions": {"packages": "write"}}) == []


@pytest.mark.parametrize("top, job", [
    (None, {"permissions": {"packages": "write"}}),
    ({"permissions": {"packages": "write"}}, {}),
    (None, {"permissions": "write-all"}),
    (None, {}),
    (None, {"uses": "example/other/.github/workflows/build.yml@main", "permissions": {"packages": "write"}}),
])
def test_package_write_outside_the_shared_build_is_refused(tree, top, job):
    refusals = add(tree, job, top)
    assert len(refusals) == 1 and refusals[0].startswith("new-image.yml: job image")


@pytest.mark.parametrize("step", [
    {"uses": "docker/login-action@0000 # v4"},
    {"uses": "docker/build-push-action@0000", "with": {"push": True}},
    {"uses": "docker/build-push-action@0000", "with": {"push": "${{ github.event_name != 'pull_request' }}"}},
    {"uses": "docker/build-push-action@0000", "with": {"outputs": "type=image,push=${{ github.ref == 'x' }}"}},
    {"uses": "docker/build-push-action@0000", "with": {"outputs": "type=registry"}},
    {"run": "docker push example.org/x:1"},
    {"run": "echo 'build #1'; docker push example.org/x:1"},
    {"run": "# a comment ends at its line \\\ndocker push example.org/x:1"},
    {"run": "docker buildx build --output type=registry,name=example.org/x ."},
    {"run": "docker buildx build -o 'type=registry' ."},
    {"run": "docker buildx build \\\n  --push ."},
    {"run": "docker \\\n  push example.org/x:1"},
    {"run": "docker buildx imagetools create -t a b"},
    {"run": "skopeo copy docker-archive:x docker://example.org/x"},
])
def test_a_push_with_another_credential_is_refused(tree, step):
    refusals = add(tree, {**PUSH_JOB, "steps": [step]})
    assert len(refusals) == 1 and mod.CALL in refusals[0]


@pytest.mark.parametrize("step", [
    {"uses": "docker/build-push-action@0000", "with": {"push": False, "load": True}},
    {"uses": "docker/build-push-action@0000", "with": {"outputs": "type=local,dest=out"}},
    {"run": "docker buildx build --cache-from type=registry,ref=example.org/x --output type=local,dest=out ."},
    {"run": "docker buildx build --load .\n  # docker push is not run here\ngit push origin x"},
])
def test_a_build_that_does_not_push_passes(tree, step):
    assert add(tree, {**PUSH_JOB, "steps": [step]}) == []


def test_a_local_action_that_pushes_is_refused(tree):
    action = tree / ".github/actions/push-it/action.yml"
    action.parent.mkdir()
    action.write_text(yaml.safe_dump({"runs": {"using": "composite", "steps": [{"run": "docker push x"}]}}))
    assert [r.split(":")[0] for r in mod.check(tree)] == ["actions/push-it"]


@pytest.mark.parametrize("old, new", [
    ("uses: ./.github/actions/attest-image", "run: 'true'"),
    ("    needs: [merge]\n", "    needs: [build]\n"),
    ("    needs: [merge]\n", "    needs: [merge, build]\n"),
    ("needs.merge.outputs.digest", "needs.build.outputs.digest"),
    ("if: ${{ github.ref == 'refs/heads/main' || startsWith(github.ref, 'refs/tags/') }}",
     "if: ${{ github.ref == 'refs/heads/main' }}"),
    ("        uses: ./.github/actions/attest-image",
     "        continue-on-error: true\n        uses: ./.github/actions/attest-image"),
])
def test_a_shared_build_that_stops_attesting_is_refused(tree, old, new):
    path = tree / ".github/workflows/_image-build.yml"
    text = path.read_text(encoding="utf-8")
    assert text.count(old) == 1
    path.write_text(text.replace(old, new), encoding="utf-8")
    refusals = list(mod.check(tree))
    assert refusals and all(r.startswith("_image-build.yml") for r in refusals)
