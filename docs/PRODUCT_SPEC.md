# Product Specification

This is the target behavior. Repository initialization and early implementation do not mean these requirements are already delivered; implementation status belongs in code, tests, changelog, and release notes.

## Core user journeys

1. An authorized user creates a script, chooses a supported runtime, defines inputs/outputs, tests it, and publishes an immutable version.
2. A user creates a workflow from published script versions, orders tasks as a DAG, maps inputs/outputs, validates it, and publishes an immutable workflow version.
3. A user submits a manual run or configures a schedule. The UI shows the selected immutable definitions and effective resource policy.
4. Operators inspect run/task/attempt state, logs, outputs, artifacts, runner capacity, and reasons work is waiting; they can cancel, retry, rerun, or backfill with explicit consequences.
5. Administrators manage workspaces, users/roles, runners, runtime profiles, scoped connections/secrets, retention, and audit history; they inspect the effective V1 resource policy, whose limits remain deployment-managed.

## Functional requirements

### Scripts and workflows

- Draft edits never mutate published versions. Publication validates source, runtime, declared inputs/outputs, and resource policy.
- Version history is inspectable. Rollback means creating a new draft from an earlier version, never rewriting history.
- Workflows are acyclic; each task references an immutable script version or an explicitly versioned task definition. Support sequential/parallel dependencies, conditions, and input/output mapping.
- A workflow run pins a workflow version and the referenced script/runtime/image digests and non-secret configuration used by each task.
- Provide visual DAG editing and a structured accessible alternative. Validation errors identify the affected task/field.

### Schedules and runs

- Support cron, fixed interval, one-time, and manual triggers; timezone and scheduled occurrence identity are explicit.
- Let users preview upcoming nominal schedule occurrences before creating a schedule; clearly state that misfire, overlap, and available capacity can affect execution.
- Separate scheduled time/data interval from actual start time. DST and timezone behavior must be tested.
- Catchup, misfire, overlap/concurrency, retry delay, and backfill bounds are explicit policies. Preview backfill as half-open intervals before submission.
- Schedules may exclude bounded all-day dates interpreted in the schedule timezone; preview and backfill identify nominal occurrences skipped by an exclusion.
- Schedule generation is independent of prior run success. Unique schedule occurrence identity prevents duplicate enqueue from repeated scheduler passes.
- Cancellation has requested and confirmed states. Rerun creates a new run/attempt lineage with an explicit pinned version choice. Retry preserves the original pinned definitions and inputs unless policy explicitly requires operator confirmation.

### Operations and administration

- Surface waiting reasons: dependency, not-yet-eligible, retry delay, concurrency, resource capacity/pressure, and runner unavailable.
- Show the most recent authenticated Runner resource profile, telemetry freshness/state, effective CPU and memory capacity, and current admission waiting reason; missing and stale reports must remain visibly unavailable.
- Instance administrators can inspect authenticated Docker data-root free-space telemetry and the deployment-configured reserve; when a positive reserve is enabled, unavailable/stale or below-reserve measurements defer work.
- Record attempt owner, lease/heartbeat, fencing generation, exit result, start/end, effective limits, and measured resources where available.
- Snapshot and expose the exact CPU, memory, PID, and temporary-filesystem limits enforced by the Runner for every claimed attempt. Record and expose best-effort sampled peak CPU/memory usage when Docker provides valid samples; label it as observed so it is not confused with a hard limit or an exact peak.
- Represent unknown outcomes and reconciliation explicitly. Do not silently label a possibly executed task as never started.
- Logs, structured outputs, artifacts, runner health/capacity, audit events, and retention are discoverable and access-controlled.
- Workspace members can browse workflow runs across manual, scheduled, and backfilled executions, filter by state, search workflow names or IDs, and open the authorized run detail. Unknown outcomes remain prominent with recovery guidance.
- Instance administrators can inspect 24-hour, 7-day, or 30-day attempt-state and known-terminal runtime summaries, plus currently retained artifact metadata totals.
- Authentication, workspace isolation, server-side role checks, secrets/connections, administrator resource policies, and audit trails are required before multi-user use.

Workspace authorization uses instance-level accounts plus per-workspace owner/editor/viewer membership. Users can create and select workspaces. Owners can add an existing active account by email, change roles, remove membership, rename their workspace, and delete a workspace only when it contains no scripts, workflows, schedules, runs, connections, secrets, or artifacts. Deletion removes membership links, preserves audit events in instance history, and is forbidden for the default workspace. Resource IDs are scoped server-side; a resource in a workspace the caller cannot access is reported as not found. Existing resources and history migrate into the default workspace with current account roles mapped to membership roles. The migration and API/UI paths are implemented. Disposable Go/PostgreSQL/API integration tests verify membership, cross-workspace denial, and scoped audit history including workspace rename events. Rendered member-management acceptance verified add, role change, removal, and the accessible confirmation flow at desktop, tablet, and mobile sizes in both themes; 1024 px header overflow and mobile menu clipping found during that pass were corrected and rechecked. Workspace-scoped audit history is available through the UI to workspace members, with server-side search across actions, actors, targets, and event details.

Attempt artifact metadata and authenticated downloads are integrated in ad-hoc run and workflow task details. Browser verification exercised a real authorized download and rendered the artifact row at 390 px dark and 768 px/1440 px layouts; this does not replace broader accessibility and production acceptance.

Script authors can save and execute the current draft source/image as an ad-hoc test before publication. The workspace-scoped test endpoint validates a bounded JSON input object against the saved draft's parameter schema, snapshots source/image/runtime/input/output schema into the attempt, and does not create or mutate a published version. Successful structured outputs are validated against the saved output schema and exposed only in authorized attempt detail. Structured task data uses script-version parameter and output property schemas. Workflow runs accept a bounded JSON object; task mappings support JSON literals, workflow input references, and declared object paths from tasks listed in `depends_on`. Runner delivers task inputs through a bounded stdin envelope into temporary task storage, captures bounded structured output, and Core validates and stores output snapshots before advancing dependencies. Missing or invalid dependency data fails the dependent task without rolling back a successful producer. Artifact files use a separate bounded attempt-scoped channel; secret values and advanced schema constructs remain outside this data contract.

Workflow tasks may declare one bounded condition over an output path from a declared dependency, using `equals`, `not_equals`, or `exists`. Conditions are part of the immutable workflow version and task-run snapshot. They are evaluated after every dependency succeeds; a false result skips the task without creating an attempt and skips its descendants. A run whose remaining tasks are intentionally skipped succeeds, while dependency failures, unknown outcomes, and cancellation retain their existing precedence. Missing paths evaluate false for every operator.

Schedules accept a bounded non-secret JSON input object. Each scheduled or backfilled run snapshots those values, resolves root task mappings against them, preserves dependency mappings, and pins each bound secret version when the run is materialized. Required workflow references and root task parameter schemas are validated before schedule creation.

Published script and workflow versions can be restored from version history into a new draft; the original immutable version and runs remain unchanged. A current unpublished draft blocks another restore so draft work is not overwritten. The workspace-scoped APIs enforce definition/version ownership and published-source status.

Workspace owners and editors can edit schedule configuration and inspect a bounded, workspace-scoped revision history. Each revision records the actor and a non-secret snapshot; existing occurrences and workflow-run snapshots remain unchanged. Updates preserve misfire semantics: an unmaterialized due occurrence must be processed before editing, and an enabled schedule cannot be changed to an exhausted one-time trigger. Configured excluded dates apply to future nominal occurrences for both scheduler generation and explicit backfill, which retain a visible skipped reason. Creation, edits, pause/resume, and backfill record audit events.

Workflow drafts and published versions include an SVG dependency map. Draft authors can add or remove an edge by selecting a prerequisite and dependent node, with keyboard support; the structured dependency checkboxes remain available as an accessible editing alternative. Runtime profile administration publishes immutable OCI runtime versions from digest-pinned images in deployment-trusted registries, alongside Runner enrollment and token controls, audited retention targets with an eligibility preview and bounded hourly pruning, and an administrator-only resource policy/Runner diagnostics view. Artifact retention is independent of execution history and removes artifacts only from known terminal attempts. History pruning preserves active, cancellation-requested, and unknown work, immutable versions, schedules, audit history, and rerun lineage. Resource limits are currently fixed conservative V1 defaults and deployment-managed.

## Release gates

- Integrated path: publish script → publish workflow → manual run → durable claim → isolated OCI execution → logs/results persisted → cleanup → inspect in UI.
- Failure paths: Core/Runner/container/DB interruption, stale lease, cancellation, retry, unknown external outcome, resource rejection, and orphan cleanup.
- No ordinary user must guess CPU/memory for each task; administrators define system policy and authorized overrides.
- Responsive interactions must remain functional on desktop/tablet/mobile. Mobile is not monitor-only.
- No dead controls, mock-only screens represented as real operations, or claims of exactly-once effects.

## Initial versus deferred

Initial: one control plane, PostgreSQL, one or more authenticated runners, Docker Engine on Linux, core runtime profiles, versioned scripts/workflows, DAG execution, cron/interval/manual scheduling, basic retry/cancel/reconcile, host-aware resource admission, scoped secrets/connections, operational UI, user/workspace authorization, and Compose/systemd deployment paths.

Deferred until justified: Kubernetes backend, additional broker, adaptive/ML allocation, hostile multi-tenant execution, arbitrary custom executor plugins, complex event-trigger ecosystem, advanced notification integrations, and cross-region orchestration. Defer only with explicit product decision if a requirement is confirmed.

## Product acceptance criteria

- A failed or delayed action has a durable explanation and recovery path.
- Published history is immutable and a run can be traced to its exact definitions/configuration.
- Admin policies bound per-attempt and aggregate resource use; insufficient/unknown capacity defers work safely.
- No secret value is returned in ordinary UI/API responses or written to logs/audit payloads.
- Desktop, tablet, and mobile support authoring, configuration, execution actions, and operations appropriate to permissions.
- Visual acceptance follows `DESIGN.md`; test the rendered application in both themes and at stated viewports.
- Application workflows do not use blocking browser-native confirmation or alert dialogs. Confirmations remain accessible, keyboard operable, and automatable through the DOM; routine feedback is non-blocking.
- Long resource names and identifiers remain readable at narrow widths. When an identifier is visually truncated, its full value remains accessible and copyable.
