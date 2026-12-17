#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""Refuse a workflow that can publish a container image without attesting it.

.github/workflows/_image-build.yml is the one place an image is pushed from. Its
`attest` job signs provenance and one SBOM per platform for the pushed index and
verifies them. This check holds every other workflow to calling it:

  - a job that may write packages calls _image-build.yml and does nothing else;
  - every job's token permissions are named, on the job or the workflow, and
    none is write-all, so the rule above can be read from the file;
  - no other workflow or local action logs in to a registry or pushes an image;
  - _image-build.yml itself still attests the index its `merge` job pushed, on
    main and on a tag.

Usage: check-images-attested.py [repo root]   (default: current directory)
Exit 1 and list each refusal. Design: docs/design/ci.md.
"""
import re
import sys
from pathlib import Path

import yaml

SHARED = "_image-build.yml"
CALL = "./.github/workflows/" + SHARED
ATTEST = "./.github/actions/attest-image"
ATTEST_IF = "github.ref == 'refs/heads/main' || startsWith(github.ref, 'refs/tags/')"
DIGEST = "${{ needs.merge.outputs.digest }}"
USE_SHARED = f"publish the image by calling {CALL}, which attests it"

LOGIN_ACTION = re.compile(r"^(docker/login-action|redhat-actions/podman-login|redhat-actions/push-to-registry)@")
PUSH_COMMAND = re.compile(
    r"\b(docker|podman|buildah|crane|oras|skopeo|regctl|helm registry)\s+(image\s+)?(login|push|copy|cp)\b"
    r"|\bauth login\b.*\bghcr\.io\b"
    r"|\bimagetools\s+create\b"
    r"|(?<!\S)--push\b"
    r"|\bpush=true\b"
    r"|(?<!\S)(-o|--output)[\s=]*[\"']?\S*\btype=registry\b"
)


def steps_publish(steps):
    """Why these steps can publish an image, or None."""
    for step in steps or []:
        uses = str(step.get("uses", ""))
        if LOGIN_ACTION.match(uses):
            return f"uses {uses.split('@')[0]}"
        if uses.startswith("docker/build-push-action@"):
            given = step.get("with") or {}
            pushes = str(given.get("push", "false")).lower() != "false"
            # `type=registry` is buildx's name for `type=image,push=true`.
            if pushes or re.search(r"\bpush=(?!false\b)|\btype=registry\b", str(given.get("outputs", ""))):
                return "pushes from docker/build-push-action"
        # Only a line that is all comment is dropped: a `#` later in a line may be
        # inside quotes, with a command after it. A trailing backslash continues
        # a command, but not a comment, so the comments go first.
        script = re.sub(r"(?m)(?<!\\\n)^[ \t]*#.*$", "", str(step.get("run", "")))
        script = re.sub(r"\\\n\s*", " ", script)
        found = PUSH_COMMAND.search(script)
        if found:
            return f"runs `{found.group(0).strip()}`"
    return None


def check_caller(name, workflow):
    for job_name, job in workflow["jobs"].items():
        where = f"{name}: job {job_name}"
        permissions = job.get("permissions", workflow.get("permissions"))
        if permissions is None:
            yield f"{where} names no token permissions, on the job or the workflow"
        elif permissions == "write-all":
            yield f"{where} has permissions: write-all; name the scopes it needs"
        elif isinstance(permissions, dict) and permissions.get("packages") == "write" and job.get("uses") != CALL:
            yield f"{where} may write packages; {USE_SHARED}"
        why = steps_publish(job.get("steps"))
        if why:
            yield f"{where} {why}; {USE_SHARED}"


def check_shared(workflow):
    jobs = workflow["jobs"]
    attesting = [
        (job, step) for job in jobs.values() for step in job.get("steps") or [] if step.get("uses") == ATTEST
    ]
    if len(attesting) != 1:
        yield f"{SHARED}: exactly one step must use {ATTEST}, found {len(attesting)}"
        return
    job, step = attesting[0]
    condition = re.sub(r"^\$\{\{\s*|\s*\}\}$", "", str(job.get("if", ""))).strip()
    needs = job.get("needs") or []
    if condition != ATTEST_IF:
        yield f"{SHARED}: the attest job must run on `{ATTEST_IF}`, not `{condition}`"
    if ([needs] if isinstance(needs, str) else needs) != ["merge"]:
        # A second job that is skipped would skip attest after merge has pushed.
        yield f"{SHARED}: the attest job must need the merge job, which pushes the index, and no other"
    if (step.get("with") or {}).get("digest") != DIGEST:
        yield f"{SHARED}: the attest step must take its digest from {DIGEST}"
    if "if" in step or job.get("continue-on-error") or step.get("continue-on-error"):
        yield f"{SHARED}: the attest step must not be conditional or allowed to fail"


def check(root):
    github = Path(root) / ".github"
    workflows = sorted([*(github / "workflows").glob("*.yml"), *(github / "workflows").glob("*.yaml")])
    if not any(p.name == SHARED for p in workflows):
        yield f"{SHARED}: not found under {github / 'workflows'}"
    for path in workflows:
        workflow = yaml.safe_load(path.read_text(encoding="utf-8"))
        yield from check_shared(workflow) if path.name == SHARED else check_caller(path.name, workflow)
    for path in sorted([*github.glob("actions/**/action.yml"), *github.glob("actions/**/action.yaml")]):
        action = path.parent.relative_to(github).as_posix()
        if "./.github/" + action == ATTEST:
            continue
        why = steps_publish(yaml.safe_load(path.read_text(encoding="utf-8"))["runs"].get("steps"))
        if why:
            yield f"{action}: {why}; {USE_SHARED}"


def main():
    refusals = list(check(sys.argv[1] if len(sys.argv) > 1 else "."))
    for refusal in refusals:
        print(f"::error::{refusal}")
    if refusals:
        return 1
    print("check-images-attested: every image workflow publishes through " + SHARED)
    return 0


if __name__ == "__main__":
    sys.exit(main())
