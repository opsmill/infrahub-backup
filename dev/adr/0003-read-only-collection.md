# 3. Collection is strictly read-only with respect to the workload lifecycle

**Status**: Accepted
**Date**: 2026-07-09
**Source**: specs/archive/003-collect-tool/spec.md (FR-010, SC-003)

## Context

`infrahub-backup` may stop and restart application containers while it snapshots the database (Neo4j Community). `infrahub-collect` is meant to be run against production instances at any time — including while they are degraded — and often by customers themselves. A diagnostic tool that could stop, restart, or scale a workload would be unsafe to hand out.

## Decision

`infrahub-collect` never stops, restarts, or scales any container, pod, or workload belonging to the deployment. It uses only read/exec operations (`pods/log`, `pods/exec`, `docker logs`, `docker exec`, `docker stats`, `kubectl top`). The stop/start/scale code paths in the shared backend are simply not reached by the collect plan.

Three deliberate exceptions, all operating on the **tool's own** transient resources, not the deployment's:

- `--benchmark` creates and then removes a short-lived benchmark container/pod it owns.
- `--include-backup` delegates to `CreateBackup`, whose documented behaviour may stop/restart app containers; this is opt-in and called out in the docs (see ADR 0006).
- `--allow-external-db-job` lets the task manager database collectors create a short-lived Job to query a database outside the deployment, and delete it after; this is opt-in (added by [ADR 0021](0021-collect-queries-an-external-task-manager-database-on-opt-in.md)).

Neither exception extends to creating or deleting objects that stand in for the deployment's own. Backing up a database that lives **outside** the cluster (spec 007) needs a transient Pod and Secret in the deployment's namespace, so `--include-backup` **declines** when a database resolves as external, naming `infrahub-backup create` as the tool that performs it. The decision above is therefore unqualified: nothing `infrahub-collect` does creates, deletes, or scales a workload in the deployment's namespace. `CreateBackup` is still reused unmodified (ADR 0006) — the run stops at the external path precisely so that this guarantee stays true rather than becoming a carve-out.

## Consequences

- Safe to run against a live or degraded production instance without risk of an outage attributable to the tool.
- Kubernetes RBAC for a default collection needs only read verbs plus `create` on `pods/exec` — no permission to create, delete, or scale workloads. The three exceptions above need more: `--benchmark` creates, watches, attaches to, and deletes its own pod, `--include-backup` patches the `deployments/scale` and `statefulsets/scale` subresources when the database runs Neo4j Community, and `--allow-external-db-job` creates and deletes a Job, and a Secret unless the `task-manager` container reads the database login from Secret keys. `docs/docs/collect/kubernetes-permissions.mdx` lists the exact permissions of the first two, and `docs/docs/collect/create.mdx` those of `--allow-external-db-job`.
- A deployment whose databases live outside the cluster gets no backup inside its bundle. That is the accepted cost: a bundle tool a customer can be handed because it provably cannot mutate their cluster is worth more than a backup collected alongside the diagnostics, and `infrahub-backup create` still takes that backup.
- Interrupt handling is simpler: there is no workload state to restore on SIGINT, only a staging directory to clean up.

## Alternatives Considered

- **Reuse the backup tool's stop/collect/start pattern for consistency** — rejected: it would make the tool unsafe for its core (production, degraded) use case and require elevated permissions.

## Corrections

- 2026-10-07 ([#170](https://github.com/opsmill/infrahub-backup/issues/170)): the second Consequences bullet originally read "Kubernetes RBAC for the tool needs only read/exec verbs — no write or scale permissions." That held only for a default collection and omitted the permissions the two exceptions need. The decision is unchanged.
