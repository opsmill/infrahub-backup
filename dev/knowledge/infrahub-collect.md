<!-- Extracted from specs/003-collect-tool on 2026-07-09; updated from specs/006-taskmgr-db-storage on 2026-10-26; extracted from specs/archive/006-taskmgr-db-storage on 2026-11-12 -->

# Infrahub Collect

## Overview

`infrahub-collect` is the third CLI binary in this repo. It gathers a **troubleshooting bundle** — service logs, diagnostic status, configuration, and metrics — from a Docker Compose or Kubernetes Infrahub deployment into a single local archive for OpsMill support. It replaces the Python `invoke bundle collect` script and adds first-class Kubernetes support. Collection is strictly read-only (see [ADR 0003](../adr/0003-read-only-collection.md)).

Like the other binaries, the entry point (`src/cmd/infrahub-collect`) is thin Cobra wiring; all logic lives in `src/internal/app` (`collect*.go`, `masking.go`).

## CLI surface

```text
infrahub-collect [global-flags] <command>
  create                Collect a troubleshooting bundle
  environment detect    Detect the deployment environment (shared)
  environment list      List detected Docker projects / K8s namespaces (shared)
  version               Print the build version (shared)
```

Flags and their `INFRAHUB_*` environment equivalents:

| Flag | Default | Env | Scope |
|------|---------|-----|-------|
| `--project` | auto-detect | `INFRAHUB_PROJECT` | global (shared) |
| `--k8s-namespace` | auto-detect | `INFRAHUB_K8S_NAMESPACE` | global (shared) |
| `--output-dir` | `./infrahub_bundles` | `INFRAHUB_OUTPUT_DIR` | global (collect) |
| `--log-format` | `text` | `INFRAHUB_LOG_FORMAT` | global (shared) |
| `--log-lines` | `100000` | `INFRAHUB_LOG_LINES` | `create` |
| `--include-backup` | `false` | `INFRAHUB_INCLUDE_BACKUP` | `create` |
| `--include-queries` | `false` | `INFRAHUB_INCLUDE_QUERIES` | `create` |
| `--benchmark` | `false` | `INFRAHUB_BENCHMARK` | `create` |
| `--include-task-manager-storage` | `false` | `INFRAHUB_INCLUDE_TASK_MANAGER_STORAGE` | `create` |
| `--allow-external-db-job` | `false` | `INFRAHUB_ALLOW_EXTERNAL_DB_JOB` | `create` |
| `--telemetry-days` | `30` | `INFRAHUB_TELEMETRY_DAYS` | `create` |
| `--include-traces` | `false` | `INFRAHUB_INCLUDE_TRACES` | `create` |
| `--traces-since` | `2h` | `INFRAHUB_TRACES_SINCE` | `create` |
| `--traces-start`, `--traces-end` | unset | `INFRAHUB_TRACES_START`, `INFRAHUB_TRACES_END` | `create` |
| `--traces-min-duration` | `1s` | `INFRAHUB_TRACES_MIN_DURATION` | `create` |
| `--traces-max-size` | `100` (MB) | `INFRAHUB_TRACES_MAX_SIZE` | `create` |
| `--traces-tempo-url` | unset | `INFRAHUB_TRACES_TEMPO_URL` | `create` |

The `--traces-*` options are validated in the `create` handler (`ValidateTraceOptions`) before any collector runs; a `--traces-*` option without `--include-traces` is an error. The two tokens, `INFRAHUB_TRACES_TEMPO_TOKEN` and `INFRAHUB_TRACES_API_TOKEN`, have no flag and are read with `os.LookupEnv`, not viper, so they never reach a command line or viper's debug output. When a variable is not set and stdin is a terminal, `ReadTraceTokens` asks for it with `term.ReadPassword`, also before any collector runs, so no collector waits for input.

`create` exits 0 whenever the archive is produced — including a partial bundle with failed collectors. It exits 1 only for no usable environment, an unwritable output directory, or an archiving failure.

## Bundle layout

Output: `<output-dir>/support_bundle_<YYYYMMDD_HHMMSS>.tar.gz`, everything under a top-level `bundle/`, identical on Docker and Kubernetes:

```text
bundle/
├── bundle_information.json   # manifest (see below)
├── logs/<service>/           # one file per replica; *.previous.log for restarted k8s containers
├── database/                 # Neo4j neo4j.log, debug.log (+ full /logs with --include-queries)
├── message-queue/            # RabbitMQ queues/exchanges/bindings/connections/channels/status/environment
├── cache/                    # Redis info/clients/config(masked)/slowlog/dbsize
├── task-worker/<replica>/    # Prefect worker state per replica
├── task-manager/             # work pools, queues, flow runs (+ pending/running flow & task runs), events, automations
├── task-manager-db/          # storage.json (every run); storage-breakdown.json (with --include-task-manager-storage)
├── server/                   # version, pip list, API info/config/schema, env (masked)
├── telemetry/                # infrahubctl telemetry export (last --telemetry-days, default 30)
├── traces/                   # only with --include-traces: NNNN-<traceID>.json, OTLP JSON, slowest first
├── metrics/                  # docker stats / kubectl top
└── benchmark/                # only when --benchmark ran successfully
```

The task-manager collector captures its state through the Prefect CLI (`taskManagerDumps`), plus recent events via an embedded script (`collect_prefect_events.py` → `events.json`) because the CLI has no non-streaming events command. Both run in a `task-worker` where one is deployed, falling back to the `task-manager` container otherwise (`taskManagerQueryService`) — the bundle layout is the same either way, only the exec host moves. A worker is already an API client of the task manager (its `PREFECT_API_URL` points there, which is why `taskWorkerDumps`' unwrapped `prefect work-pool ls` works), so the listings spend a worker's memory rather than the Prefect server's. The server is the single point of failure for the whole task pipeline: a field bundle showed `prefect flow-run ls --limit 200 --output json` SIGKILLed inside the server container (exit code 137, the CLI materializes every recent flow run including its parameters), after which the next dump reported a stream error and the one after that `container not found` — the collector had taken the task manager down with it. Beyond the recent `flow-runs.json` (unfiltered, `--limit 200`), two extra dumps capture the **pending and running** work operators reach for when the task manager is stuck: `flow-runs-pending-running.json` and `task-runs-pending-running.txt`, each a `prefect <resource> ls --state-type PENDING --state-type RUNNING --limit 200`. Filtering explicitly matters because the unfiltered `flow-run ls` returns only the most recent runs regardless of state (so in-flight work is buried beyond the limit on a busy instance), and there is no unfiltered task-run listing at all. `--state-type` is stable across Prefect 2.x and 3.x.

Dump format follows what the CLI supports: only `flow-run ls` accepts `--output json`, so the flow-run dumps are JSON (`.json`) while `work-pool ls`, `work-queue ls`, `task-run ls`, and `automation ls` — which have no JSON option on the list command (only their `inspect` subcommands do) — stay plain text (`.txt`). `--output json` is a Prefect 3.x flag, so on an older Prefect the flow-run dumps produce a partial-failure reason and a `.err.txt` holding the CLI error rather than JSON.

### Dump files hold the payload, failures go to `.err.txt`

Two rules keep a dump file trustworthy, both learned from a field bundle whose `task-manager/*.json` files held prose instead of JSON:

- **Only stdout reaches the dump file.** Exec dumps capture stdout and stderr separately (`separateExecer` → `ExecSeparateContext`/`ExecReplicaSeparate`, backed by `runCommandSeparateContext`). Merged output let kubectl's `Defaulted container "x" out of: …` notice — emitted on every multi-container pod — prepend prose to every dump, silently making each `.json` unparseable even on a **successful** run. A successful command's stderr is logged at debug level and not staged.
- **A failed dump never writes the file it names.** Its diagnostics go to a sibling `<name>.err.txt` (`dumpFailurePath`, `writeDumpFailure`) holding the command, the error, and both streams — masked with the dump's own mask. So a present `flow-runs.json` always parses, and `flow-runs.err.txt` explains why the JSON is absent. This generalizes what `events.err.txt` (FIX-8) and `telemetry-export.err.txt` already did; it applies to every exec dump, including the per-replica `task-worker/` dumps and `server/`'s API documents.

The telemetry collector runs `infrahubctl telemetry export --start-date <now-N days>` inside `task-worker` (the container whose infrahubctl already targets the API, per `infrahub-backup`'s `infrahubctl task list`), then copies the JSON out to `telemetry/telemetry-export.json`. It is read-only — the export pulls stored snapshots through the API — and always-on; a non-positive `--telemetry-days` falls back to 30. Telemetry is anonymous product-usage data (no PII/secrets), so the export is staged unmasked. Outcomes: `task-worker` not deployed → `skipped`; a `true` probe run before the export fails (the API server refused `pods/exec`, the container is stopped) or times out (`collectExecTimeout`) → `failed`, because the collector could not confirm that commands run in the container (a timeout kills the local `kubectl` or `docker` process, so whether `true` ran in the container is not known); a failing export (no snapshots in the window, an Infrahub version without the telemetry API, a timeout) degrades to `skipped` — like `--benchmark` — with the CLI output preserved in `telemetry/telemetry-export.err.txt`; a local staging error (creating the directory, copying the file out) is also `failed`. The probe exists because kubectl exits 1 both when the API server refuses the exec and when the export itself fails, so the export's error alone cannot tell the two apart. `infrahubctl telemetry export` exits non-zero and writes no file when there are no snapshots, which is why a missing export is treated as skipped rather than failed.

The probe, the export, the copy-out and the `rm -f` cleanup all run in one `task-worker` replica, picked from `ServiceReplicas` by `pickTelemetryReplica` (a running container first, then a container named after the service, so a sidecar in a Kubernetes pod is passed over). Service-level exec and copy are not enough on a scaled Docker Compose service: `docker compose exec` runs in the lowest-numbered running container, while `docker compose cp` without `--index` reads from the first container the daemon lists, which after a scale-up is the newest one. The export would then be written in one container and looked for in another. Failing to enumerate the replicas also marks the collector `failed`.

### Traces collector

`tracesCollector` (`collect_traces.go`) runs after `telemetry` and before `metrics`, only with `--include-traces`. It sends its Tempo requests from the host with `net/http`, not through an exec, so it works while the Infrahub pods are down. The deployment's Tempo is found through the optional `tempoLocator` capability: `docker compose port infrahub-tempo 3200` on Docker, and on Kubernetes the service labelled `app.kubernetes.io/name=tempo` in the Infrahub namespace with a `kubectl port-forward` to port 3100 that stops when the collector ends (`collect_traces_backends.go`). `--traces-tempo-url` replaces the locator. Tempo absent, not answering, or a missing Kubernetes permission (`list`/`get` on `services`, `get`/`list` on `pods`, `create` on `pods/portforward`; `kubectl port-forward service/…` reads the service and a pod behind it before it opens the port) → `skipped` with a reason that names `--traces-tempo-url`.

Flow: one TraceQL search `{ traceDuration > <min> }` with `limit=10000` (`tracesSearchLimit`). When a search returns the limit, more traces may exist and Tempo's subset is not the slowest one, so the collector searches again with the minimum duration doubled and records `search_limit_reached` and `min_duration_used`. It sorts the results by `durationMs` (Tempo does not), then fetches each trace with `GET /api/v2/traces/<id>` (or `GET /api/traces/<id>` when the first answers 404: Tempo before 2.6, such as the 2.5.0 of the `infrahub-observability` Helm chart, has no `/api/v2/traces` route, and its answer lists the resource spans under `batches`), filters it, and writes it, until `--traces-max-size` (the first trace that does not fit stops the loop) or the 5-minute limit (`tracesTimeLimit`, recorded as `success` with `time_limit_reached`). Tempo can drop the leading zeros of a trace ID in the search answer; `normalizeTraceID` pads it to 32 hex characters. A fetch error after some traces is `failed` with a reason that starts with `partial`; the written traces stay.

The filter (`collect_traces_filter.go`) is an allow-list read from the embedded `traces_attributes.json`: resource keys, keys by span name, and keys by span kind. The same file lists the keys removed on purpose. Decoding into narrow OTLP structs drops everything else (events, links, `status.message`, scopes). Tempo returns IDs in base64, which an OTLP HTTP receiver rejects (`400 length mismatch`), so the filter converts the trace, span and parent span IDs to lowercase hex; the written files then load into another Tempo with `POST /v1/traces`.

With `INFRAHUB_TRACES_API_TOKEN`, the collector also reads `GET /api/troubleshooting/trace-sample-ratio` inside `infrahub-server` (Infrahub 1.12+). The token goes on the stdin of the command (`stdinExecer` → `ExecStdinContext`, a time-limited collect-only variant of `ExecWritePipe`), not on its command line. The ratio never changes the collector's status; when it is not read, the output says why.

## Task manager database storage

Two collectors report the storage use of the task manager database. Both run `psql` inside `task-manager-db` through `runTaskManagerDBQuery` (`collect_taskmanager_db.go`), in read-only sessions with time limits that PostgreSQL enforces ([ADR 0019](../adr/0019-database-enforced-query-limits.md)). The password reaches `psql` on stdin, so it is in no argument of a process on the operator's host. On Kubernetes, a task manager database outside the deployment is queried from a workload of the tool's own instead (see [A task manager database outside the deployment](#a-task-manager-database-outside-the-deployment)). Both collectors are `skipped` with the reason `service not deployed; the task manager may use an external PostgreSQL server` when `task-manager-db` runs in the deployment but has no replica, which on Docker Compose is also the case of an external database.

- `task-manager-db-storage` runs on every `create`, right after `task-manager-state`. One catalog query (`storageQuery`, 60-second limit) writes `task-manager-db/storage.json`: the database size, when PostgreSQL last reset its statistics, and for every table in `pg_stat_user_tables` the data, index and TOAST sizes, the live and dead row estimates and the last vacuum times. Each table's total is the sum of the data, index and TOAST sizes from one set of size calls (`pg_table_size`, `pg_indexes_size`, and `pg_total_relation_size` of the TOAST table), so the parts always add up. The data size has a floor of 0, in case the TOAST table grows between two calls.
- `task-manager-db-storage-breakdown` runs only with `--include-task-manager-storage`, first among the opt-in collectors, so before `benchmark` and `backup`; without the flag it is `skipped` with the reason `not requested`. A catalog query (`to_regclass`) finds which of the seven tables of `breakdownTables` exist, and a table that does not is recorded as `absent`. Then one query per table, `SELECT COALESCE(json_agg(b.g), '[]'::json) FROM (… GROUP BY …) b`, returns the row count and the oldest and newest timestamps of each group, with a 5-minute limit and with hash joins, merge joins and parallel workers turned off. `storage-breakdown.json` records each table's status. When a table fails, the collector returns `partial storage breakdown: <table>: <reason>; …` as a plain error that does not wrap the table's timeout, so the manifest keeps the table names ([collectors.md](../guidelines/collectors.md)).

A failed storage query, or a failed catalog query of the breakdown, writes its diagnostics with the password masked to `storage.err.txt` or `storage-breakdown.err.txt`.

`resolveTaskManagerDBCredentials` resolves the login once per run and caches it on the collect context for both collectors, in this order:

1. `PREFECT_SERVER_DATABASE_CONNECTION_URL` or `PREFECT_API_DATABASE_CONNECTION_URL` in the operator's environment.
2. The same variables in the `env` output of `task-manager`.
3. `POSTGRES_USER`, `POSTGRES_PASSWORD`, and `POSTGRES_DB` or `POSTGRES_DATABASE` in the `env` output of `task-manager-db`, used when the user or the password is set, and read only when `task-manager-db` runs in the deployment. Without `POSTGRES_USER`, the user is `postgres`, which both the official and the Bitnami image create. Without `POSTGRES_PASSWORD`, for example when the image reads it from `POSTGRES_PASSWORD_FILE`, the password is the default. Without a database variable, the database is the one named after the user, as the official `postgres` image creates it. This step keeps the figures available when the Prefect server is down, which is common when the database has filled its disk.
4. The defaults of the backup tool: user `postgres`, password `prefect`, database `prefect`.

The `env` output of both containers holds secrets and is never written to the bundle or the log. Only the source of the credentials is logged, at debug level. A Prefect connection string is parsed by `parsePrefectConnection` alone, in the URL form or in the keyword/value form, so a user, password or database that it leaves out takes the default, never a value from `PGUSER`, `PGPASSWORD`, `PGDATABASE`, `~/.pgpass` or the operating-system user of the machine that runs the tool. A URL that does not parse is ignored with a warning that names its variable, its source and the part that does not parse, such as a port that is not a number, without quoting the URL: the URL holds the password, and Go's parse error can quote part of it.

The size functions (`pg_total_relation_size`, `pg_table_size`, `pg_indexes_size`) take an `ACCESS SHARE` lock on each table, so they wait only for an `ACCESS EXCLUSIVE` lock, the one lock mode that conflicts with it. Many forms of `ALTER TABLE`, `VACUUM FULL` and `TRUNCATE` take that lock, for example during a task manager upgrade or migration. `to_regclass` and `pg_stat_user_tables` take no lock on the table. Each breakdown query takes an `ACCESS SHARE` lock on the table it reads and on the tables it joins (`breakdownTables`): `flow` for `flow_run`, and `flow_run` and `flow` for `task_run` and `log`. While an `ACCESS EXCLUSIVE` lock is held for longer than the limits, `task-manager-db-storage` therefore fails with `timed out after 60s`, the breakdown's catalog query still returns, and each breakdown table that reads or joins the locked table fails with `timed out after 300s`. A lock on `flow_run` or on `flow` fails three tables: `flow_run`, `task_run` and `log`. In the other direction, a schema change that asks for its lock while a breakdown query runs waits until the query ends, and while it waits, PostgreSQL makes every later query on that table wait behind it, including the queries of the task manager. The end-to-end test showed that a lock on `artifact` also makes `task-manager-state` (`prefect flow-run ls`) wait until its own 60-second limit.

`INFRAHUB_TASK_MANAGER_DB_QUERY_TIMEOUT` is for tests only and is not in the user documentation. It takes a Go duration, for example `5s`, and can only lower the two limits, so the end-to-end test reaches them in seconds. A value that does not parse or is not positive is ignored with a warning.

### A task manager database outside the deployment

On Kubernetes, the task manager can use a PostgreSQL server outside the namespace ([external-database-backup.md](external-database-backup.md)). `skipTaskManagerDBCollector` and `openTaskManagerDB` (`collect_taskmanager_db_external.go`) then use the backup path's own answers ([ADR 0021](../adr/0021-collect-queries-an-external-task-manager-database-on-opt-in.md)):

- Location: `locateService`, the same pod listing that decides it for `infrahub-backup`. A listing that fails is not "external": the collectors run and record the failure.
- Endpoint: `resolveEndpointWith`, from the connection URL in the `env` output of `task-manager`, or `--postgres-address`. A connection URL in the operator's environment supplies the login only.
- TLS: `resolveExternalTLS` and `postgresClientEnv`, so `PGSSLMODE=verify-full` against the certificate authority that the URL names in `sslrootcert`, or the image's trust store, unless `--external-db-insecure-tls` is set.
- Where `psql` runs: `startExternalQueryWorkload`. When `infrahub-collect` runs as a pod in the namespace with the PostgreSQL tools on its `PATH` (direct mode), `psql` runs as a child process and nothing is created. Otherwise, only with `--allow-external-db-job`, a Job with the role `query` (`infrahub-backup-xdb-postgres-query-<run>`) runs the `infrahub-backup` image of the binary's version, or `--external-db-image`. Without the flag and outside direct mode, both collectors are `skipped` with the reason `the task manager database runs outside the deployment; set --allow-external-db-job to query it from a short-lived Job in the namespace`.

Each collector opens its own workload and gives it back when it ends, because other collectors run between the two. The Job's deadline covers its queries: one query for `task-manager-db-storage`, and the catalog query plus one per table for the breakdown, each under its limit plus `collectDBQueryGrace` (`externalDBWorkloadDeadline`). `CollectBundle` defers `releaseTransientWorkloads` as the backstop.

The login reaches `psql` as `PGUSER` and `PGPASSWORD` in the Job's environment or the child's, never in an argument, so the command runs `psql` directly, without the stdin script. When it came from the connection URL of `task-manager` and that container takes `PREFECT_SERVER_DATABASE_USER` and `PREFECT_SERVER_DATABASE_PASSWORD` from Secret keys, the Job references that Secret and creates none (`recordTaskManagerCredentialSource`, `withDeploymentCredentialRefs`); otherwise the Job owns a Secret. `psql` connects to every host of the endpoint in order (`-h host1,host2 -p port1,port2`).

### File contracts

The two files follow the JSON Schemas of the spec, `specs/archive/006-taskmgr-db-storage/contracts/storage.schema.json` and `storage-breakdown.schema.json`; `tests/helpers/bundle.py` asserts their constraints by hand. Every size has `bytes`, for scripts, and `readable`, the same size as `formatBytes` writes it. Timestamps are RFC 3339 in UTC.

`storage.json` holds `collected_at`, `database`, `database_size`, `statistics_reset_at` (null when PostgreSQL never reset the statistics; the row counts and vacuum times cover the period since then) and `tables`, ordered by total size, largest first, then by schema and name. Each table has `schema`, `name`, `total_size`, `data_size`, `index_size`, `toast_size`, `live_rows`, `dead_rows`, `last_vacuum` and `last_autovacuum`, and `data_size + index_size + toast_size = total_size` for every table. The row counts are the estimates that PostgreSQL keeps, not exact counts.

`storage-breakdown.json` holds `collected_at`, `database`, `time_limit_per_table` (for example `300s`) and `tables`, one entry per table of `breakdownTables` in list order. Each entry has `name`, `status`, `grouped_by`, `timestamp_column`, and either `rows` and `groups` (status `collected`) or `reason` (status `absent` or `failed`). A group has `group` (one value per key of `grouped_by`, null when the value is missing), the exact `rows`, `oldest` and `newest`, and for `flow_run` and `task_run` also `rows_without_start_time`. Groups are ordered by `rows`, largest first, then by their key values.

| Table | `grouped_by` | `timestamp_column` |
|---|---|---|
| `events` | `event_name` (the `event` column) | `occurred` |
| `flow_run` | `flow_name`, `state_type` | `start_time` |
| `task_run` | `flow_name` (of the parent flow run, or null), `state_type` | `start_time` |
| `flow_run_state` | `state_type` | `timestamp` |
| `task_run_state` | `state_type` | `timestamp` |
| `log` | `flow_name` (of the parent flow run, or null), `log_level` | `timestamp` |
| `artifact` | `artifact_type` | `created` |

`log_level` is the level name for the standard Python levels (10 `DEBUG`, 20 `INFO`, 30 `WARNING`, 40 `ERROR`, 50 `CRITICAL`) and the number as text otherwise. The table and column names are those of Prefect 3, checked against Prefect 3.8.6. The breakdown does not target Prefect 2.x: every Infrahub release that ships a task manager pins Prefect 3 (Infrahub 1.0.0 pins 3.0.3). A table that a Prefect version does not have is `absent`; a renamed column fails that table only, with the PostgreSQL message as the reason.

The run tables are grouped by `start_time` because that is what a flush filters on. `infrahub-taskmanager flush flow-runs`, and the `infrahub tasks flush flow-runs` command it runs first, delete the flow runs whose `start_time` is before the cutoff and whose state type is `COMPLETED`, `FAILED` or `CANCELLED`. The oldest and newest `start_time` of each flow name and state type group therefore predict what a flush with a given retention period removes, and `rows_without_start_time` counts the rows that a flush never removes.

### Outcomes, reasons and progress lines

The manifest reason for each case. `<cause>` is the line of the error output that names the problem, with the password masked.

| Case | `task-manager-db-storage` | `task-manager-db-storage-breakdown` |
|---|---|---|
| Neither the flag nor `INFRAHUB_INCLUDE_TASK_MANAGER_STORAGE` is set | runs anyway | `skipped`, `not requested` |
| `task-manager-db` runs in the deployment and has no running replica | `skipped`, `service not deployed; the task manager may use an external PostgreSQL server` | the same |
| The database runs outside the deployment, outside direct mode, without `--allow-external-db-job` | `skipped`, `the task manager database runs outside the deployment; set --allow-external-db-job to query it from a short-lived Job in the namespace` | the same, when the breakdown was requested |
| The database runs outside the deployment and its endpoint or workload cannot be resolved or started | `failed`, with the error of the backup path, for example `could not start the client for the external task-manager-db database: …` | the same |
| The query, or the breakdown's catalog query, reaches its limit | `failed`, `timed out after 60s` | `failed`, `timed out after 60s`; no table is attempted |
| `psql` is missing, the login is rejected, TLS fails, the server cannot be reached, or another error | `failed`, `psql missing: <cause>`, `login rejected: <cause>`, `TLS failed: <cause>`, `not reachable: <cause>` or `query failed: <cause>` | the same, for the catalog query; no table is attempted |
| Every table is collected or absent | n/a | `success` |
| One or more tables fail | n/a | `failed`, `partial storage breakdown: <table>: <reason>; …`; `storage-breakdown.json` is still written |

`runTaskManagerDBQuery` classifies a failed `psql` call into one of six kinds, from the exit code and the error output:

- `timed out`: `canceling statement due to statement timeout`, or the tool-side bound. The reason is `timed out after <limit>`.
- `psql missing`: exit code 127 with `psql: not found`, which is how `sh` reports it in dash, bash and busybox.
- `login rejected`: `password authentication failed`, `no pg_hba.conf entry`, `role "…" does not exist` or `database "…" does not exist`.
- `TLS failed`: `SSL error`, `certificate verify failed`, `server certificate for "…" does not match host name`, `server does not support SSL` or a `root certificate file` that cannot be read. These come from a database outside the deployment, where the remedy is the certificate authority in the connection URL or `--external-db-insecure-tls`.
- `not reachable`: `could not connect to server`, `could not translate host name`, `connection refused`, `connection timed out`, `no route to host`, `network is unreachable`, `timeout expired` (how `psql` reports `PGCONNECT_TIMEOUT` running out), a container that `is not running`, or a pod that is not found.
- `query failed`: anything else.

The lines that kubectl writes around the command's own output (`Defaulted container …`, `command terminated with exit code …`) are never picked as the cause. Stopping PostgreSQL inside the official image stops the container, because PostgreSQL is its main process, so on Docker a stopped server appears as `not reachable` with `is not running`.

The breakdown logs `Collecting storage breakdown of table <table> (time limit 300s)` before each table, then `Table <table>: <n> rows in <m> groups (<duration>)`, `Table <table>: absent`, or a warning `Table <table>: <reason>`.

### Privileges and authentication

The queries need only the privileges of the database owner: it reads its own tables and the statistics views, and every parameter in `PGOPTIONS` is one that any role can set. No superuser right is needed, so the non-superuser `prefect` role that the Infrahub production deployment documentation describes, owner of the `prefect` database and of the `public` schema, works for both collectors and for `infrahub-backup create` ([ADR 0020](../adr/0020-postgresql-access-through-psql-in-task-manager-db.md)). This was checked on 2026-11-12 against `postgres:18-alpine` with password authentication required on `localhost`.

On Kubernetes with a CloudNativePG cluster, the queries run in the primary pod, the one labeled `cnpg.io/instanceRole=primary` (or `role=primary` for older operators), because a standby does not run VACUUM or autovacuum, so its vacuum times would be empty. Right after a switchover, the new primary has not run autovacuum yet, so a bundle can show no `last_autovacuum` at all. The backend caches the pod it resolved for a service for the whole run (`podCache`), so when the primary moves during a breakdown, the remaining queries go to the old pod.

## Manifest (`bundle_information.json`)

The collect-side sibling of `BackupMetadata`. Contract: `specs/archive/003-collect-tool/contracts/manifest.schema.json`. Fields: `manifest_version` (date-serial), `collect_id`, `created_at` (RFC3339 UTC), `tool_version`, `infrahub_version`, `environment` (`docker`|`kubernetes`), `log_lines`, and `collectors[]` of `{name, status, reason?, artifact?, details?}` where `status` ∈ `success|failed|skipped`. `details` is a structured object a collector hands to the orchestrator with `setDetails`; the orchestrator records it for every status, because a skipped or failed run still reports what it tried. Only the `traces` collector sets it (window, counts, limits, sampling ratio). `manifest_version` is `2026110500` since `details` was added. The manifest accounts for every planned collector and is written last so it reflects final outcomes. See [ADR 0005](../adr/0005-uniform-bundle-and-manifest.md).

## The collect backend seam

Collectors consume a narrow interface on top of the shared `EnvironmentBackend`, satisfied by both `DockerBackend` and `KubernetesBackend` (compile-time `var _ collectBackend` assertions) and by a test fake:

- `ServiceReplicas(service) ([]Replica, error)` — one `Replica` per running unit. On Docker, one per container (by container **name**); on Kubernetes, one per **pod container** (multi-container pods such as CNPG or sidecar-bearing pods yield several), each carrying its own `restartCount`. A genuine "no pods matched" is an empty, non-error result (→ `skipped`); a kubectl execution failure is a real error (→ `failed`).
- `ReplicaLogs(replica, tailLines, previous)` — streams a replica's logs; `previous` fetches the prior container's logs (Kubernetes only, and only when that container restarted).
- `Metrics()` — one-shot `docker stats --no-stream` / `kubectl top pods`.

Every subprocess on the collect path is timeout-bounded (see [ADR 0002](../adr/0002-non-fatal-timeout-bounded-collectors.md)); shared unbounded helpers used by backup keep collect-only bounded variants (`CopyFromContext`, `getPodForServiceContext`).

## Gotchas

- **Docker services log to stderr.** `docker logs` demuxes a container's output onto the matching process streams, and Infrahub services write to stderr. Capturing stdout alone yields near-empty logs, so the Docker log path uses a **combined** stdout+stderr pipe (`runCommandCombinedPipeContext`). The Kubernetes `kubectl logs` path needs no such merge.
- **A stopped-but-deployed Docker service** still has its logs collected and is recorded `failed` (not `skipped`); `skipped` is reserved for a service that is not deployed at all.
<!-- Extracted from specs/007-external-database-backup on 2026-09-07 -->
- **`--include-backup` refuses a database that lives outside the deployment.** Capturing an external Neo4j or PostgreSQL needs a transient pod and a credential Secret created in the namespace, and collection creates no workload ([ADR 0003](../adr/0003-read-only-collection.md), [ADR 0008](../adr/0008-transient-workload-for-external-databases.md)). The refusal names `infrahub-backup create` as the tool that performs the capture; see [external-database-backup.md](external-database-backup.md). `--allow-external-db-job` does not lift it: that flag allows only the read-only query Job of the storage collectors ([ADR 0021](../adr/0021-collect-queries-an-external-task-manager-database-on-opt-in.md)).
- **The official `postgres` image never checks the password on `localhost`.** Its `pg_hba.conf` trusts TCP connections from `127.0.0.1` and `::1`, so on Docker Compose a wrong password for `task-manager-db` still logs in, and only a wrong role or database name fails (`FATAL:  role "nobody" does not exist`). The Bitnami image of the Helm chart and CloudNativePG require the password. A change to the credential lookup or to the password path is therefore only proven on a stack whose `task-manager-db` starts with `POSTGRES_INITDB_ARGS=--auth-host=scram-sha-256`, or on Kubernetes.
