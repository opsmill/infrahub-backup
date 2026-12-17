# 21. `infrahub-collect` queries an external task manager database from its own process, or from a Job only on opt-in

**Status**: Accepted
**Date**: 2026-12-03
**Amends**: [ADR 0003](0003-read-only-collection.md) (a third exception) and [ADR 0020](0020-postgresql-access-through-psql-in-task-manager-db.md)
**Source**: rebase of pull request [#193](https://github.com/opsmill/infrahub-backup/pull/193) on [#172](https://github.com/opsmill/infrahub-backup/pull/172), decided by the PR author; `src/internal/app/collect_taskmanager_db_external.go`; `startExternalQueryWorkload` in `src/internal/app/external_capture.go`

## Context

The storage collectors of `infrahub-collect` run `psql` inside `task-manager-db` ([ADR 0019](0019-database-enforced-query-limits.md), [ADR 0020](0020-postgresql-access-through-psql-in-task-manager-db.md)). On Kubernetes, the task manager can use a PostgreSQL server outside the namespace, and then there is no `task-manager-db` container.

Pull request #172 lets `infrahub-backup` back up and restore such a database. It decides where the database is from positive evidence ([ADR 0012](0012-location-from-positive-evidence.md)), reads the endpoint from the Prefect connection URL of `task-manager`, verifies TLS by default ([ADR 0015](0015-verify-by-default-external-tls.md)), and runs the PostgreSQL client in a short-lived Job of its own image ([ADR 0008](0008-transient-workload-for-external-databases.md), [ADR 0017](0017-database-tools-in-the-infrahub-backup-image.md), [ADR 0018](0018-transient-workload-is-a-job.md)), or in its own process when it runs as a pod in the namespace. The host that runs the tool has no network path to the database ([ADR 0001](0001-shell-out-to-docker-kubectl-clis.md)).

`infrahub-collect` refuses that path for `--include-backup`, because collection creates no workload (ADR 0003). The `infrahub-backup` image does not ship the `infrahub-collect` binary, so collection seldom runs as a pod in the namespace.

## Decision

- The storage collectors reach an external task manager database through the location decision, endpoint, TLS decision and client of the backup path. The queries are the read-only, time-limited ones of ADR 0019.
- When `infrahub-collect` runs as a pod in the namespace and finds the PostgreSQL tools on its `PATH` (direct mode), `psql` runs as a child process and nothing is created in the namespace.
- Otherwise, the collectors create a Job with the role `query` only when the operator sets `--allow-external-db-job` (`INFRAHUB_ALLOW_EXTERNAL_DB_JOB`). Each collector creates its own Job, with a deadline that covers its queries, and gives it back when it ends. The credentials reach `psql` as they do for the backup Job: the deployment's own Secret when the `task-manager` variables that hold them are Secret keys, or else a Secret that the Job owns.
- Without the flag, both collectors are `skipped` with a reason that names the flag.
- `--include-backup` still refuses an external database.

## Consequences

- ADR 0003 has a third exception: the opt-in query Job, a transient resource of the tool's own, like the `--benchmark` pod.
- With the flag, the tool needs the permissions of the backup Job in the namespace: `create`, `get`, `delete` on jobs; `get`, `list`, `watch`, `delete` on pods; `create` on `pods/exec`; and `create`, `list`, `delete` on secrets when the Job owns its Secret. Without the flag, the permissions of collection do not change.
- The Job pulls the `infrahub-backup` image of the binary's version, or the image given with `--external-db-image`. A development build needs `--external-db-image`.
- A failed TLS handshake or certificate check has its own error kind, `TLS failed`, because its remedy, the certificate authority in the connection URL or `--external-db-insecure-tls`, is not the remedy of a rejected login.
- The endpoint comes from the connection URL of the `task-manager` container, or from `--postgres-address`. A connection URL in the operator's environment supplies the login only.
- On Docker Compose, a task manager database outside the deployment is still not reached.

## Alternatives Considered

- Running the queries in the `task-manager` container with Python and `asyncpg`, which already holds the connection URL and a network path: rejected for the reason in ADR 0020, the Prefect server is the single point of failure of the task pipeline.
- A Job on every run, without a flag: rejected, because a bundle tool handed to a customer creates nothing unless the operator asks (ADR 0003).
- Skipping an external database: rejected, because the storage figures would then be missing for every deployment with an external task manager database.
