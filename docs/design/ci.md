# CI: what a pull request runs, and the one check to require

| Field | Value |
|---|---|
| Status | **Built:** the `changes` job and `ci-result` in `.github/workflows/ci.yml`, with `ops/ci/ci-changes.py` and its tests; signed provenance and SBOMs for every image, and the check that holds image workflows to them (below). **Measured:** against the last 40 merged pull requests (below). **Not built:** a ruleset that requires `ci-result` (an organisation setting) |
| Related | goatcore's `docs/design/ci-discipline.md`, which holds the same pattern for goatcore |

## What runs

`ci.yml` has six jobs: `rust` (the `crates/` workspace), `rust-workspaces` (a matrix of
thirteen standalone Cargo workspaces under `ops/`), `zenoh-tls-link`, `go`,
`python-and-ansible` and `no-identifiers`. Until this change each ran on every pull
request, whatever it changed.

The `changes` job runs `ops/ci/ci-changes.py`, which reads the pull request's changed
paths and says which jobs can be affected. A job none of whose inputs changed is skipped.
The rules lean towards running. A moved file counts by its old path as well as its new one (`git diff --no-renames`):

| Job | Runs when a changed path is |
|---|---|
| every job | `ci.yml` or `ops/ci/` (the scripts the jobs run), or the event is a push to `main`, a manual run or a merge-queue run |
| `rust` | under `crates/`, or a file a crate compiles in (`include_str!`/`include_bytes!`, read from the sources, so a new one counts without a list to keep) |
| `rust-workspaces` | under one of the matrix directories, or a file one of them compiles in |
| `zenoh-tls-link` | any `Cargo.lock` or `Cargo.toml`, a vendored `zenoh-link-tls` copy, `ops/flashlight/` or `ops/zenoh-shims/feeds-shim/` |
| `go` | inside a Go module (a directory holding `go.mod`) |
| `python-and-ansible` | anything but Rust or Go sources and their manifests: its tests read files anywhere in the tree, Markdown and `docs/` included (a changelog under `ops/`, a schema under `docs/design/schemas/`) |
| `no-identifiers` | every change (not gated) |

## The one check to require

`ci-result` runs on every event (`if: always()`) after every job above. It passes when
each job passed or was skipped, and fails when one failed or was cancelled, or when
`changes` itself did not succeed. A ruleset can then require this single check, which
reports on every pull request and in a merge queue (`ci.yml` runs on `merge_group`),
however many jobs were skipped. Requiring the jobs themselves would block every pull
request that skips one.

## Images are published signed

Every image this repository publishes is built by `.github/workflows/_image-build.yml`,
which each `*-image.yml` calls. On `main` and on a release tag it pushes one index for
`linux/amd64` and `linux/arm64`. Its `attest` job then signs SLSA provenance and one SPDX
2.3 SBOM per platform with the index digest as subject, pushes them beside the image and
verifies them (`.github/actions/attest-image`). Any other ref, a pull request included,
builds and pushes nothing. `_image-build.yml` and the action are goatcore's files, and the
design is goatcore's
[sbom-and-provenance.md](https://github.com/usareur-af/goatcore/blob/main/docs/design/sbom-and-provenance.md).

Anyone can verify a published image:

```bash
gh attestation verify oci://ghcr.io/usareur-af/goat-mesh-health:latest --repo USAREUR-AF/goatstuff --signer-workflow USAREUR-AF/goatstuff/.github/workflows/_image-build.yml
```

Add `--predicate-type https://spdx.dev/Document/v2.3` to verify its SBOMs.

`ops/ci/check-images-attested.py` runs in the `python-and-ansible` job and keeps a new
workflow from publishing an unsigned image. It refuses:

| What the check refuses | Reason for refusing it |
|---|---|
| a job with `packages: write` that does not call `_image-build.yml` | that scope is what lets a job push to this repository's registry |
| a job with no token permissions named, or with `write-all` | the scope above could be held without showing in the file |
| a registry login or an image push in any other workflow or local action | a push can use a stored credential instead of the job's token |
| an `_image-build.yml` whose `attest` job is gone, can be skipped or may fail | every image depends on that one job |

## Measured

The last 40 merged pull requests, each with its own `pull_request` run of `ci.yml`, and
`ci-changes.py` run over each one's changed files (at this change's tree):

| | Before | With `changes` |
|---|---:|---:|
| jobs run | 709 | 212 |
| runner-minutes | 785 | 282 |

Of the 503 minutes the classification leaves out, `rust-workspaces` is 356,
`zenoh-tls-link` 61, `rust` 55, `go` 19 and `python-and-ansible` 11.

## Action pins are reachable

`workflow-lint.yml`'s `pin-reachability` job runs `ops/ci/check-action-pins-reachable.py`
(the same check as goatcore's). It refuses an action pinned to a commit that is on no tag
of that action and not in its default branch's history: a branch-only commit, which is
orphaned when upstream rebuilds the branch, or a fork-only commit. Nothing is exempt. It
settles each commit with `git ls-remote`, then a blobless fetch of the default branch and
the tags, and calls the compare API only when git cannot reach the repository. Built.

`dtolnay/rust-toolchain` versions itself by branch, so every use pins its `master` commit
with the toolchain as an input: `toolchain: 1.95.0` where the 1.95.0 branch was pinned,
`toolchain: stable` where the stable branch was.
