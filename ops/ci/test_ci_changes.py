"""ops/ci/ci-changes.py: a job is skipped only when no changed path can be one of its inputs."""
import importlib.util
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
spec = importlib.util.spec_from_file_location("ci_changes", ROOT / "ops/ci/ci-changes.py")
cc = importlib.util.module_from_spec(spec)
spec.loader.exec_module(cc)


def need(paths, event="pull_request"):
    return cc.classify(paths, event)[1]


def test_documents_run_python_alone():
    # Python tests read Markdown and files under docs/ (a changelog under ops/, a schema
    # under docs/design/schemas/), so a document runs python and nothing compiled.
    for p in ("README.md", "docs/design/flashlight.md", "docs/design/schemas/geo/track.v1.schema.json"):
        n = need([p])
        assert n["python"], p
        assert not (n["rust"] or n["rust_workspaces"] or n["go"] or n["zenoh_tls_link"]), p
    # A changelog a pytest reads (ops/ansible/roles/goat-feeds/tests/test_release_version.py),
    # inside the goat-feeds Go module: python and go.
    n = need(["ops/serve/goat-feeds/CHANGELOG.md"])
    assert n["python"] and n["go"]


def test_a_move_out_of_crates_runs_rust(tmp_path):
    import subprocess
    def git(*a):
        subprocess.run(["git", "-C", str(tmp_path), *a], check=True, capture_output=True)
    git("init", "-q", "-b", "main"); git("config", "user.email", "t@example.org"); git("config", "user.name", "t")
    (tmp_path / "crates/x/src").mkdir(parents=True)
    (tmp_path / "crates/x/src/m.rs").write_text("pub fn m() {}\n" * 20)
    git("add", "-A"); git("commit", "-q", "-m", "base")
    (tmp_path / "docs").mkdir()
    git("mv", "crates/x/src/m.rs", "docs/m.rs.md"); git("commit", "-q", "-m", "move")
    paths = cc.changed(tmp_path, "HEAD~1", "HEAD")
    assert "crates/x/src/m.rs" in paths and "docs/m.rs.md" in paths
    assert need(paths)["rust"]


def test_ci_yml_or_its_scripts_run_everything():
    for p in (".github/workflows/ci.yml", "ops/ci/check-bash-portability.sh"):
        assert all(need([p]).values()), p


def test_events_that_are_not_a_pull_request_run_everything():
    for event in ("push", "workflow_dispatch", "merge_group"):
        assert all(need([], event).values()), event


def test_a_file_a_crate_compiles_in_runs_rust():
    # crates/netvis compiles in ops/warrant/port-sets.yaml; the design-system CSS too.
    inputs = cc.included_files(ROOT, "crates")
    assert "ops/warrant/port-sets.yaml" in inputs
    assert need(["ops/warrant/port-sets.yaml"])["rust"]
    assert need(["docs/design-system/colors_and_type.css"])["rust"]


def test_each_matrix_directory_runs_rust_workspaces():
    dirs = cc.matrix_dirs((ROOT / ".github/workflows/ci.yml").read_text())
    assert "ops/flashlight" in dirs and len(dirs) >= 10
    for d in dirs:
        assert need([f"{d}/src/main.rs"])["rust_workspaces"], d


def test_a_go_module_runs_go_and_rust_source_does_not_run_python():
    n = need(["ops/herd-connector/main.go"])
    assert n["go"] and not n["python"] and not n["rust"]
    n = need(["crates/netvis/src/api.rs"])
    assert n["rust"] and not n["python"] and not n["go"]


def test_any_lockfile_or_vendored_copy_runs_zenoh_tls_link():
    assert need(["ops/serve/whatever/Cargo.lock"])["zenoh_tls_link"]
    assert need(["ops/goat-trashgoat/vendor/zenoh-link-tls/src/lib.rs"])["zenoh_tls_link"]


def test_anything_else_runs_python():
    for p in ("ops/ansible/roles/x/tasks/main.yml", "ops/serve/goat-map/app.py", "ops/x/Dockerfile",
              ".github/workflows/pages.yml"):
        assert need([p])["python"], p
