#!/usr/bin/env python3
"""ci-changes.py: which of ci.yml's jobs a change needs.

    ci-changes.py --event EVENT [--base REF --head REF] [--files PATH...]

Prints one `<job>=true|false` line per gated job of .github/workflows/ci.yml (rust,
rust_workspaces, zenoh_tls_link, go, python), the line `full=true|false`, and each
changed path with the jobs it needs, on stderr. ci.yml's `changes` job appends the
lines to $GITHUB_OUTPUT; its `ci-result` job counts a skipped job as passed.

The rules lean towards running: a job is skipped only when no changed path can be one
of its inputs.
  full     a push to main, a manual run, a merge-queue run, or a change to ci.yml or
           ops/ci/ (the scripts the jobs run) runs every job.
  rust     crates/, or a file a crate compiles in (include_str!/include_bytes!, read
           from the sources, so a new one counts without a list to keep).
  rust_workspaces  a matrix directory of ci.yml's rust-workspaces job, or a file one of
           them compiles in.
  zenoh_tls_link   any Cargo.lock or Cargo.toml, a vendored zenoh-link-tls copy,
           ops/flashlight/ or ops/zenoh-shims/feeds-shim/.
  go       a path inside a Go module (a directory holding go.mod).
  python   every path except Rust or Go sources and their manifests: its tests read
           files anywhere in the tree, Markdown and docs/ included (a changelog under
           ops/, a schema under docs/, the gym's documents).
no-identifiers is not gated: it runs on every change.
"""
import argparse
import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
CI_YML = ROOT / ".github/workflows/ci.yml"
JOBS = ["rust", "rust_workspaces", "zenoh_tls_link", "go", "python"]
FULL_EVENTS = {"push", "workflow_dispatch", "merge_group", "schedule"}
INCLUDE = re.compile(r'include_(?:str|bytes)!\(\s*"([^"]+)"')


def matrix_dirs(text: str) -> list[str]:
    """The `dir:` list of the rust-workspaces job's matrix in ci.yml."""
    out, inside = [], False
    for line in text.splitlines():
        s = line.strip()
        if s == "dir:":
            inside = True
            continue
        if inside:
            if s.startswith("- "):
                out.append(s[2:].strip().rstrip("/"))
            elif s:
                break
    return out


def included_files(root: Path, under: str) -> set[str]:
    """Repo-relative paths the Rust sources under `under` compile in."""
    found: set[str] = set()
    base = root / under
    if not base.is_dir():
        return found
    for rs in base.rglob("*.rs"):
        if "/target/" in rs.as_posix():
            continue
        try:
            text = rs.read_text(errors="replace")
        except OSError:
            continue
        for rel in INCLUDE.findall(text):
            p = (rs.parent / rel).resolve()
            try:
                found.add(p.relative_to(root.resolve()).as_posix())
            except ValueError:
                pass
    return found


def go_modules(root: Path) -> list[str]:
    out = subprocess.run(["git", "-C", str(root), "ls-files", "*go.mod"],
                         capture_output=True, text=True, check=True).stdout.split()
    return sorted(str(Path(p).parent) for p in out)


def under(path: str, prefix: str) -> bool:
    return path == prefix or path.startswith(prefix.rstrip("/") + "/")


def is_rust_or_go_source(path: str) -> bool:
    name = Path(path).name
    return (path.endswith((".rs", ".go")) or name in ("Cargo.toml", "Cargo.lock", "go.mod", "go.sum",
                                                    "rust-toolchain.toml", "clippy.toml", "rustfmt.toml"))


def classify(paths: list[str], event: str, root: Path = ROOT) -> tuple[bool, dict[str, bool], dict[str, list[str]]]:
    """(full, job -> needed, path -> the jobs it needs)."""
    dirs = matrix_dirs((root / ".github/workflows/ci.yml").read_text())
    crate_inputs = included_files(root, "crates")
    ws_inputs: set[str] = set()
    for d in dirs:
        ws_inputs |= included_files(root, d)
    modules = go_modules(root)
    full = event in FULL_EVENTS
    need = {j: False for j in JOBS}
    why: dict[str, list[str]] = {}
    for p in paths:
        jobs = []
        if p == ".github/workflows/ci.yml" or under(p, "ops/ci"):
            full = True
            jobs.append("full")
        if under(p, "crates") or p in crate_inputs:
            jobs.append("rust")
        if any(under(p, d) for d in dirs) or p in ws_inputs:
            jobs.append("rust_workspaces")
        if (Path(p).name in ("Cargo.lock", "Cargo.toml") or "/vendor/zenoh-link-tls" in "/" + p
                or under(p, "ops/flashlight") or under(p, "ops/zenoh-shims/feeds-shim")):
            jobs.append("zenoh_tls_link")
        if any(under(p, m) for m in modules):
            jobs.append("go")
        if not is_rust_or_go_source(p):
            jobs.append("python")
        for j in jobs:
            if j in need:
                need[j] = True
        why[p] = jobs
    if full:
        need = {j: True for j in JOBS}
    return full, need, why


def changed(root: Path, base: str, head: str) -> list[str]:
    # --no-renames: a moved file is listed by its old path as well as its new one, so a
    # move out of crates/ still runs rust.
    out = subprocess.run(["git", "-C", str(root), "diff", "--name-only", "--no-renames", f"{base}...{head}"],
                         capture_output=True, text=True, check=True).stdout
    return [p for p in out.splitlines() if p]


def main(argv: list[str]) -> int:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--event", required=True)
    ap.add_argument("--base")
    ap.add_argument("--head", default="HEAD")
    ap.add_argument("--files", nargs="*")
    a = ap.parse_args(argv)
    paths: list[str] = []
    if a.files is not None:
        paths = a.files
    elif a.event in FULL_EVENTS:
        pass
    elif a.base:
        paths = changed(ROOT, a.base, a.head)
    else:
        ap.error("--base or --files is needed for this event")
    full, need, why = classify(paths, a.event)
    for p, jobs in why.items():
        print(f"{p}: {', '.join(jobs) or 'no gated job'}", file=sys.stderr)
    print(f"full={'true' if full else 'false'}")
    for j in JOBS:
        print(f"{j}={'true' if need[j] else 'false'}")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
