# Changelog

All notable changes are recorded here. The project has not made a release.

## Unreleased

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
