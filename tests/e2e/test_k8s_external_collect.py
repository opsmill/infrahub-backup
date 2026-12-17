"""E2E tests: Kubernetes with the task manager database outside the namespace, and infrahub-collect.

Covers ADR 0021. Without `--allow-external-db-job`, both storage collectors are skipped with a
reason that names the flag, and the run creates nothing in the namespace. With it, each
collector queries the database from a Job of its own, and the run leaves no transient object
behind.

Both cases only read the database, so they can share a deployment with the backup and
restore suites. They skip by name until the environment declares an external task manager
database; see the external-topology block in `tests/e2e/conftest.py`.
"""

import json
from pathlib import Path

import pytest

from tests.e2e.conftest import (
    SERVICE_TASK_MANAGER_DB,
    external_db_env,
    external_db_image_args,
    requires_external_db,
    transient_objects_after_run,
)
from tests.helpers.bundle import (
    STORAGE_BREAKDOWN_MEMBER,
    assert_storage_breakdown,
    assert_storage_collected,
    find_bundle,
    read_bundle_archive,
    read_bundle_member,
)
from tests.helpers.utils import run_collect

STORAGE_COLLECTORS = ("task-manager-db-storage", "task-manager-db-storage-breakdown")

# From src/internal/app/collect_taskmanager_db_external.go.
ALLOW_EXTERNAL_DB_JOB_FLAG = "--allow-external-db-job"


def _collect(
    binary: str, namespace: str, output_dir: Path, args: list[str], env: dict[str, str]
) -> tuple[Path, set[str], dict]:
    """Run `infrahub-collect create` with the breakdown requested, and return the bundle."""
    run_collect(
        binary,
        [
            "--k8s-namespace",
            namespace,
            *args,
            "--output-dir",
            str(output_dir),
            "create",
            "--include-task-manager-storage",
        ],
        env=env,
    )
    bundle = find_bundle(output_dir)
    file_names, manifest = read_bundle_archive(bundle)
    return bundle, file_names, manifest


def _entry(manifest: dict, name: str) -> dict:
    return next(entry for entry in manifest["collectors"] if entry["name"] == name)


@pytest.mark.e2e
@pytest.mark.k8s
@requires_external_db(SERVICE_TASK_MANAGER_DB)
async def test_collect_skips_an_external_task_manager_database_without_the_flag(
    infrahub_k8s_external, external_topology, collect_binary, tmp_path
):
    """Without the flag, the collectors are skipped, name the flag, and create nothing."""
    namespace = infrahub_k8s_external["namespace"]
    kubeconfig = infrahub_k8s_external["kubeconfig_path"]

    _, _, manifest = _collect(
        collect_binary,
        namespace,
        tmp_path / "bundles",
        external_db_image_args(infrahub_k8s_external),
        {"KUBECONFIG": kubeconfig, **external_db_env(external_topology)},
    )

    for name in STORAGE_COLLECTORS:
        entry = _entry(manifest, name)
        assert entry["status"] == "skipped", f"{name} = {entry}, want skipped"
        assert ALLOW_EXTERNAL_DB_JOB_FLAG in entry.get("reason", ""), f"{name} reason does not name the flag: {entry}"

    left_behind = await transient_objects_after_run(kubeconfig, namespace)
    assert left_behind == [], f"a run without the flag created transient objects: {left_behind}"


@pytest.mark.e2e
@pytest.mark.k8s
@requires_external_db(SERVICE_TASK_MANAGER_DB)
async def test_collect_queries_an_external_task_manager_database_with_the_flag(
    infrahub_k8s_external, external_topology, collect_binary, tmp_path
):
    """With the flag, both storage files are collected from a Job, and no Job is left behind."""
    namespace = infrahub_k8s_external["namespace"]
    kubeconfig = infrahub_k8s_external["kubeconfig_path"]

    bundle, file_names, manifest = _collect(
        collect_binary,
        namespace,
        tmp_path / "bundles",
        [*external_db_image_args(infrahub_k8s_external), ALLOW_EXTERNAL_DB_JOB_FLAG],
        {"KUBECONFIG": kubeconfig, **external_db_env(external_topology)},
    )

    assert_storage_collected(bundle, file_names, manifest)

    breakdown = _entry(manifest, "task-manager-db-storage-breakdown")
    assert breakdown["status"] == "success", f"task-manager-db-storage-breakdown = {breakdown}, want success"
    assert STORAGE_BREAKDOWN_MEMBER in file_names, f"{STORAGE_BREAKDOWN_MEMBER} missing from a successful run"
    assert_storage_breakdown(json.loads(read_bundle_member(bundle, STORAGE_BREAKDOWN_MEMBER)))

    left_behind = await transient_objects_after_run(kubeconfig, namespace)
    assert left_behind == [], f"transient objects survived the run: {left_behind}"
