# Technical Specification

Status: target architecture and contracts for implementation. A contract described here is not evidence that corresponding code exists; verify implementation and tests before marking it delivered.

## Topology and boundaries

- One Go module; independently runnable Core and Runner commands. Core hosts public API and embedded compiled Svelte assets where practical.
- Core owns control-plane PostgreSQL access, authentication/authorization, definitions, scheduling, durable state, and the private Runner API.
- Runner authenticates to Core, claims work through Core, executes only pinned definitions, and reports heartbeats/results. Runner alone controls the OCI runtime. Task containers have no Core DB credentials or Docker socket.
- Docker Engine on Linux is the V1 execution backend. Each attempt gets an ephemeral constrained container and temporary workspace; Core requires digest-pinned task image references unless the explicit development-only mutable-image flag is enabled.
- PostgreSQL is both durable state and queue. Existing installations may use a separate Intervalis DB and least-privileged role. Standalone Compose may include PostgreSQL. UI assets are static; no persistent Node runtime.
- Native binaries/systemd are a supported deployment profile where host resource/pressure visibility is needed. A shared 2 vCPU/2 GiB deployment is conditional; do not enable scheduled execution before workload-specific acceptance.

## Domain and persistence

Core entities: Workspace, User/Role, Script, ScriptVersion, RuntimeProfile, Workflow, WorkflowVersion, TaskDefinition, Schedule, WorkflowRun, TaskRun, ExecutionAttempt, QueueItem (or equivalent integrated attempt state), Connection, SecretVersion, Runner, ResourcePolicy, LogChunk, Artifact, AuditEvent.

Published versions are immutable. Runs snapshot version IDs, digests, non-secret parameters, resolved runtime/image digests, schedule occurrence/data interval, and policy inputs. Secret values stay encrypted and are resolved only for authorized execution; snapshots store references/version identifiers, never plaintext.

Task-run records copy the published task display name and stable task key at creation, so history remains understandable after later draft edits. Pre-migration rows may use their task key as the display name.

Use foreign keys, unique occurrence identity, state constraints where feasible, bounded transactions, and indexes matching claim/reconcile/retention queries. Keep app DB pool/concurrency bounded. Migrations use a controlled DDL identity; runtime role should not be superuser and should receive only necessary privileges.

## State and queue semantics

Conceptual run/task states: pending/queued, waiting, running, succeeded, failed, cancelled, skipped, and unknown. Attempts add claiming/starting, cancellation-requested, terminal and reconciliation evidence. Exact enum may evolve with migration and state-transition tests.

1. Scheduler transactionally creates a unique occurrence and run/queue state; schedule cursor advances independently of prior execution result.
2. Claim is an atomic short transaction (`FOR UPDATE SKIP LOCKED` or equivalent) that sets owner, lease expiry, heartbeat, and increments a fencing generation.
3. Runner renews lease and reports state through authenticated Core API. Core validates runner, owner, state and fencing token on every mutation.
4. Expired lease is not automatically replayed because external side effects may already have occurred. A later Core claim changes a `running` or `cancel_requested` attempt to `unknown`; Runner also checks managed container labels against Core's live lease endpoint, stops and verifies stale containers, and only then removes them. A stale owner cannot commit a result after fencing changes.
5. Persist final result/log/artifact metadata before successful cleanup. If evidence is incomplete, mark unknown and require safe policy/operator reconciliation.

Delivery is at-least-once across relevant failure windows. Fencing protects Intervalis state, not external side effects. Never promise exactly-once or universal rollback. External writes require idempotency/deduplication in the target system or an explicit operator policy.

`NOTIFY` may wake workers but is not durable; bounded polling and reconciliation remain authoritative. Fairness, priority, backpressure, catchup and backfill require bounded batches so an outage cannot flood the queue. Retention and vacuum are operational requirements.

## API contracts

Public UI API and private Runner API are separate trust boundaries. Use versioned JSON contracts, request/response validation, size limits, deadlines, explicit errors, request IDs, and authorization on every operation. Private endpoints require per-runner authentication and bind every heartbeat, log, result, cancellation acknowledgement and capacity report to a valid runner/lease/fencing generation. Task outputs are size/type validated.

The public API uses a one-time setup credential to create the initial administrator, Argon2id password hashes, opaque hashed 12-hour PostgreSQL sessions, `HttpOnly`/`SameSite=Strict` cookies, and a CSRF cookie/header pair with Origin validation for unsafe requests. Administrators can create and manage instance-wide admin/operator/viewer accounts. Only administrators can manage accounts and view audit events; operators and administrators can mutate operational resources; viewers can use read routes. User disablement revokes sessions, password reset revokes existing sessions, and the final active administrator cannot be demoted or disabled. Account changes are written to an append-only PostgreSQL audit table without password material. All users currently share global resources: workspaces, membership, and workspace isolation are not implemented, so this is not a multi-tenant authorization boundary. The legacy public bearer token is not accepted. Runner authentication remains on its separate bearer credential. The current public API also includes ad-hoc runs, script/workflow definition CRUD and publication, manual workflow runs, schedule create/list/enable/disable/backfill, scheduled-occurrence history, a bounded nominal occurrence preview, authenticated `GET /api/v1/system/resources` status, and operator-only cancellation for ad-hoc runs, individual workflow task attempts, or an entire workflow run. Runner posts its current profile, telemetry state, effective capacity and admission reason over a private authenticated endpoint; Core marks reports older than 30 seconds stale. Schedule occurrences pin an immutable workflow version. Private Runner routes validate the configured bearer token, runner identity, lease, and fencing generation; this remains a single-runner identity contract. Core serializes claims and enforces one fixed aggregate running task in this V1 build. Per-runner credential registration, retry, richer schedule editing/history, inputs/outputs, secrets, artifacts, and broader sensitive-action audit remain incomplete. Never expose secret plaintext or privileged runner credentials to browser clients.

Password hashing has one process-wide execution slot. When it is occupied, setup and login requests fail promptly with HTTP 503; the same response applies to existing and unknown accounts. This bounds concurrent Argon2 work and waiting requests, but is not a login rate limiter. Deployments should restrict authentication access and apply appropriate rate limits at their reverse proxy.

## Scheduler and calendar

Persist cron expression, IANA timezone, pinned workflow version, policy and cursor. Occurrences have a unique `(schedule_id, occurrence_at)` identity. Current schedules support five-field cron, fixed intervals, and one-time execution; timezone data is embedded in Core. Misfire skip and catch-up overflow are summarized into bounded rows with a coalesced count (very large cron summaries may expose a lower bound). Scheduler transactions process one occurrence per selected schedule, rotate by update time, and move cursors with occurrence/run writes. Operators can explicitly backfill the half-open range `[start, end)`, up to 31 days and 100 nominal occurrences per request. Backfill locks the schedule, preserves the live cursor, creates occurrence/run rows in one transaction, skips existing identities, enforces overlap caps, and writes an audit event; explicit backfill is not governed by automatic misfire/catch-up policy. The confirmation shows the selected range, but a full occurrence preview remains incomplete. DST and outage behavior have unit/PG tests; calendar exceptions, schedule editing/version history, and richer data intervals are deferred.

## Execution contract and OCI lifecycle

Runner supports Python and Node.js source from immutable script versions and starts a digest-pinned image with an explicitly allowlisted interpreter, non-root UID, read-only root FS, no network, no added capabilities, bounded PID/CPU/memory/tmpfs/deadline, and capped attached stdout/stderr. Docker's persistent log driver is disabled for task containers. This contract passes source through stdin and captures text logs; runtime profiles, JSON input/output mapping, usage reporting, and artifact manifests are not implemented.

Queued ad-hoc and individual workflow task attempts can be marked cancelled transactionally. A running attempt transitions to `cancel_requested`; its lease remains owned while Runner observes that state through heartbeat, terminates and verifies the container, then persists the observed terminal result before removal. If the task finishes before Runner observes the request, its real exit result is retained; if the lease expires before either result is confirmed, Core records `unknown` and does not replay the attempt. These requests are operator-authorized and audited. Workflow-wide cancellation prevents new dependent tasks from being queued, cancels queued and waiting tasks, requests termination of active attempts, and remains `cancel_requested` until active outcomes are persisted. Unknown attempt outcomes remain unknown; cancellation does not imply external side effects were rolled back. Operator reconciliation actions remain unimplemented. Startup/pull cost and dependency preparation are observable. Warm caches must remain bounded. No custom executor framework until a second backend is an actual requirement.

## Resource policy

Host/runner capacity, reservations, allocation, per-container limits, observed usage, configured headroom and pressure are distinct signals. Admission must use the common execution-host capacity visible to Docker sibling tasks, not the Runner leaf cgroup as if its limits governed siblings. Swap is not normal task capacity. Runner compares observed CPU and memory capacity with Docker daemon `NCPU`/`MemTotal`, and requires Linux cgroup v2 plus daemon support for CPU quota, memory, swap and PID limits. Missing ancestry, mismatched capacity, malformed or stale measurements, or unverified enforcement block admission. PSI absence is tracked separately from malformed PSI.

V1 uses deterministic defaults, system headroom, one Core-enforced aggregate slot and hard per-attempt CPU/memory/no-swap/PID/tmpfs/time limits. The Runner resource profile defaults to `shared`, requiring host PSI; only `development` or `dedicated` may explicitly opt into missing-PSI fallback with `INTERVALIS_ALLOW_PRESSURE_FALLBACK=true`. Such fallback marks telemetry degraded and still requires fresh capacity observations, matching Docker daemon capacity, hard resource enforcement, bounded reservations and concurrency. Shared rejects fallback. Core execution remains disabled by default. The database claim lock serializes capacity reservations across Runner processes; the aggregate cap is fixed at one in this build. CPU quota is the hard ceiling. No ML/adaptive allocator or manual per-task controls are shipped. The writable attempt filesystem is a 16 MiB bounded tmpfs; image-cache free-space admission is not implemented and remains an operational limitation. The shared-host target is <=5% p95 latency regression for a co-located application with no new application errors/OOM/material stability regression; this is an acceptance target, not a measurement. Until a representative isolated Ubuntu test passes, shared-host execution remains disabled by default.

## Security

Instance-level accounts have admin, operator, and viewer roles, but all accounts currently see the same instance resources. Workspace isolation and membership-based authorization are not implemented; do not use this model for mutually untrusted tenants. Scripts/dependencies may be faulty or malicious. Control plane and execution plane are separated. Never mount Docker socket into task containers or expose it through Core. Rootful Docker control by Runner is host-administrative; use a dedicated runner host for higher-risk workloads. Validate rootless mode and cgroup delegation before relying on it.

Enforce workspace authorization server-side, runner enrollment/authentication and rotation, scoped secret access, redaction, audit, image digest pinning, network egress restrictions, non-privileged containers, read-only/ephemeral filesystem, resource/process/deadline limits, artifact authorization, and backup/restore. OCI containers alone are insufficient for hostile multi-tenant isolation.

## Deployment and operations

Compose supports standalone Core/Runner/PostgreSQL and external PG configuration. Native Core/Runner binaries under systemd have starter units but are not validated on Ubuntu 24.04. Static frontend is embedded/served by Core. Health checks and scheduler polling are bounded. Backup/restore, retention, audit, notifications, and operational upgrade/downgrade procedures are incomplete.

## Verification strategy

Unit/domain state-machine, PostgreSQL integration and concurrent claim tests; cron/timezone/DST and duplicate occurrence tests; authenticated API contract tests; real OCI lifecycle/cancel/cleanup/recovery tests; resource enforcement/admission/host-pressure tests; authorization/secret-redaction tests; browser end-to-end and responsive/accessibility tests; backup/restore; and bounded-load/performance profiling. Destructive tests use synthetic/disposable environments. Record environment and distinguish measurements, targets, estimates and unverified assumptions.

Early local snapshot (2026-12-05): the disposable Compose stack ran in a local ARM64 development environment with a 10-vCPU, 8-GiB Docker VM, not Ubuntu. One `docker stats --no-stream` sample after a workflow/schedule smoke test reported Core 3.953 MiB, Runner 3.215 MiB, PostgreSQL 41.85 MiB; aggregate 49.018 MiB and sampled CPU Core 0.14%, Runner 0%, PostgreSQL 2.25%. This is a point-in-time development observation only; it includes synthetic schedule data, excludes the Docker VM/daemon, is not a controlled benchmark, and does not validate a 2 GiB shared host or co-located application impact.
