# Infrahub Ops CLI Changelog

This is the changelog for `infrahub-backup`, `infrahub-taskmanager` and `infrahub-collect`.
All notable changes to this project will be documented in this file.

Issue tracking is located in [GitHub](https://github.com/opsmill/infrahub-backup/issues).

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

This project uses [*towncrier*](https://towncrier.readthedocs.io/) and the changes for the upcoming release can be found in <https://github.com/opsmill/infrahub-backup/tree/main/changelog/>.

Releases up to and including v2.3.0 predate this file; their notes are on the [GitHub releases page](https://github.com/opsmill/infrahub-backup/releases).

<!-- towncrier release notes start -->

## [2.8.0](https://github.com/opsmill/infrahub-backup/tree/v2.8.0) - 2026-12-28

### Added

- Added support for external Neo4j 2026.10.1 databases, the Neo4j version of the Infrahub Helm charts 5.0.0. The `infrahub-backup` image now carries the Neo4j tools at version 2026.10.1. Release 2.7.0 carried the tools at 2026.05.0 and refused that server with the error "the database utility (2026.05.0) is older than the server (2026.10.1)".
- Added support for the cache password of the official Valkey Helm chart, which the Infrahub Helm charts 5.0.0 install. When that chart requires a password, a restore now deletes the keys of the cache instead of logging `Failed to wipe cache data`.

## [2.7.0](https://github.com/opsmill/infrahub-backup/tree/v2.7.0) - 2026-12-17

### Changed

- `infrahub-collect create` now exits with an error when `--telemetry-days` or `INFRAHUB_TELEMETRY_DAYS` is `0`, a negative number, or not a number. Before, these values exported 30 days of telemetry snapshots without a warning.

### Fixed

- The Infrahub Collect documentation and the command reference now describe the telemetry export that troubleshooting bundles include (`telemetry/telemetry-export.json`): what it holds, that it is not masked, when the collector records it as `skipped`, and the `--telemetry-days` flag with its `INFRAHUB_TELEMETRY_DAYS` environment variable. ([#169](https://github.com/opsmill/infrahub-backup/issues/169))
- `infrahub-collect` now records the telemetry collector as failed, not skipped, when it cannot run commands in the task worker container, for example because the Kubernetes API server refuses `pods/exec`. A failing telemetry export, such as one with no snapshots in the requested window, is still recorded as skipped. ([#170](https://github.com/opsmill/infrahub-backup/issues/170))
- When copying a file into or out of a container fails, the error now includes what kubectl or Docker reported, such as the API server's refusal, instead of only `exit status 1`. This applies to the database log collector and the telemetry collector of `infrahub-collect`, and to the copies `infrahub-backup` makes. On Kubernetes, the error also includes what kubectl reported when scaling a workload down or back up fails, which `infrahub-backup` does during a backup or a restore and `infrahub-collect` does with `--include-backup`. It also includes what kubectl reported when reading the restart counts of a pod's containers fails, so the failure reason of the log collectors and the task worker collector of `infrahub-collect` names the refused verb and resource. ([#170](https://github.com/opsmill/infrahub-backup/issues/170))
- The Kubernetes backup permissions table no longer lists `patch` on `deployments` and `statefulsets`, which the backup does not use. The page now explains that the backup scales workloads with `kubectl scale`, which needs `patch` on the `deployments/scale` and `statefulsets/scale` subresources, and that a Role you write yourself needs only `patch` on these two subresources and `get` and `list` on `deployments` and `statefulsets`. ([#170](https://github.com/opsmill/infrahub-backup/issues/170))
- The Infrahub Collect documentation now lists the Kubernetes permissions that a default collection, `--benchmark`, and `--include-backup` use, and the two temporary files a default collection writes inside a container. It no longer states that collection needs no write or scale permissions. ([#170](https://github.com/opsmill/infrahub-backup/issues/170))
- Two `infrahub-collect create` runs against the same deployment at the same time no longer overwrite or delete each other's telemetry export. Each run now writes the export to its own temporary file in the `task-worker` container.
- When the telemetry export fails, `telemetry/telemetry-export.err.txt` now records the command, the error, and what `infrahubctl` printed, like the `.err.txt` file of every other failed command in the bundle. Before, the file held only the `infrahubctl` output and was missing when the export printed nothing, for example after a timeout.
- `infrahub-backup restore` now completes on a deployment that has no `message-queue` service, such as an Infrahub deployment that uses the Redis message bus driver instead of RabbitMQ. During a restore, the tool restarts the cache and `message-queue`; it now restarts `message-queue` only when the deployment has that service, and logs `The deployment has no message-queue service` when it does not. Before, the restore stopped with an error at that point, after it had stopped the Infrahub services: on Docker Compose, `docker compose start cache message-queue` failed with `no such service: "message-queue"` and did not start the cache either, and on Kubernetes the restore failed with `failed to resolve workload for message-queue`. When the tool cannot determine whether the deployment has a `message-queue` service, it restarts the service as before, and a failure to start it still fails the restore.

## [2.6.1](https://github.com/opsmill/infrahub-backup/tree/v2.6.1) - 2026-11-26

### Fixed

- The `infrahub-backup` image now carries the Neo4j tools at version 2026.05.0, so you can back up and restore an external Neo4j 2026.05 database, the version that the current Infrahub Helm chart deploys. Release 2.6.0 carried the tools at 2025.10.1 and refused that server with the error "the database utility (2025.10.1) is older than the server (2026.05.0)".

## [2.6.0](https://github.com/opsmill/infrahub-backup/tree/v2.6.0) - 2026-11-16

### Added

- Kubernetes deployments whose Neo4j Enterprise or PostgreSQL task-manager database runs outside the cluster can now be backed up and restored with the same `infrahub-backup create` and `restore` commands as any other deployment. Artifacts taken from an external database are byte-compatible with internal ones and restore by the same path, and deployments whose databases are all internal behave exactly as before. When the deployment's own pods take the database username and password from named Secret keys (`env[].valueFrom.secretKeyRef`), the backup reads the same keys and needs no permissions on secrets. Credentials from any other source, including `envFrom`, need permission to create a Secret for the run. When `infrahub-backup` itself runs as a pod in the Infrahub namespace, it runs the database tools from its own image and creates no Job or Secret, so it needs only the permissions of a backup of internal databases. ([#172](https://github.com/opsmill/infrahub-backup/issues/172))

### Fixed

- On Docker, a restore now waits for the database container to be healthy again before it starts `infrahub-server` and `task-worker`, and a failed `docker compose start` or `stop` reports what compose printed instead of only its exit status. ([#172](https://github.com/opsmill/infrahub-backup/issues/172))
- The Kubernetes backup permissions now list `list` on `deployments` and `statefulsets` and `get` and `patch` on `deployments/scale` and `statefulsets/scale`. A Role that granted only `get` and `patch` on the workloads, as the documentation previously said, cannot stop and restart the Infrahub components, because `kubectl scale` writes to the `scale` resources.
- When `--k8s-namespace` is set and the namespace cannot be checked, the error now includes what `kubectl` reported, such as a `forbidden` refusal or a missing namespace, instead of only `exit status 1`.
- When `--k8s-namespace` or `--project` is set, the tools now act only on that deployment. Previously, if the Kubernetes namespace could not be checked, they went on to detect a Docker Compose project on the same host and could back up or restore that project instead.

## [2.5.0](https://github.com/opsmill/infrahub-backup/tree/v2.5.0) - 2026-11-13

### Added

- Added `--include-traces` to `infrahub-collect create`. It adds the traces of slow requests from Tempo to the support bundle, slowest first, with personal data removed, within a size limit, and records the trace sampling ratio when an Infrahub API token is given. On Docker Compose the collector reads the published port 3200 of the `infrahub-tempo` service; on Kubernetes it forwards a port to the service labelled `app.kubernetes.io/name=tempo`, which needs `list` and `get` on `services`, `get` and `list` on `pods`, and `create` on `pods/portforward`; none of these is needed with `--traces-tempo-url`. Both are new assumptions about the deployment. The collector works with Tempo 2.5 and later, including the Tempo of the `infrahub-observability` Helm chart. The `bundle_information.json` version changed to `2026110500`: collector entries can now have a `details` object.

## [2.4.2](https://github.com/opsmill/infrahub-backup/tree/v2.4.2) - 2026-11-10

### Fixed

- `infrahub-backup restore` into a Neo4j cluster now waits for the servers to finish dropping the database before it restores the backup. Before, the restore sometimes failed with `Database with name [neo4j] has replicated cluster state locally`, most often with a large database. `DROP DATABASE` returned as soon as the cluster had recorded the drop, while the server where the restore runs could still be stopping the database, and `neo4j-admin database restore` refuses to run until that server has removed its cluster state for the database. The restore now sends `DROP DATABASE` with `WAIT`. If the server still holds that state when `WAIT` runs out, the restore tries `neo4j-admin database restore` again every 5 seconds for up to 5 minutes. After that, it fails with an error that says to run the restore again once the server has finished dropping the database.

## [2.4.1](https://github.com/opsmill/infrahub-backup/tree/v2.4.1) - 2026-11-05

### Fixed

- `infrahub-backup restore` into a Neo4j cluster now creates the restored database from the server that holds the restored data. The tool read the ID of that server through a routed `cypher-shell` connection, which ran the query on the server that leads the `system` database and so returned that server's ID. When the leader was another server, it had no data to copy from, every server reported the database `offline` with `No store found on any of the seeders`, and the restore failed.
- `infrahub-backup restore` into a Neo4j cluster now fails when the restored database does not come online on every server that hosts it. Before it fails, it logs one line for each server where the database is not online, with the status and the reason Neo4j gives, and the error lists the same information. While it waits, it logs the status of each server whenever it changes, as a warning once a server reports a reason. Before, the restore stopped waiting after 100 status checks, 2 seconds apart, and reported success even when no server had the database online. The next step then failed instead: with `--reset-deployment-id`, the deployment ID reset failed with `Unable to get a routing table for database 'neo4j' because this database is unavailable`; without it, Infrahub restarted against a database that was not available. The restore now waits up to 10 minutes by default, so that the other servers can copy a large store from the seed server; `--neo4j-cluster-online-timeout` changes this wait.
- `infrahub-backup restore` into a Neo4j cluster whose default query language is Cypher 25, such as a new Neo4j 2026.05 installation, now creates the restored database with the `existingDataSeedServer` option when Neo4j refuses `existingDataSeedInstance`. Before, the restore dropped the database and then failed to create it again, with `Invalid input 'existingdataseedinstance' for 'OPTIONS'`. Neo4j servers that accept `existingDataSeedInstance` still receive it.
- `infrahub-backup restore` now empties the cache by deleting the keys of every Redis database with `redis-cli`, instead of deleting the files under `/data` while Redis runs. On Docker Compose, Redis keeps its data in memory and writes it back to disk when it stops, so the keys stored before the restore were still there after the restore. The keys are deleted by a Lua script, because the Bitnami Redis chart that the Infrahub Helm chart uses disables `FLUSHALL` and `FLUSHDB` by default. With Redis Sentinel, the restore deletes the keys on the master, and the replicas follow. When the Redis container sets `REDIS_PASSWORD` or `REDIS_PASSWORD_FILE`, as the Bitnami image does, the restore uses that password.
- `infrahub-backup restore` now empties the message queue by deleting its RabbitMQ queues with `rabbitmqctl`, instead of deleting the files under `/var/lib/rabbitmq` while RabbitMQ runs. On Docker Compose, RabbitMQ could restart after that file deletion with a durable queue it could not start, and the Infrahub server then stopped during its startup with `NOT_FOUND - home node ... of durable queue 'infrahub.rpcs' in vhost '/' is down or inaccessible`. On Kubernetes, the file deletion removed nothing, because `/var/lib/rabbitmq` is a symbolic link in the Bitnami RabbitMQ image, so a RabbitMQ with persistent storage kept the messages queued before the restore; the restore now deletes them there too. The restore keeps the broker's users, permissions and policies, and does not change the membership of a RabbitMQ cluster.

## [2.4.0](https://github.com/opsmill/infrahub-backup/tree/v2.4.0) - 2026-10-26

### Changed

- A backup now stops with an error, before any service is stopped, when the Neo4j edition cannot be determined. Before, the tool assumed Community and stopped the Infrahub services for an offline dump.

### Fixed

- `restore` no longer reports an Enterprise backup as incompatible with a Community Edition deployment when it could not detect the target's Neo4j edition. A failed edition query now stops the restore of an Enterprise backup with an error that gives the reason the query failed, names the `infrahub-server` container when the Neo4j credentials could not be read from it, and says how to supply them. Community Edition backups are still restored when the edition cannot be detected, and Plakar restores of a snapshot without Neo4j data no longer depend on the edition query. ([#168](https://github.com/opsmill/infrahub-backup/issues/168))
- On Kubernetes, `infrahub-backup create` with Neo4j Community and `infrahub-backup restore` now read the replica count of each workload they scale before they change anything in the deployment, and stop with an error that includes kubectl's message when a count cannot be read. Previously, a workload whose count could not be read was scaled down and came back with 1 replica, with no message at the default log level. A warning that kubectl wrote while it read the count was enough to cause this. `infrahub-collect create --include-backup` runs the same backup and has the same fix. A restore also no longer scales the task manager database (`task-manager-db`) to 1 replica when it restores the task manager data: it keeps the replica count the workload had. ([#182](https://github.com/opsmill/infrahub-backup/issues/182))
- Backups on Kubernetes no longer send the Neo4j edition query to a PostgreSQL pod when the task manager database runs on an operator that labels its pods `app.kubernetes.io/component=database`, such as CloudNativePG. The tool now finds each service's pods by the `infrahub/service` label first, and finds Neo4j by the Neo4j Helm chart's pod label before it tries the generic labels. Before this, the backup could assume Neo4j Community and stop the Infrahub services.
- On Docker Compose deployments that run more than one `task-worker` replica, such as Infrahub's default of two, `infrahub-collect create` could record the `telemetry` collector as `failed` and leave the telemetry export out of the bundle. The export was written in one `task-worker` container and then copied from another. The export, the copy, and the cleanup now run in the same container.

### Housekeeping

- Manage the changelog with towncrier news fragments, matching the setup used across the other OpsMill repositories.
- Pull requests that change behaviour now fail unless they carry a news fragment, so the changelog is written while the author still has the context instead of being reconstructed when the release is cut.
- Releases are prepared as reviewable pull requests before a merge publishes binaries, images, and the Homebrew formula.
- The Kubernetes end-to-end tests deploy Infrahub with `INFRAHUB_DB_LIVENESS_CHECK_TIMEOUT=0`, so Infrahub replaces a closed Neo4j connection instead of answering `503 Service Unavailable`, and they wait until Infrahub can query Neo4j before they create or check data. A Community test that started right after the previous test replaced the Neo4j pod could fail with a 503.
- The end-to-end tests serve their S3 bucket from a single-node Garage container (`dxflrs/garage`) instead of MinIO, and the release workflow pulls the MinIO client image from `registry.opsmill.io/external/mc` instead of Docker Hub. The MinIO server image the tests used is no longer available from Docker Hub.
