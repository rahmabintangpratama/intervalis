# Changelog

All notable changes are recorded here. The project has not made a release.

## Unreleased

- Core snapshots enforced OCI memory, CPU, PID, and tmpfs limits on each attempt claim. The Runner applies those exact values, and authorized ad-hoc/workflow run details expose them; actual peak CPU/memory usage is not collected.
- Core retries transient PostgreSQL connection failures with bounded backoff during its 15-second startup window, avoiding unnecessary process restarts when the database becomes ready shortly after Core.
- Added script/workflow rollback by copying any selected published version into a new immutable-history draft; confirmation explains that published versions and existing runs are unchanged, and workspace, source-version, and existing-draft conflicts are enforced.
- Added bounded schedule calendar exclusions with strict local-date validation, timezone-aware previews, scheduler/backfill skip records, per-local-date summaries for dense intervals, and distinct backfill results; edits preserve materialized occurrence history.
- Strengthened both empty-target restore guards to reject user schemas, functions, types, extensions, and other tracked database objects. Standalone restore now applies the database archive transactionally without source role ACLs. Both restore paths now use a shared streaming artifact validator with per-file, file-count, and total expanded-size limits plus private staging; PAX/GNU extension headers are rejected before metadata buffering, with synthetic archive regressions for rejection and cleanup. Added a CPU/memory-bounded disposable PostgreSQL 10/17 regression harness. Corrected member-management accessibility labels and responsive layout at 1024 px, and made the mobile navigation scrollable above its bottom bar.
- Added parameter-aware saved-draft testing with workspace-scoped authorization, transactional source/runtime/image/schema snapshots, bounded input validation, Runner delivery, output schema validation, and successful-only structured output inspection.
- Added an administrator-only usage summary for bounded attempt-state/runtime windows and currently retained artifact metadata totals; unknown outcomes are excluded from measured execution duration.
- Added opt-in read-only Docker data-root capacity reporting and a configurable pre-claim free-space reserve that fails closed when enabled but unavailable, stale, or below threshold; no images are pruned.
- Added workspace-scoped workflow run history with literal search, state filters, stable cursor pagination, and a responsive operator page linking to run details.
- Added workflow task conditions over declared dependency outputs with bounded JSON comparisons, immutable task-run snapshots, skip propagation without attempts, and correct successful workflow completion for intentional skips. Added an accessible condition editor and PostgreSQL progression coverage.
- Persisted nominal scheduled times and half-open data intervals for scheduled and backfilled runs, including fixed, cron, DST, year-2500, and one-time semantics; run details expose this separately from actual execution timing, and reruns retain the source schedule context.
- Added workspace-authorized schedule editing with atomic cursor updates, immutable configuration revisions, creator/change attribution, audited pause/resume, and explicit conflicts for due or exhausted occurrences.
- Hardened Runner HTTP requests to reject redirects, preventing bearer credentials and artifact data from being forwarded to redirected endpoints.
- Added operator reconciliation controls for unknown workflow tasks and workspace-editor retry actions with explicit consequences. Reconciled successes now keep polling while dependent tasks execute, and transient role-check failures remain visible.
- Added bounded schedule-level JSON inputs. Scheduled and backfilled runs snapshot inputs, resolve root and dependency mappings, and pin scoped secret versions when each run is materialized.
- Made artifact support checks compatible with BusyBox tar in Alpine task images and refreshed artifact lists when a task detail switches to a different attempt.
- Fixed newly created workflow-run responses to include their owning workflow ID.
- Added a script-editor “Save and test draft” action that runs the current source and runtime image as an ad-hoc execution before publication; the UI discloses that declared workflow parameter schemas are not applied.
- Added owner-authorized workspace renaming with transactional audit events and a workspace settings page; non-members cannot discover or rename a workspace. Added an administrator-only read-only view of conservative resource guardrails and per-Runner telemetry. Resource limits remain deployment-managed.
- Added bounded server-side workspace audit search across action, actor, target, and event details, while retaining workspace-scoped authorization.
- Added workspace-scoped reusable connections and immutable AES-GCM-encrypted secret versions with metadata-only APIs, audited rotations, and enable/disable controls. Workflow task runs pin secret versions; Core now supports an optional direct TLS listener, and secret-bearing Runner claims require the live TLS connection. Added an offline transactional `rotate-secret-key` utility with explicit key IDs and a dedicated maintenance procedure; online rotation is not supported.
- Added fenced Runner artifact collection from a bounded task directory, workspace-scoped metadata, Core-local storage, authorized audited attachment downloads, cross-workspace denial, Compose persistence, and artifact views in ad-hoc and workflow task details. Each attempt is limited to 20 regular files and 16 MiB total; exact secret values in artifact names or contents are rejected. Python and Node OCI wrapper tests exercised tmpfs collection and upload to a test endpoint. Rendered browser checks verified metadata and a real authorized download at mobile, tablet, and desktop widths in light/dark themes. Startup and hourly cleanup removes only unregistered UUID artifacts and stale upload temporaries after a 24-hour grace period.
- Added a TLS Compose override that mounts the Core private key only into Core and a trusted CA into Runner for direct secret-bearing claims. HTTP claims continue to reject secret-backed work without leasing it, regardless of forwarded protocol headers.
- Added administrator-managed global execution/artifact retention targets with audit history, an eligibility preview, and bounded hourly pruning. Artifact metadata is removed on its own cutoff only for known terminal attempts; execution bundles are pruned after eligible artifacts, while active, cancellation-requested, and unknown work is retained. Artifact files are unlinked only after metadata commits, and failed unlinks remain recoverable through orphan cleanup.
- Added administrator Runner registration, one-time token issue/rotation, revocation, per-identity authenticated telemetry, and fencing of Runner operations to the credential identity.
- Added immutable Python/Node runtime profile versions constrained to digest-pinned administrator allowlists, with profile-backed script drafts pinning the selected runtime and image.
- Added responsive Runner and runtime-profile administration screens, profile-backed script selection, and a keyboard-operable workflow dependency diagram alongside the structured dependency editor.
- Added guarded standalone and external-PostgreSQL backup, plus empty-target restore helpers. Backup format v2 records the source PostgreSQL server version and Core secret key ID; restore checks the key and ID, refuses existing database/volume contents, and verifies artifact hashes and sizes. Disposable end-to-end checks exercised standalone Compose restore and external PostgreSQL backup/restore with synthetic artifacts; existing-target replacement remains unsupported.
- Fixed workspace-scoped schedule occurrence listing and added PostgreSQL/API regression coverage. Added an isolated schema to the claim/fencing concurrency test so other integration fixtures cannot alter its capacity assertion.
- Added bounded half-open backfill occurrence preview with explicit nominal count and submission caveats.
- Added operator retry for failed/timed-out workflow task attempts and explicit unknown-outcome reconciliation with controlled audit evidence codes, pinned execution versions, and descendant recovery.
- Added workflow reruns with preserved input snapshots, explicit published-version selection, same-workflow lineage constraints, audit history, and UI confirmation for possible repeated side effects.
- Exposed stored workspace audit event details through keyboard-accessible disclosures and fixed clipped workspace controls in the responsive mobile header.
- Added bounded structured workflow inputs, declared task parameter and output schemas, workflow/task output mappings, Runner delivery and capture, schema-validated persisted outputs, dependency resolution, and run detail inspection. Disposable PostgreSQL tests cover data flow, invalid and missing outputs, bounded input, and idempotent completion.
- Added an accessible shared show/hide control for setup tokens, sign-in and account passwords, password confirmation, and administrator password resets.
- Added a workspace audit-history view backed by the existing membership-scoped audit API and corrected the instance user-management guidance to distinguish global roles from workspace access. Added regression coverage for cross-workspace audit denial and member audit visibility.

- Added workspace creation and selection, owner/editor/viewer membership APIs, workspace-scoped resource access and audit history, default-workspace migration for existing resources, and database constraints against cross-workspace execution relationships. Go/PostgreSQL/API integration tests cover membership, cross-workspace denial, and audit scope; rendered member-management acceptance remains pending.
- Added workflow-wide cancellation that prevents new dependency work, cancels queued and waiting tasks, and waits for active Runner acknowledgements before marking the run cancelled.
- Added operator-initiated historical schedule backfill with a 31-day/100-occurrence bound, transactional occurrence creation, stable deduplication, overlap enforcement, audit records, and confirmation UI.
- Added operator cancellation for ad-hoc executions with durable cancellation-request state, Runner heartbeat acknowledgment, verified container stop before terminal persistence, queued cancellation, audit events, and unknown-outcome recovery after lease expiry.
- Added administrator-managed instance accounts with admin/operator/viewer roles, mutation authorization, session revocation on disable/reset, last-administrator safeguards, and an account audit view.
- Added explicit development, dedicated, and shared resource admission profiles; shared-host admission remains strict while opt-in PSI fallback requires verified capacity and Docker enforcement.
- Reported Runner admission telemetry and wait-state changes through an authenticated API and a Runs capacity panel, without repeating unchanged idle logs.
- Added bounded schedule occurrence previews through the authenticated API and schedule creation UI.
- Bounded concurrent password hashing by returning a temporary capacity error when authentication is busy.
- Fixed the shared icon import, Svelte type declaration, and select indicator positioning introduced in the prior checkpoint.
- Removed bundled third-party agent skills from the working tree; project instructions now require session-managed tooling.
- Standardized interface icons on a shared inline SVG component and clarified Task Runs task-key, task-run, script-version, and execution-attempt identifiers.
- Initialized the Intervalis monorepo with product, technical, and design specifications.
- Added an initial Go Core/Runner execution slice with PostgreSQL persistence, claim leases, fencing, and constrained Python OCI execution.
- Added a Svelte/TypeScript operations UI for manual runs and run inspection.
- Added Compose deployment profiles for standalone or external PostgreSQL configurations.
- Added immutable workflow execution, transactional DAG progression, and a schedule API/UI for cron, interval, and one-time runs.
- Added catch-up summary coalescing, schedule fairness, and timezone database embedding in Core.
- Added conservative host/cgroup/PSI admission, a Core-serialized aggregate execution cap, Docker log persistence suppression, and orphan-container ownership reconciliation.
- Changed expired execution leases to `unknown` instead of automatic replay; explicit retry and operator reconciliation UI remain future work.
- Added PostgreSQL race, lease, schedule recovery, and large-backlog integration coverage; constrained shared-host validation remains outstanding.
- Preserved published task display names in execution history and added explicit Python and Node.js runtime dispatch.
- Added one-time first-administrator setup, database-backed sessions, CSRF/Origin checks, and sign-in UI; multi-user/workspace authorization remains incomplete.
