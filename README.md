# Intervalis

Intervalis is a self-hosted workflow and data-pipeline orchestrator. This repository contains an early integrated slice: Go Core API, PostgreSQL-backed queue and scheduler, one authenticated Runner, constrained Python and Node.js OCI execution, immutable script/workflow versions, declarative DAG runs, cron/interval/one-time schedules, first-administrator authentication, instance-level user roles, and a responsive Svelte UI. It is not the complete product described in `docs/PRODUCT_SPEC.md` and is not production-ready.

## Current capabilities

- Submit Python or Node.js scripts for manual execution through the UI or `POST /api/v1/runs` (the ad-hoc endpoint uses Python).
- Persist and inspect runs in PostgreSQL.
- Create, edit, publish, and inspect immutable script and workflow definition versions through the authenticated API. Restore any published version into a new draft without rewriting the original version or its runs. Script authors can test a saved draft before publication with a bounded JSON input object validated against its declared parameter schema; the source, image, input, and output schema are snapshotted into the attempt, and successful structured outputs are validated and inspectable.
- Validate workflow DAG structure and published script-version references.
- Start manual workflow runs; independent tasks and dependencies are queued durably and workflow state advances transactionally.
- Pass bounded JSON inputs to workflow runs, map literals and workflow/task output references into declared script parameters, and persist schema-validated structured task outputs for dependency tasks and run inspection.
- Configure immutable dependency-output conditions (`equals`, `not_equals`, `exists`) on workflow tasks; false conditions skip the task and descendants without creating attempts. Scheduled workflow run details distinguish nominal scheduled time/data intervals from actual execution times.
- Create and edit cron, fixed interval, and one-time schedules pinned to published workflow versions; supply bounded JSON workflow inputs, configure timezone, catch-up/skip, overlap policy, and concurrency; inspect occurrence history and pause/resume schedules. Schedule edits retain existing run snapshots and record workspace-scoped configuration history and audit events.
- Exclude up to 366 unique local calendar dates per schedule; previews, regular generation, and explicit backfills identify and persist excluded occurrences as skips without creating runs. Dense interval skips are summarized once per excluded local date.
- Preview a bounded set of nominal schedule occurrences before creation, and inspect authenticated Runner capacity and admission telemetry from the Runs screen.
- Request an explicit historical schedule backfill over a half-open range of up to 31 days and 100 nominal occurrences; occurrence identity is idempotent and overlap limits remain in force.
- Administrators can provision instance-wide admin/operator/viewer accounts, reset passwords, deactivate accounts, and inspect the account audit trail. Viewers are read-only for public mutations.
- Users can create and select workspaces. Workspace owners manage memberships; editors mutate workspace resources and viewers have read-only access. Members can inspect workspace-scoped audit history. Existing resources migrate into a default workspace without changing their identifiers.
- Workspace owners and editors can manage reusable connections and encrypted, versioned secrets. The UI and metadata API never return secret values; Core needs a persistent 32-byte key. Workflow task bindings pin secret versions and Runner receives them only through a direct TLS Core connection. Configure Core TLS with the optional Compose override described below before binding secrets.
- Tasks may write regular files under `INTERVALIS_ARTIFACT_DIR` in the bounded tmpfs. Runner checks that the pinned image provides `tar` before starting user code, then uploads files after successful execution with the active attempt fencing token. Core stores generated-name files under `INTERVALIS_ARTIFACT_DIR` (default `/var/lib/intervalis/artifacts`), persists workspace-scoped metadata, and permits authorized attachment downloads only. Each attempt is limited to 20 files and 16 MiB total; exact secret values in artifact bytes or names are rejected.
- Recover schedule cursors after downtime and coalesce excess stale occurrences into bounded summary rows.
- Atomically claim queued work with a lease and fencing token.
- Execute Python or Node.js source from stdin in an isolated Docker container with no network, read-only root filesystem, non-root UID, PID/memory/CPU limits, timeout, no persistent Docker log driver, and bounded captured output.
- Inspect run status and output, including timeout outcomes.
- Inspect each attempt's enforced CPU/memory/PID/tmpfs limits and best-effort sampled peak CPU/memory use; sampled peaks can miss spikes between samples and are not resource ceilings.
- Browse workspace-scoped workflow run history across manual, scheduled, and backfilled runs, with literal workflow-name/ID search, state filters, cursor pagination, and direct links to run details.
- Cancel queued ad-hoc runs, individual workflow task attempts, or entire workflow runs; running attempts remain pending until Runner confirms container termination and persists the result.
- Serve the compiled frontend from Core with no persistent Node.js process.

Execution uses one aggregate slot by default and represents uncertain outcomes as `unknown` instead of automatically replaying them. Workflow cancellation prevents queued or dependent tasks from starting and remains pending until active Runner acknowledgements arrive. Workspace scope is applied to public resource APIs; workspace owners can manage membership and rename workspaces, and members can search scoped audit history; access and audit checks are enforced server-side. Disposable Go/PostgreSQL/API tests verify membership, cross-workspace denial, and audit scoping. Browser verification covers workspace creation and membership, audit details, backfill preview, Runner administration, runtime profile administration, and workflow dependency editing. Member management and responsive layout were checked at 1440, 1024, 768, 390, and 360 px in both themes. Operators can retry failed or timed-out workflow task attempts with pinned versions, reconcile unknown outcomes with audited evidence codes, and rerun a terminal workflow using its original inputs with an explicitly selected published version. Reruns retain lineage and audit history, and the UI warns that external effects may repeat. Historical backfill is bounded, previews nominal occurrences, and respects overlap policy; calendar exceptions are timezone-aware, bounded, and recorded as skips for future occurrences and backfills. Secret-backed execution requires the configured direct TLS listener. Artifact persistence/download and task UI are implemented; Go/PostgreSQL/API and Python/Node OCI wrapper tests pass. Administrator resource policy and Runner diagnostics are visible in the UI; V1 limits remain deployment-managed. Retention targets and preview now run with bounded hourly pruning; independent artifact cutoffs, terminal-only eligibility, committed metadata before file removal, and unknown/active-work preservation are covered by PostgreSQL integration tests. Standalone and Compose-with-external-PostgreSQL backup/empty-target restore, multi-Runner registration, and offline secret key rotation are implemented; restoring over populated data is intentionally unsupported, while notifications, shared-host performance acceptance, and broader operational verification remain incomplete. See `docs/PRODUCT_SPEC.md` for the target scope.

Scripts receive task inputs as UTF-8 JSON at the file path in `INTERVALIS_INPUT_FILE`, inside the bounded temporary filesystem. Scripts that produce structured output write a JSON object to `INTERVALIS_OUTPUT_FILE`; Core limits it to 64 KiB and validates it against the published script output schema. Task mappings accept JSON literals or references such as `{"$ref":{"scope":"workflow","path":"region"}}` and `{"$ref":{"scope":"task","task":"extract","path":"result.count"}}`. Task references require the producer in `depends_on`, and paths traverse object keys only. Runner delivers inputs through authenticated claim data and an in-memory stdin envelope; values are not passed in Docker arguments or environment variables.

Tasks can write artifacts under `INTERVALIS_ARTIFACT_DIR`. Runner accepts regular files only, with at most 20 files and 16 MiB total per attempt, and uploads them before reporting successful completion. If collection or persistence cannot be confirmed, Runner reports an unknown outcome for operator reconciliation. Core stores bytes in its configured local artifact directory and serves them only as authorized workspace-scoped attachments; downloads are audited. Back up this directory together with PostgreSQL and the Core secret key. Restoring only one of these resources can leave metadata without files or make encrypted secrets unavailable. `INTERVALIS_ARTIFACT_DIR` must be an absolute path writable only by Core; Compose persists the default directory in the `intervalis_artifacts` volume.

## Requirements

- Docker Engine and Docker Compose v2 on Linux for task execution.
- A Docker-compatible runtime during local development; the Runner requires access to its daemon socket.
- Node.js and npm only for frontend development/builds. The runtime Core image serves static assets and does not run Node.js.
- Go 1.25+ for native development/builds, or Docker for the Go build stage.

## Local Compose deployment

Copy `.env.example` to `.env`, replace all example values with unique random secrets, and keep the file private. The example enables the standalone PostgreSQL profile. The initialization script creates a separate `intervalis` database and non-superuser login; only Core receives the application database URL.

| Service | Container port | Host-published port | Use |
| --- | --- | --- | --- |
| Core | TCP `8080` | TCP `17654` by default (`INTERVALIS_HTTP_PORT`) | Browser and public API; `INTERVALIS_BIND` defaults to loopback. |
| PostgreSQL | TCP `5432` | None | Private Compose network only; Core uses `postgres:5432`. |
| Runner | None | None | Outbound to `core:8080`; no inbound listener. |

For an external PostgreSQL deployment, Core connects to the host/database in `DATABASE_URL`; Compose still does not publish a database port. The uncommon default `17654` reduces collisions with standard web ports; if it is occupied, set `INTERVALIS_HTTP_PORT` to another available host port in `.env`. The host port never changes Core's container port or Runner's `CORE_URL`.

```sh
cp .env.example .env
# Edit .env and replace every placeholder with a unique random value.
docker compose up --build -d
docker compose ps
docker compose logs -f core runner
```

Open `http://127.0.0.1:17654` with the example configuration and create the first administrator with the one-time `INTERVALIS_SETUP_TOKEN`, email, and password. If `.env` sets a different `INTERVALIS_HTTP_PORT`, use that port instead. After setup, remove `INTERVALIS_SETUP_TOKEN` from `.env` and sign in with the administrator account. The browser receives a session cookie; public API calls use the session and CSRF protection, while Runner authentication remains separate. `INTERVALIS_COOKIE_SECURE=true` is the safe default for HTTPS deployments. Set it to `false` only for local loopback HTTP development. The initial ad-hoc run form uses an image from `INTERVALIS_ALLOWED_IMAGES`; administrators can publish runtime profiles from any digest-pinned image in `INTERVALIS_TRUSTED_REGISTRIES` and authors can select the immutable profile version in scripts.

To enable workspace secret storage, set Core's `INTERVALIS_SECRET_KEY` to the base64 output of `openssl rand -base64 32`. Keep it in a root-owned secret file and include it in protected backups: losing the key makes stored secret values unrecoverable. Runner does not receive this key. Core labels encrypted versions with `INTERVALIS_SECRET_KEY_ID`, which defaults to `v1`.

Rotate the encryption key during a maintenance window with Core and every Runner stopped. Take and verify a protected database and artifact backup first. Build the utility with `go build -trimpath -o /tmp/intervalis-rotate-secret-key ./cmd/rotate-secret-key` and install it as `/usr/local/bin/intervalis-rotate-secret-key`. Put the old and new base64 keys in separate root-owned files readable only by the maintenance operator, then run it against PostgreSQL using a temporary database-owner credential (the normal application role must not own the immutable secret-version table):

```sh
DATABASE_URL='postgres://maintenance-owner@db/intervalis?sslmode=verify-full' \
  intervalis-rotate-secret-key --from-id v1 --to-id v2 \
  --from-key-file /root/intervalis-key-v1 --to-key-file /root/intervalis-key-v2
```

The operation takes an exclusive table lock and re-encrypts every historical secret version in one transaction. If any version cannot be authenticated with the old key, the transaction rolls back. After success, replace Core's `INTERVALIS_SECRET_KEY` and set `INTERVALIS_SECRET_KEY_ID=v2` together before restarting Core and Runner; never start either service between rotation and configuration update. Keep the old key protected until the new backup has been verified, then retire it according to your key-handling policy. Rotation is offline; it does not provide online dual-key operation.

Execution is disabled by default. Core must be explicitly enabled with `INTERVALIS_EXECUTION_ENABLED=true`. `INTERVALIS_ALLOWED_IMAGES` remains the exact image set for the legacy ad-hoc run form. Runtime profiles accept new image digests from the deployment-owned `INTERVALIS_TRUSTED_REGISTRIES` hosts; when omitted, Core derives the registry hosts from `INTERVALIS_ALLOWED_IMAGES`. Adding a registry changes a security boundary and requires a Core restart, while administrators can register images within configured registries without editing environment files or restarting Core. Runner defaults to `INTERVALIS_RESOURCE_PROFILE=shared`, which requires host PSI and fails closed when required telemetry is absent. For an isolated disposable development stack only, an operator may set `INTERVALIS_RESOURCE_PROFILE=development` and explicitly set `INTERVALIS_ALLOW_PRESSURE_FALLBACK=true`; missing PSI is then reported as degraded while verified host capacity, fresh measurements, per-container and aggregate limits, and runtime enforcement remain mandatory. The Runner verifies that Docker uses Linux cgroup v2, supports hard CPU, memory, swap, and PID limits, and reports the same effective CPU and memory capacity as the observed execution host. This fallback is not a general production bypass. Core serializes claims and enforces one active task in this V1 build. Keep shared-host execution disabled until representative host tests and the workload-specific acceptance gate pass.

For optional Docker storage diagnostics/admission on a local Linux Docker Engine, set `INTERVALIS_DOCKER_DATA_ROOT` to the exact `docker info --format '{{.DockerRootDir}}'` result, include `deployments/compose.storage.yaml` in `COMPOSE_FILE`, and leave `INTERVALIS_MIN_DOCKER_FREE_BYTES` at its 1 GiB default or choose a larger byte count. The override mounts only that directory read-only into Runner; it never mounts the host root. Core and the admin Runner diagnostics show the measured available bytes and reserve. A positive reserve makes Runner wait when that mounted filesystem cannot be verified, its measurement is stale, or it is below the reserve. The default Compose stack leaves the storage guard disabled. This is a pre-claim free-space check, not a storage quota: an unexpectedly large image pull or another Docker user can consume more than the reserve. Runner does not prune images. On TLS deployments, include both overrides in `COMPOSE_FILE`, for example `compose.yaml:deployments/compose.tls.yaml:deployments/compose.storage.yaml`.

### Direct TLS for secret-backed execution

Core can serve HTTPS directly when both `CORE_TLS_CERT_FILE` and `CORE_TLS_KEY_FILE` point to mounted PEM files. Secret-bearing claims fail closed unless the Runner's connection itself uses TLS; forwarded protocol headers do not enable delivery. The optional override mounts the Core certificate and private key only into Core, mounts the trusted CA only into Runner, and sets `CORE_URL=https://core:8080`:

```sh
docker compose -f compose.yaml -f deployments/compose.tls.yaml up --build -d
```

Set `INTERVALIS_TLS_CERT_HOST_PATH`, `INTERVALIS_TLS_KEY_HOST_PATH`, and `INTERVALIS_TLS_CA_HOST_PATH` in `.env`. The certificate must include `core` and the browser-facing hostname in its subject alternative names. Set `INTERVALIS_ALLOWED_ORIGINS` to the HTTPS browser origin and keep `INTERVALIS_COOKIE_SECURE=true`. The private key is mounted only into Core. A reverse proxy may serve the browser, but Runner must connect directly to Core over TLS; TLS termination followed by plain HTTP to Core is not sufficient for secret delivery.

### Compose backup and restore validation

For the bundled `postgres` service, create a consistent backup bundle in an existing protected directory:

```sh
mkdir -m 700 -p /var/backups/intervalis
deployments/backup-compose.sh /var/backups/intervalis
```

The bundled-PostgreSQL helper stops Runner and Core while it copies the `intervalis` database and artifact volume, then restarts only services that were running before the backup. It saves the Core secret-encryption key and key ID in the bundle. The bundle is plaintext and contains sensitive workflow data and credentials; protect the destination with encrypted storage and restricted access. Keep TLS private keys and other environment configuration backed up separately.

For a Compose update, run the guarded upgrade helper from the project directory with all required services running. For the bundled database:

```sh
deployments/upgrade-compose.sh /var/backups/intervalis
```

It builds Core and Runner before maintenance, creates the matching consistent backup, stops task admission, starts the new Core and waits for `/healthz` before recreating Runner. For external PostgreSQL, install the host `psql` and `pg_dump` clients and load the root-protected host maintenance URL as follows, using the file shown in the preceding backup instructions:

```sh
INTERVALIS_MAINTENANCE_DATABASE_URL=$(cat /root/intervalis-maintenance.database-url)
export INTERVALIS_MAINTENANCE_DATABASE_URL
deployments/upgrade-compose.sh /var/backups/intervalis
unset INTERVALIS_MAINTENANCE_DATABASE_URL
```

The helper preserves the exact Core `DATABASE_URL` from the running container for Compose recreation and passes the host-only URL only to the backup helper. Core migrations are forward-only. If Core does not become healthy, the helper leaves Core and Runner stopped and preserves the backup; inspect logs and recover in a separate empty project. Downgrading Core against an already migrated database is unsupported.

For a Compose deployment using external PostgreSQL, install `python3`, `psql`, `pg_dump`, and `sha256sum` on the Docker host. `pg_dump` must be the same major version as PostgreSQL or newer. Use a temporary maintenance role that can inspect active attempts and dump the database. Put a host-reachable PostgreSQL URL in a root-owned mode-`0600` file, then run:

```sh
DATABASE_URL=$(cat /root/intervalis-maintenance.database-url)
export DATABASE_URL
deployments/backup-external-postgres.sh /var/backups/intervalis
unset DATABASE_URL
```

This helper keeps the URL out of command arguments and creates protected temporary libpq service/password files. The host URL must identify Core's configured database name, port, and host; loopback and `host.docker.internal` are treated as the local-host equivalent. It checks active attempts before and after stopping Runner/Core, backs up the external database and artifact volume together, and restarts only application containers that were running beforehand. PostgreSQL remains online. The bundle records the database server version, schema migration, Core secret key and key ID.

To restore into a new empty standalone Compose project, install `python3`, then configure its `.env` with the same Core secret key and key ID from the bundle (when present), set `INTERVALIS_EXECUTION_ENABLED=false`, and prepare only the database plus stopped application containers:

```sh
export COMPOSE_PROJECT_NAME=intervalis-restore
docker compose up -d postgres
docker compose build core runner
docker compose create core runner
deployments/restore-compose-empty.sh --into-empty-stack /var/backups/intervalis/intervalis-YYYYMMDDTHHMMSSZ
docker compose up -d core runner
```

For TLS deployments, set `COMPOSE_FILE=compose.yaml:deployments/compose.tls.yaml` and configure the target certificate paths before the `build`, `create`, and restore commands. The standalone Compose restore requires a newly initialized empty database and artifact volume, stopped Core/Runner, the matching Core key and key ID, and execution disabled. Its database guard permits only PostgreSQL's default system objects and empty `public` schema; it rejects user schemas, routines, types, relations, extensions, and other tracked database objects before restoring. The database archive is restored in one transaction, without source role ownership or ACLs. It never drops or overwrites an existing database or volume. Artifact extraction uses a shared validator that limits each file to 16 MiB and defaults to at most 20,000 files / 1 GiB total expanded bytes; `INTERVALIS_RESTORE_MAX_ARTIFACT_FILES` and `INTERVALIS_RESTORE_MAX_ARTIFACT_BYTES` can raise these per-restore limits up to 250,000 files / 1 TiB. Preflight reports the effective limits, and extraction enforces them while streaming into private staging. Restore operations serialize per artifact volume with a host advisory lock stored under `TMPDIR`; invoke them from the same host, operator account, and `TMPDIR` when using separate admin sessions. They write a bundle fingerprint marker before copying artifacts. After an uncatchable interruption, rerun the same command with `--recover-interrupted`: with an empty database it removes only matching staged files, and after a committed database import it removes the marker only if the complete artifact set matches database metadata. A different bundle, unexpected file, hash mismatch, or inconsistent database is preserved and rejected; discard that disposable target instead. An interruption while the marker itself is being created may leave it incomplete and require discarding the target. It verifies restored artifact names, hashes, and sizes against PostgreSQL metadata before returning. Start Core/Runner with execution disabled, verify health and inspect restored data, then enable work explicitly.

To restore an external-PostgreSQL bundle into a new Compose project, install `python3`, `psql`, `pg_restore`, `sha256sum`, and `sort` on the Docker host. Create an empty target database owned by the maintenance role and a stopped Core container with the matching Core key/key ID and `INTERVALIS_EXECUTION_ENABLED=false`; keep the target artifact volume empty. The host database URL must identify the target Core container's configured database name, port, and host (with the same local-host alias rule as backup). Put that URL in the protected environment file described above, then run `deployments/restore-external-postgres-empty.sh --into-empty-stack /path/to/backup-bundle`. PostgreSQL 10 or newer is required for the restore database guard; the target PostgreSQL major version and host `pg_restore` major version must also be at least the source major version. Restore uses one PostgreSQL transaction, creates objects owned by the supplied database role, verifies artifact hashes/sizes, and leaves Core/Runner stopped. Its database guard uses the same system-object-only check as standalone restore. It refuses a nonempty database or artifact volume and never drops either. After an uncatchable interruption, pass `--recover-interrupted` with the same bundle; recovery removes only matching staged files from an empty database or finalizes a complete metadata-matched restore. Unexpected, mismatched, or inconsistent data is preserved and rejected for manual disposal of the target.

`restore-compose-preflight.sh` requires `python3` and performs read-only validation of checksums, the PostgreSQL archive, and artifact archive paths, types, member count, and expanded size. It rejects PAX/GNU extension headers before their metadata is read. The external-PostgreSQL helper applies the same artifact limits. Both enforce per-file 16 MiB, default total 20,000 files / 1 GiB, and hard maxima 250,000 files / 1 TiB. Operators can lower or raise the defaults with `INTERVALIS_RESTORE_MAX_ARTIFACT_FILES` and `INTERVALIS_RESTORE_MAX_ARTIFACT_BYTES`; set matching values for preflight and restore. Failures before database restore begins remove only copied artifact files that still match the validated staged bundle. Once the transactional import starts, the marker and artifacts are retained until success is verified because an interrupted client may not know whether commit completed. Use the matching `--recover-interrupted` operation to inspect the target; if its strict checks fail, keep Core stopped and discard the disposable target. Replacement of an existing project, TLS certificate restoration, and restore testing on production-like infrastructure remain operational limitations. Never extract a bundle into live storage or replace an existing database manually.

Run `deployments/test-restore-empty-guard.sh` to verify the restore database guard against fresh disposable PostgreSQL 10 and 17 containers plus synthetic schema, function, type, and extension objects. It applies 0.5 CPU/256 MiB limits and removes only containers it creates. Run `python3 deployments/test_restore_artifacts.py` to exercise archive path and type rejection, staging cleanup, and aggregate byte/file limits with synthetic tar members.

Run `deployments/test-restore-volume-state.sh` to exercise bundle-marker creation, matching pre-commit cleanup, wrong-bundle and unexpected-file rejection, and post-commit marker finalization in a uniquely labeled disposable volume. It uses a locally available image (default `alpine:3.21`) and removes only the volume carrying its unique test label; pass another local image as the first argument if needed.

`INTERVALIS_ALLOWED_IMAGES` must use verified digest-pinned references by default. Mutable tags are rejected. Set `DEV_ALLOW_MUTABLE_IMAGES=true` only in disposable development; never carry that flag into an operational installation. The Runner uses the configured allowlist and does not accept image pull credentials from the browser.

Instance administrators can open **Administration → Usage** for 24-hour, 7-day, or 30-day attempt counts by state and known-terminal execution duration. The same report shows the count and metadata bytes of artifacts still retained across the instance; it does not measure host disk occupancy. Unknown outcomes are excluded from measured runtime. Usage is available at `GET /api/v1/system/usage` and requires an administrator session.

The Runner needs `/var/run/docker.sock` to create task containers. Access to a rootful Docker socket is effectively host-administrative. Task containers do not receive the socket or control-plane database credentials. Use this configuration only for trusted operator workloads; use a dedicated runner host for higher-risk code. Lease expiry does not trigger automatic replay: Runner reconciles labeled containers against Core ownership and preserves uncertain execution as `unknown`.

## Existing PostgreSQL

To use an existing PostgreSQL instance, set `COMPOSE_PROFILES=` to disable the bundled database, set `DATABASE_URL` to the dedicated Intervalis database and restricted application role, then start Core and Runner as usual. The host must be reachable from the Core process/container, and PostgreSQL TLS should be enabled when the connection crosses a trust boundary.

Create the database and role out of band with an administrator, for example:

```sql
CREATE ROLE intervalis LOGIN PASSWORD 'use-a-unique-random-secret';
CREATE DATABASE intervalis OWNER intervalis;
REVOKE ALL ON DATABASE intervalis FROM PUBLIC;
GRANT CONNECT ON DATABASE intervalis TO intervalis;
```

The current Core retries transient PostgreSQL startup connection failures with increasing delays for up to 15 seconds, then performs its initial schema migration as this database owner. It does not require a superuser role. Use a dedicated Intervalis database and role; do not reuse another application's database credentials.

## Native systemd deployment

The repository includes starter units for Linux hosts with systemd and Docker Engine. Both unit files pass `systemd-analyze verify` in a disposable Ubuntu 24.04 container with the compiled binaries present. This checks unit parsing and directive support; starting the services under a native systemd host remains unverified. On a build machine:

```sh
go build -trimpath -o /tmp/intervalis-core ./cmd/core
go build -trimpath -o /tmp/intervalis-runner ./cmd/runner
cd ui && npm ci && npm run build
```

Install the Core, Runner, and `rotate-secret-key` binaries under `/usr/local/bin`, copy `ui/dist` to `/opt/intervalis/ui`, install the two units from `deployments/`, and create a dedicated `intervalis` user/group. Configure two root-owned environment files with mode `0640`: `/etc/intervalis/core.env` contains `DATABASE_URL`, `INTERVALIS_SETUP_TOKEN` (remove after first-admin setup), optional `INTERVALIS_SECRET_KEY` and its matching `INTERVALIS_SECRET_KEY_ID`, `INTERVALIS_COOKIE_SECURE`, optional `INTERVALIS_ALLOWED_ORIGINS`, `INTERVALIS_RUNNER_TOKEN`, `INTERVALIS_ALLOWED_IMAGES`, optional `INTERVALIS_TRUSTED_REGISTRIES`, and `INTERVALIS_EXECUTION_ENABLED`; `/etc/intervalis/runner.env` contains `CORE_URL`, `INTERVALIS_RUNNER_TOKEN`, `RUNNER_ID`, `INTERVALIS_RESOURCE_PROFILE`, and `INTERVALIS_ALLOW_PRESSURE_FALLBACK`. Do not pass the database URL, setup token, or secret encryption key to Runner. Set `INTERVALIS_EXECUTION_ENABLED=false` until host admission is configured and validated. Keep the Runner profile `shared` unless an operator has explicitly evaluated the environment and policy; only isolated development may opt into a missing-PSI fallback.

The Runner unit joins the host `docker` group to access the Docker socket. That permission is effectively root, even though the process itself runs as `intervalis`; task containers do not receive that socket. Review unit hardening and local network addresses for the installation before enabling services. Admission uses effective host/cgroup observations, PSI where available, one default aggregate slot, verified Docker limit support, and OCI task limits. Missing or malformed required telemetry and unverified runtime capacity block execution. Core and Runner systemd startup, restart, and boot enablement were verified in a disposable Ubuntu 24.04 arm64 VM limited to 2 vCPU / 2 GiB, with PostgreSQL 16 and Docker active; Core health returned 200 and 31 migrations were applied. This does not validate representative co-located load or establish that a shared host is safe for executions.

Docker data-root free-space admission is optional and disabled by default. For Compose, set `INTERVALIS_DOCKER_DATA_ROOT` to the exact Docker `DockerRootDir` and include `deployments/compose.storage.yaml`; it mounts only that path read-only into Runner. For systemd, set the matching `INTERVALIS_DOCKER_DATA_ROOT`, `INTERVALIS_DOCKER_ROOT_PATH`, and `INTERVALIS_MIN_DOCKER_FREE_BYTES` values in `runner.env`, and add a root-managed Runner unit drop-in with `BindReadOnlyPaths=/var/lib/docker:/run/intervalis/docker-root` (replace `/var/lib/docker` with the exact Docker root). A positive reserve requires this explicit mount and blocks new claims when the reading is unavailable, stale, or below the reserve. This is a pre-claim check, not a disk quota: an image pull or other Docker activity can consume space after the reading. Intervalis never scans other host paths or prunes images.

## Development and verification

```sh
cd ui && npm ci && npm run check && npm run build
cd ..
go test ./...
go vet ./...
go build ./cmd/core ./cmd/runner
```

When Go is unavailable locally, the Go checks can run with a disposable Go toolchain container:

```sh
docker run --rm -v "$PWD:/src" -w /src golang:1.25 go test ./...
```

Run the frontend dev server with `cd ui && npm run dev`. It proxies API paths to Core at `127.0.0.1:8080`; configure the local Core against disposable PostgreSQL and use disposable tokens.

## Operational limitations

- Core and Runner support registered multi-Runner identities with authenticated telemetry. Core's fixed V1 aggregate admission cap remains one active task. Administrators manage immutable, digest-pinned runtime launch profiles in the application; built-in Python and Node adapters are templates, and additional approved runtimes use the same versioned task contract.
- Compose limits on Core and Runner do not constrain task containers created by the Docker daemon; Runner applies separate OCI limits and host admission checks.
- Do not enable task execution on a constrained shared production host until native Ubuntu measurements, host pressure admission, aggregate cgroup limits, and the co-located application latency acceptance gate have passed. No representative shared-host performance measurement has been performed in this implementation workspace.
- PostgreSQL claim/lease/fencing, scheduled and manual workflow structured-data progression, retries, unknown-outcome reconciliation, workspace authorization and empty-only workspace deletion with preserved audit history, encrypted secret storage/delivery, artifact authorization/storage, retention preview and pruning, Runner identity binding, and runtime profile selection have disposable integration coverage. A disposable Core/PostgreSQL/Runner OCI workflow exercised TLS secret delivery, redaction, dependency data flow, artifact downloads, retry, and operator reconciliation in the browser. Browser checks also exercised workspace creation/member management/audit details, Connections, retention preview, Runner administration, and runtime profile administration. Desktop, tablet, and mobile member-management rendering passed in light and dark themes; external PostgreSQL production acceptance, broader security, Ubuntu shared-host validation, and performance requirements remain incomplete.

## Documentation

- `docs/PRODUCT_BRIEF.md`: product intent and scope.
- `docs/PRODUCT_SPEC.md`: target behavior and release gates.
- `docs/TECHNICAL_SPEC.md`: architecture and execution contracts.
- `docs/DESIGN.md`: Doop-derived visual and responsive criteria.
- `docs/adr/`: consequential architecture decisions.
